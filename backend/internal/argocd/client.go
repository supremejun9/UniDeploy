package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/unideploy/unideploy/internal/netguard"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/rt"
)

var (
	ErrApplicationNotFound = errors.New("argocd application not found")
	ErrProjectNotFound     = errors.New("argocd project not found")
	ErrApplicationExists   = errors.New("argocd application already exists")
	ErrPermissionDenied    = errors.New("argocd permission denied")
	ErrApplicationAbsent   = errors.New("ArgoCD API confirmed application not found")
	ErrConflict            = errors.New("argocd application modified concurrently")
	// ErrEndpointNotFound 表示 ArgoCD 网关未放行某个非核心接口（如 /api/v1/version）
	ErrEndpointNotFound = errors.New("ArgoCD 接口不存在，请确认地址指向 ArgoCD 根路径")
)

// MinReplicas 是副本数兜底下限（ArgoCD/K8s 渲染副本数<=0 会导致工作负载非法）
const MinReplicas = 1

// 并发保护：同一 ArgoCD Application 的 Helm 参数「读-改-写」串行化。
// 锁注册表以应用名为粒度，跨 Client 实例（不同环境各自构造 Client）仍然生效
var (
	paramLockMu sync.RWMutex
	paramLocks  = map[string]*sync.Mutex{}
)

func applicationParamLock(appName string) *sync.Mutex {
	paramLockMu.RLock()
	l, ok := paramLocks[appName]
	paramLockMu.RUnlock()
	if ok {
		return l
	}
	paramLockMu.Lock()
	defer paramLockMu.Unlock()
	if l, ok = paramLocks[appName]; !ok {
		l = &sync.Mutex{}
		paramLocks[appName] = l
	}
	return l
}

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL string, token string) *Client {
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		token:   token,
		http:    netguard.NewInfraClient(15 * time.Second),
	}
}

func (c *Client) do(ctx context.Context, method string, path string, body any, out any) error {
	var payload []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("编码请求体失败: %w", err)
		}
		payload = buf
	}
	// 网络抖动/临时性 5xx 带退避重试（请求体按次重建，读接口与幂等写接口安全）
	start := time.Now()
	err := rt.Do(ctx, 3, 200*time.Millisecond, func() error {
		return c.doOnce(ctx, method, path, payload, out)
	})
	metrics.ObserveExternalCall("argocd", time.Since(start).Seconds(), err != nil)
	return err
}

func (c *Client) doOnce(ctx context.Context, method string, path string, payload []byte, out any) error {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if rt.RetryableTransport(err) {
			return rt.Mark(err)
		}
		return err
	}
	defer resp.Body.Close()
	if rt.RetryableStatus(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return rt.Mark(fmt.Errorf("argocd api %s %s: HTTP %d", method, path, resp.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("解析 ArgoCD 响应失败: %w", err)
			}
		}
		return nil
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s %s（HTTP 403）", ErrPermissionDenied, method, path)
	case http.StatusNotFound:
		if strings.HasPrefix(path, "/api/v1/applications") {
			var status struct {
				Code int `json:"code"`
			}
			if method == http.MethodGet && json.Unmarshal(data, &status) == nil && status.Code == 5 {
				return fmt.Errorf("%w: %w: %s %s（HTTP 404）", ErrApplicationAbsent, ErrApplicationNotFound, method, path)
			}
			return fmt.Errorf("%w: %s %s（HTTP 404）", ErrApplicationNotFound, method, path)
		}
		if strings.HasPrefix(path, "/api/v1/projects/") {
			var status struct {
				Code    int    `json:"code"`
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			if json.Unmarshal(data, &status) == nil && (status.Code == 5 || status.Error != "" || status.Message != "") {
				return fmt.Errorf("%w: %s %s（HTTP 404）", ErrProjectNotFound, method, path)
			}
		}
		return fmt.Errorf("%w（HTTP 404）: %s %s: %s", ErrEndpointNotFound, method, path, truncate(string(data), 256))
	case http.StatusConflict:
		// POST 409 = 应用已存在（创建语义）；其余方法 409 = 并发修改冲突
		if method == http.MethodPost {
			return ErrApplicationExists
		}
		return fmt.Errorf("%w: %s %s（HTTP 409）", ErrConflict, method, path)
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusMethodNotAllowed,
		http.StatusPreconditionFailed, http.StatusUnprocessableEntity:
		return &requestRejectedError{message: fmt.Sprintf("argocd api %s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(string(data), 512))}
	default:
		return fmt.Errorf("argocd api %s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(string(data), 512))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// appPath ArgoCD Application 资源路径（应用名经 URL 路径编码，防止特殊字符破坏路径）
func appPath(name string) string {
	return "/api/v1/applications/" + url.PathEscape(name)
}

type ApplicationSpec struct {
	ReleaseName string
	Name        string
	// Project ArgoCD AppProject 名：平台与接管应用统一按环境名派生（环境 dev → project dev）
	Project string
	// SystemNamespace Application 自身所在命名空间；空值渲染为 argocd
	SystemNamespace string
	RepoURL         string
	TargetRevision  string
	Path            string
	// Takeover 接管形态开关：不渲染 finalizer 与 syncPolicy.automated
	Takeover bool
	// PureGitOps 纯 GitOps 模式：镜像版本完全由 Git kustomization.yaml 承载
	PureGitOps           bool
	DestinationNamespace string
	DestinationServer    string
	ImageTag             string
	Replicas             int
	// IgnoreDifferences ArgoCD 差异免管规则（spec.ignoreDifferences 原样透传）
	IgnoreDifferences []map[string]any
	// Kustomize 纯 Kustomize 目录编排模式（v2.0 标配）：source 仅输出 repoURL/targetRevision/path
	Kustomize bool
	// WorkloadKind 工作负载类型（Deployment / StatefulSet / CronJob），用于 HPA /spec/replicas 免管匹配
	WorkloadKind string
	// CascadeFinalizer 显式挂载 resources-finalizer.argocd.argoproj.io；v2.0 默认 false 确保解绑默认非级联
	CascadeFinalizer bool
	// AutoSync / SelfHeal 按环境绑定精细控制 syncPolicy.automated（nil 时按 !Takeover 默认开启）
	AutoSync *bool
	SelfHeal *bool
	// AllowCreateNamespace 控制 syncOptions 是否包含 CreateNamespace=true（nil 时默认 true）
	AllowCreateNamespace *bool
	// HPAManaged HPA 接管副本数时自动在对应工作负载 ignoreDifferences 追加 /spec/replicas
	HPAManaged bool
	// ApplicationID / EnvironmentID / EnvironmentName / Labels 顶层归属标签
	ApplicationID   string
	EnvironmentID   string
	EnvironmentName string
	Labels          map[string]string
}

// AutomatedEnabled 返回是否启用 syncPolicy.automated。
func (s ApplicationSpec) AutomatedEnabled() bool {
	if s.AutoSync != nil {
		return *s.AutoSync
	}
	return !s.Takeover
}

// SelfHealEnabled 返回 automated.selfHeal 开关（默认 true）。
func (s ApplicationSpec) SelfHealEnabled() bool {
	if s.SelfHeal != nil {
		return *s.SelfHeal
	}
	return true
}

// CreateNamespaceEnabled 返回 syncOptions 是否携带 CreateNamespace=true（默认 true）。
func (s ApplicationSpec) CreateNamespaceEnabled() bool {
	if s.AllowCreateNamespace != nil {
		return *s.AllowCreateNamespace
	}
	return true
}

// MergedLabels 构造顶层 metadata.labels，注入平台托管与环境精确归属标签。
func (s ApplicationSpec) MergedLabels() map[string]string {
	out := map[string]string{
		"app.kubernetes.io/managed-by": "unideploy",
	}
	if s.ApplicationID != "" {
		out["unideploy.io/application-id"] = s.ApplicationID
	}
	if s.EnvironmentID != "" {
		out["unideploy.io/environment-id"] = s.EnvironmentID
	}
	if s.EnvironmentName != "" {
		out["unideploy.io/environment-name"] = s.EnvironmentName
	}
	for k, v := range s.Labels {
		if strings.TrimSpace(k) != "" {
			out[k] = v
		}
	}
	return out
}

// MergedIgnoreDifferences 合并用户/系统 ignoreDifferences，并在 HPAManaged=true 时确保包含 /spec/replicas。
func (s ApplicationSpec) MergedIgnoreDifferences() []map[string]any {
	if !s.HPAManaged {
		return s.IgnoreDifferences
	}
	return EnsureReplicasIgnored(s.IgnoreDifferences, s.WorkloadKind)
}

// EnsureReplicasIgnored 在 apps/<Deployment|StatefulSet> 的 ignoreDifferences jsonPointers 中幂等注入 /spec/replicas；
// CronJob 无 spec.replicas 字段，保持原列表不变。
func EnsureReplicasIgnored(existing []map[string]any, workloadKind ...string) []map[string]any {
	targetKind := "Deployment"
	if len(workloadKind) > 0 {
		rawKind := strings.TrimSpace(workloadKind[0])
		switch {
		case strings.EqualFold(rawKind, "CronJob"):
			return existing
		case strings.EqualFold(rawKind, "StatefulSet"):
			targetKind = "StatefulSet"
		}
	}
	out := make([]map[string]any, 0, len(existing)+1)
	foundWorkload := false
	for _, entry := range existing {
		cloned, _ := cloneJSONValue(entry).(map[string]any)
		if cloned == nil {
			continue
		}
		if cloned["group"] == "apps" && cloned["kind"] == targetKind {
			foundWorkload = true
			seen := map[string]bool{"/spec/replicas": true}
			ptrs := []string{"/spec/replicas"}
			switch raw := cloned["jsonPointers"].(type) {
			case []string:
				for _, p := range raw {
					if p != "" && !seen[p] {
						seen[p] = true
						ptrs = append(ptrs, p)
					}
				}
			case []any:
				for _, item := range raw {
					if p, _ := item.(string); p != "" && !seen[p] {
						seen[p] = true
						ptrs = append(ptrs, p)
					}
				}
			}
			slices.Sort(ptrs)
			cloned["jsonPointers"] = ptrs
		}
		out = append(out, cloned)
	}
	if !foundWorkload {
		out = append([]map[string]any{{
			"group":        "apps",
			"kind":         targetKind,
			"jsonPointers": []string{"/spec/replicas"},
		}}, out...)
	}
	return out
}

func (c *Client) CreateApplication(ctx context.Context, spec ApplicationSpec) error {
	manifest, err := RenderApplicationMap(spec)
	if err != nil {
		return err
	}
	// upsert=true：应用已存在且 spec 不同（如镜像版本变化）时直接更新，避免 ArgoCD 400/409 分歧
	return c.do(ctx, http.MethodPost, "/api/v1/applications?upsert=true", manifest, nil)
}

func (c *Client) PostApplicationOnce(ctx context.Context, manifest map[string]any) error {
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return c.writeOnce(ctx, http.MethodPost, "/api/v1/applications", body)
}

// GetApplication 返回 Application 完整 manifest（读-改-写场景用）。
func (c *Client) GetApplication(ctx context.Context, name string) (map[string]any, error) {
	var app map[string]any
	if err := c.do(ctx, http.MethodGet, appPath(name), nil, &app); err != nil {
		return nil, err
	}
	return app, nil
}

// PutApplication 整体更新 Application
func (c *Client) PutApplication(ctx context.Context, name string, manifest map[string]any) error {
	return c.do(ctx, http.MethodPut, appPath(name), manifest, nil)
}

// PutApplicationInProject 按项目范围整体更新 Application（兼容项目域 Token）
func (c *Client) PutApplicationInProject(ctx context.Context, name, project string, manifest map[string]any) error {
	return c.withoutRedirects().do(ctx, http.MethodPut, appPathInProject(name, project), manifest, nil)
}

// PatchApplicationSpecInProject 优先使用带 UID + resourceVersion + project 断言的 JSON Patch
// 精确更新 spec 差异（避免全量 PUT 覆盖并发修改）；若对象未返回 uid/resourceVersion（如极简测试替身），
// 则回退到项目域 PutApplicationInProject。
func (c *Client) PatchApplicationSpecInProject(ctx context.Context, name, project string, live map[string]any, beforeSpec, afterSpec any) error {
	meta, _ := live["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	version, _ := meta["resourceVersion"].(string)
	if uid == "" || version == "" {
		return c.PutApplicationInProject(ctx, name, project, live)
	}
	ops := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": uid},
		{"op": "test", "path": "/metadata/resourceVersion", "value": version},
	}
	if project != "" {
		ops = append(ops, map[string]any{"op": "test", "path": "/spec/project", "value": project})
	}
	baseLen := len(ops)
	ops = appendSpecPatch(ops, "/spec", beforeSpec, afterSpec)
	if len(ops) == baseLen {
		return nil
	}
	patch, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	payload := map[string]string{"patchType": "json", "patch": string(patch)}
	if project != "" {
		payload["project"] = project
	}
	if namespace, _ := meta["namespace"].(string); namespace != "" {
		payload["appNamespace"] = namespace
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.writeOnce(ctx, http.MethodPatch, appPathInProject(name, project), body)
}

// DeleteApplicationInProject 按项目范围删除 Application（防止跨项目同名误删）
func (c *Client) DeleteApplicationInProject(ctx context.Context, name, project string) error {
	return c.withoutRedirects().do(ctx, http.MethodDelete, appPathInProject(name, project), nil, nil)
}

// ClearApplicationFinalizersInProject 非级联摘除前同时清空 spec.syncPolicy 与 metadata.finalizers（带 409 冲突重试），
// 防止残留 resources-finalizer 或 auto-sync prune 在解绑瞬间误级联销毁线上资源。
func (c *Client) ClearApplicationFinalizersInProject(ctx context.Context, name, project string) error {
	lock := applicationParamLock(name)
	lock.Lock()
	defer lock.Unlock()

	var lastErr error
	for i := 0; i < maxUpdateRetries; i++ {
		live, err := c.GetApplicationInProject(ctx, name, project)
		if err != nil {
			if errors.Is(err, ErrApplicationNotFound) {
				return nil
			}
			return err
		}
		meta, _ := live["metadata"].(map[string]any)
		spec, _ := live["spec"].(map[string]any)

		hasFinalizers := false
		if meta != nil {
			switch f := meta["finalizers"].(type) {
			case []any:
				hasFinalizers = len(f) > 0
			case []string:
				hasFinalizers = len(f) > 0
			}
		}
		hasSyncPolicy := false
		if spec != nil && spec["syncPolicy"] != nil {
			if sp, ok := spec["syncPolicy"].(map[string]any); !ok || len(sp) > 0 {
				hasSyncPolicy = true
			}
		}
		if !hasFinalizers && !hasSyncPolicy {
			return nil
		}
		if meta != nil {
			delete(meta, "finalizers")
		}
		if spec != nil {
			delete(spec, "syncPolicy")
		}
		err = c.PutApplicationInProject(ctx, name, project, live)
		if err == nil || errors.Is(err, ErrApplicationNotFound) {
			return nil
		}
		if !errors.Is(err, ErrConflict) {
			return err
		}
		lastErr = err
	}
	return lastErr
}

// DeleteApplicationWithCascade 按显式级联策略删除 Application：
// cascade=false（默认安全解绑）先清空 spec.syncPolicy 与 metadata.finalizers 再摘除 ArgoCD CR（保留集群运行负载）；
// cascade=true 级联销毁集群资源。404 视为已不存在幂等成功，其余错误原样上抛阻断后续删 Git 目录。
func (c *Client) DeleteApplicationWithCascade(ctx context.Context, name, project string, cascade bool) error {
	if !cascade {
		if err := c.ClearApplicationFinalizersInProject(ctx, name, project); err != nil {
			return err
		}
	}
	q := url.Values{}
	if cascade {
		q.Set("cascade", "true")
	} else {
		q.Set("cascade", "false")
	}
	if project != "" {
		q.Set("project", project)
	}
	path := appPath(name) + "?" + q.Encode()
	if err := c.withoutRedirects().do(ctx, http.MethodDelete, path, nil, nil); err != nil {
		if errors.Is(err, ErrApplicationNotFound) {
			return nil
		}
		return err
	}
	return nil
}

// maxUpdateRetries 读-改-写冲突重试上限：409 表示他人已先写入（resourceVersion 过期），
// 重新 GET 最新状态后再次应用修改；进程内互斥锁只防本副本并发，跨副本/外部修改靠重试收敛
const maxUpdateRetries = 3

func (c *Client) UpdateApplication(ctx context.Context, spec ApplicationSpec) error {
	var lastErr error
	for i := 0; i < maxUpdateRetries; i++ {
		var existing map[string]any
		if err := c.do(ctx, http.MethodGet, appPath(spec.Name), nil, &existing); err != nil {
			return err
		}
		manifest, err := RenderApplicationMap(spec)
		if err != nil {
			return err
		}
		existing["spec"] = manifest["spec"]
		err = c.do(ctx, http.MethodPut, appPath(spec.Name), existing, nil)
		if err == nil || !errors.Is(err, ErrConflict) {
			return err
		}
		lastErr = err
	}
	return lastErr
}

func (c *Client) EnsureApplication(ctx context.Context, spec ApplicationSpec) error {
	if err := c.CreateApplication(ctx, spec); err != nil {
		if errors.Is(err, ErrApplicationExists) {
			return c.UpdateApplication(ctx, spec)
		}
		return err
	}
	return nil
}

func (c *Client) GetApplicationInProject(ctx context.Context, name, project string) (map[string]any, error) {
	var app map[string]any
	err := c.withoutRedirects().do(ctx, http.MethodGet, appPathInProject(name, project), nil, &app)
	return app, err
}

func appPathInProject(name, project string) string {
	path := appPath(name)
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	return path
}

func (c *Client) EnsureApplicationChecked(ctx context.Context, spec ApplicationSpec, allowCreate bool, update func(live, desired map[string]any) (bool, error), verify func(live map[string]any) error) error {
	manifest, err := RenderApplicationMap(spec)
	if err != nil {
		return err
	}
	lock := applicationParamLock(spec.Name)
	lock.Lock()
	defer lock.Unlock()
	var originalUID string
	for i := 0; i < maxUpdateRetries; i++ {
		live, err := c.GetApplicationInProject(ctx, spec.Name, spec.Project)
		if i == 0 && allowCreate && errors.Is(err, ErrApplicationNotFound) {
			// Scoped 404 does not prove the name is unused in another project.
			return c.confirmApplicationWrite(ctx, spec, "", c.PostApplicationOnce(ctx, manifest), verify)
		}
		if err != nil {
			return err
		}
		meta, _ := live["metadata"].(map[string]any)
		uid, _ := meta["uid"].(string)
		version, _ := meta["resourceVersion"].(string)
		if originalUID != "" && uid != originalUID {
			return fmt.Errorf("%w: ArgoCD Application UID 已变更", ErrConflict)
		}
		before := cloneJSONValue(live["spec"])
		changed, err := update(live, manifest)
		if err != nil {
			return err
		}
		if !changed {
			return verify(live)
		}
		if uid == "" || version == "" {
			return errors.New("ArgoCD Application 未返回 UID 或 resourceVersion，无法安全更新")
		}
		originalUID = uid
		// ArgoCD 检查读取时的版本，但服务端后续更新不是 Kubernetes 原子 CAS。
		ops := []map[string]any{
			{"op": "test", "path": "/metadata/uid", "value": uid},
			{"op": "test", "path": "/metadata/resourceVersion", "value": version},
			{"op": "test", "path": "/spec/project", "value": spec.Project},
		}
		ops = appendSpecPatch(ops, "/spec", before, live["spec"])
		if len(ops) == 3 {
			return verify(live)
		}
		patch, err := json.Marshal(ops)
		if err != nil {
			return err
		}
		payload := map[string]string{"patchType": "json", "patch": string(patch), "project": spec.Project}
		if namespace, _ := meta["namespace"].(string); namespace != "" {
			payload["appNamespace"] = namespace
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		err = c.writeOnce(ctx, http.MethodPatch, appPathInProject(spec.Name, spec.Project), body)
		if !errors.Is(err, ErrConflict) {
			return c.confirmApplicationWrite(ctx, spec, uid, err, verify)
		}
	}
	return ErrConflict
}

func cloneJSONValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(value))
		for k, v := range value {
			result[k] = cloneJSONValue(v)
		}
		return result
	case []any:
		result := make([]any, len(value))
		for i, v := range value {
			result[i] = cloneJSONValue(v)
		}
		return result
	default:
		return value
	}
}

var jsonPointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

func appendSpecPatch(ops []map[string]any, path string, before, after any) []map[string]any {
	if reflect.DeepEqual(before, after) {
		return ops
	}
	oldMap, oldIsMap := before.(map[string]any)
	newMap, newIsMap := after.(map[string]any)
	if oldIsMap && newIsMap {
		for _, key := range slices.Sorted(maps.Keys(oldMap)) {
			if _, ok := newMap[key]; !ok {
				ops = append(ops, map[string]any{"op": "remove", "path": path + "/" + jsonPointerEscape.Replace(key)})
			}
		}
		for _, key := range slices.Sorted(maps.Keys(newMap)) {
			child := path + "/" + jsonPointerEscape.Replace(key)
			if previous, ok := oldMap[key]; ok {
				ops = appendSpecPatch(ops, child, previous, newMap[key])
			} else {
				ops = append(ops, map[string]any{"op": "add", "path": child, "value": newMap[key]})
			}
		}
		return ops
	}
	oldList, oldIsList := before.([]any)
	newList, newIsList := after.([]any)
	if oldIsList && newIsList && len(oldList) == len(newList) {
		for i := range oldList {
			ops = appendSpecPatch(ops, path+"/"+strconv.Itoa(i), oldList[i], newList[i])
		}
		return ops
	}
	return append(ops, map[string]any{"op": "replace", "path": path, "value": after})
}

type requestRejectedError struct{ message string }

func (e *requestRejectedError) Error() string { return e.message }

// IsWriteRejected distinguishes a definite refusal from a lost or ambiguous response.
func IsWriteRejected(err error) bool {
	var rejected *requestRejectedError
	return errors.As(err, &rejected) || errors.Is(err, ErrPermissionDenied) ||
		errors.Is(err, ErrApplicationExists) || errors.Is(err, ErrApplicationNotFound) || errors.Is(err, ErrConflict)
}

func (c *Client) confirmApplicationWrite(ctx context.Context, spec ApplicationSpec, uid string, writeErr error, verify func(map[string]any) error) error {
	if IsWriteRejected(writeErr) {
		return writeErr
	}
	live, err := c.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err == nil {
		meta, _ := live["metadata"].(map[string]any)
		if uid != "" && meta["uid"] != uid {
			return fmt.Errorf("%w: ArgoCD Application UID 已变更", ErrConflict)
		}
		err = verify(live)
	}
	if err == nil {
		return nil
	}
	if writeErr != nil {
		return fmt.Errorf("ArgoCD 写入结果未确认: %w", writeErr)
	}
	return err
}

// SpecInfoValue 读取 Application.spec.info 中指定键的值（非 Kustomize 场景跟踪键值用）。
func SpecInfoValue(app map[string]any, name string) string {
	spec, _ := app["spec"].(map[string]any)
	infos, _ := spec["info"].([]any)
	for _, raw := range infos {
		item, _ := raw.(map[string]any)
		if key, _ := item["name"].(string); key == name {
			val, _ := item["value"].(string)
			return val
		}
	}
	return ""
}

// SetSpecInfoValue 在 Application.spec.info 中写入或删除指定键值，返回是否发生变更。
func SetSpecInfoValue(app map[string]any, name, value string) bool {
	spec, ok := app["spec"].(map[string]any)
	if !ok {
		return false
	}
	infos, _ := spec["info"].([]any)
	if value == "" {
		if len(infos) == 0 {
			return false
		}
		kept := make([]any, 0, len(infos))
		removed := false
		for _, raw := range infos {
			item, _ := raw.(map[string]any)
			if key, _ := item["name"].(string); key == name {
				removed = true
				continue
			}
			kept = append(kept, raw)
		}
		if !removed {
			return false
		}
		if len(kept) == 0 {
			delete(spec, "info")
		} else {
			spec["info"] = kept
		}
		return true
	}
	for _, raw := range infos {
		item, _ := raw.(map[string]any)
		if key, _ := item["name"].(string); key == name {
			if cur, _ := item["value"].(string); cur == value {
				return false
			}
			item["value"] = value
			return true
		}
	}
	spec["info"] = append(infos, map[string]any{"name": name, "value": value})
	return true
}

// ArgoCD may hide a missing app as 403 if the project is not specified.
func (c *Client) HasApplication(ctx context.Context, name string, project string) (bool, error) {
	if _, err := c.GetApplicationInProject(ctx, name, project); err != nil {
		if errors.Is(err, ErrApplicationNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

type ApplicationHistoryRef struct {
	Revision   string    `json:"revision,omitempty"`
	DeployedAt time.Time `json:"deployed_at,omitempty"`
}

type ApplicationStatus struct {
	Images       []string                `json:"images,omitempty"`
	Health       string                  `json:"health"`
	Sync         string                  `json:"sync"`
	SyncRevision string                  `json:"sync_revision,omitempty"`
	ReconciledAt time.Time               `json:"reconciled_at,omitempty"`
	History      []ApplicationHistoryRef `json:"history,omitempty"`
}

func StatusFromApplication(app map[string]any) *ApplicationStatus {
	status, _ := app["status"].(map[string]any)
	health, _ := status["health"].(map[string]any)
	sync, _ := status["sync"].(map[string]any)
	healthStatus, _ := health["status"].(string)
	syncStatus, _ := sync["status"].(string)
	syncRevision, _ := sync["revision"].(string)
	summary, _ := status["summary"].(map[string]any)
	images, _ := summary["images"].([]any)
	out := &ApplicationStatus{
		Health:       orUnknown(healthStatus),
		Sync:         orUnknown(syncStatus),
		SyncRevision: strings.TrimSpace(syncRevision),
	}
	if reconciled, _ := status["reconciledAt"].(string); reconciled != "" {
		if ts, err := time.Parse(time.RFC3339, reconciled); err == nil {
			out.ReconciledAt = ts
		}
	}
	if rawHistory, _ := status["history"].([]any); len(rawHistory) > 0 {
		out.History = make([]ApplicationHistoryRef, 0, len(rawHistory))
		for _, item := range rawHistory {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rev, _ := m["revision"].(string)
			rev = strings.TrimSpace(rev)
			if rev == "" {
				continue
			}
			entry := ApplicationHistoryRef{Revision: rev}
			if deployedAt, _ := m["deployedAt"].(string); deployedAt != "" {
				if ts, err := time.Parse(time.RFC3339, deployedAt); err == nil {
					entry.DeployedAt = ts
				}
			}
			out.History = append(out.History, entry)
		}
	}
	for _, image := range images {
		if ref, ok := image.(string); ok {
			out.Images = append(out.Images, ref)
		}
	}
	return out
}

// ResourcesFromApplication 直接从 Application.status.resources 提取托管资源清单与健康状态，
// 避免在终态观测收敛瞬间额外发一次 /resource-tree 请求。
func ResourcesFromApplication(app map[string]any) []ResourceNode {
	status, _ := app["status"].(map[string]any)
	raw, _ := status["resources"].([]any)
	if len(raw) == 0 {
		return nil
	}
	str := func(v any) string {
		s, _ := v.(string)
		return s
	}
	nodes := make([]ResourceNode, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		node := ResourceNode{
			Group:     str(m["group"]),
			Kind:      str(m["kind"]),
			Namespace: str(m["namespace"]),
			Name:      str(m["name"]),
		}
		if health, ok := m["health"].(map[string]any); ok {
			node.Health = str(health["status"])
		}
		if node.Kind == "" && node.Name == "" {
			continue
		}
		nodes = append(nodes, node)
	}
	return nodes
}

func (c *Client) GetApplicationStatus(ctx context.Context, name string) (*ApplicationStatus, error) {
	app, err := c.GetApplication(ctx, name)
	if err != nil {
		return nil, err
	}
	return StatusFromApplication(app), nil
}

// ApplicationSummary 是应用列表的精简视图
type ApplicationSummary struct {
	Name                 string
	Health               string
	Sync                 string
	DestinationServer    string
	DestinationNamespace string
	Project              string
	RepoURL              string
	Path                 string
	Labels               map[string]string
	AutoSync             bool
	Takeover             bool
	OperationPhase       string
}

// ListApplications 返回 ArgoCD 实例中的应用列表（仪表盘健康统计与漂移分类用）
func (c *Client) ListApplications(ctx context.Context) ([]ApplicationSummary, error) {
	var payload struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Health struct {
					Status string `json:"status"`
				} `json:"health"`
				Sync struct {
					Status string `json:"status"`
				} `json:"sync"`
				OperationState struct {
					Phase string `json:"phase"`
				} `json:"operationState"`
			} `json:"status"`
			Spec struct {
				Project string `json:"project"`
				Source  struct {
					RepoURL string `json:"repoURL"`
					Path    string `json:"path"`
				} `json:"source"`
				Destination struct {
					Server    string `json:"server"`
					Namespace string `json:"namespace"`
				} `json:"destination"`
				SyncPolicy *struct {
					Automated *struct {
						Enabled *bool `json:"enabled"`
					} `json:"automated"`
				} `json:"syncPolicy"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/applications", nil, &payload); err != nil {
		return nil, err
	}
	apps := make([]ApplicationSummary, 0, len(payload.Items))
	for _, item := range payload.Items {
		autoSync := false
		if item.Spec.SyncPolicy != nil && item.Spec.SyncPolicy.Automated != nil {
			autoSync = item.Spec.SyncPolicy.Automated.Enabled == nil || *item.Spec.SyncPolicy.Automated.Enabled
		}
		apps = append(apps, ApplicationSummary{
			Name:                 item.Metadata.Name,
			Health:               orUnknown(item.Status.Health.Status),
			Sync:                 orUnknown(item.Status.Sync.Status),
			DestinationServer:    item.Spec.Destination.Server,
			DestinationNamespace: item.Spec.Destination.Namespace,
			Project:              item.Spec.Project,
			RepoURL:              item.Spec.Source.RepoURL,
			Path:                 item.Spec.Source.Path,
			Labels:               item.Metadata.Labels,
			AutoSync:             autoSync,
			Takeover:             item.Metadata.Labels["unideploy.io/takeover"] == "true",
			OperationPhase:       item.Status.OperationState.Phase,
		})
	}
	return apps, nil
}

func (c *Client) SyncApplication(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodPost, appPath(name)+"/sync", map[string]any{}, nil)
}

func (c *Client) SyncApplicationInProject(ctx context.Context, name, project string) error {
	return c.SyncApplicationInProjectWithRevision(ctx, name, project, "")
}

// SyncApplicationInProjectWithRevision 按项目触发手动同步，可选指定目标 Git revision（PureGitOps 锚定本次提交）。
func (c *Client) SyncApplicationInProjectWithRevision(ctx context.Context, name, project, revision string) error {
	payload := map[string]string{"project": project}
	if strings.TrimSpace(revision) != "" {
		payload["revision"] = strings.TrimSpace(revision)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.writeOnce(ctx, http.MethodPost, appPath(name)+"/sync", body)
}

const SyncRequestInfo = "unideploy.sync-request"

func ApplicationHasSyncRequest(live map[string]any, requestID string) bool {
	_, observed := ApplicationSyncRequestPhase(live, requestID)
	return observed || syncRequestMatches(live["operation"], requestID)
}

func ApplicationSyncRequestPhase(live map[string]any, requestID string) (string, bool) {
	status, _ := live["status"].(map[string]any)
	state, _ := status["operationState"].(map[string]any)
	phase, _ := state["phase"].(string)
	return phase, syncRequestMatches(state["operation"], requestID)
}

func syncRequestMatches(raw any, requestID string) bool {
	if requestID == "" {
		return false
	}
	operation, _ := raw.(map[string]any)
	infos, _ := operation["info"].([]any)
	matched := false
	for _, rawInfo := range infos {
		info, _ := rawInfo.(map[string]any)
		if info["name"] != SyncRequestInfo {
			continue
		}
		if matched || info["value"] != requestID {
			return false
		}
		matched = true
	}
	return matched
}

func (c *Client) SyncApplicationTracked(ctx context.Context, name, project, requestID string) error {
	return c.SyncApplicationTrackedWithRevision(ctx, name, project, requestID, "")
}

// SyncApplicationTrackedWithRevision 发送带幂等请求标识与可选目标 Git Revision 的 ArgoCD 同步请求，
// 防止 repo-server 缓存滞后时将刚提交前的旧 Git SHA 同步下发。
func (c *Client) SyncApplicationTrackedWithRevision(ctx context.Context, name, project, requestID, revision string) error {
	payload := map[string]any{
		"project": project,
		"infos":   []map[string]string{{"name": SyncRequestInfo, "value": requestID}},
	}
	if rev := strings.TrimSpace(revision); rev != "" {
		payload["revision"] = rev
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.writeOnce(ctx, http.MethodPost, appPath(name)+"/sync", body)
}

// A timeout may hide an accepted write; the caller must read back instead of resending.
func (c *Client) writeOnce(ctx context.Context, method, path string, body []byte) error {
	start := time.Now()
	err := c.withoutRedirects().doOnce(ctx, method, path, body, nil)
	metrics.ObserveExternalCall("argocd", time.Since(start).Seconds(), err != nil)
	return err
}

func (c *Client) withoutRedirects() *Client {
	h := *c.http
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	copy := *c
	copy.http = &h
	return &copy
}

type VersionInfo struct {
	Version string `json:"version"`
}

func (c *Client) GetVersion(ctx context.Context) (*VersionInfo, error) {
	var info VersionInfo
	if err := c.do(ctx, http.MethodGet, "/api/v1/version", nil, &info); err != nil {
		if errors.Is(err, ErrEndpointNotFound) {
			// 部分网关（SSO 代理等）不放行 /api/v1/version，回退到 session/userinfo 验证服务可达
			if uerr := c.do(ctx, http.MethodGet, "/api/v1/session/userinfo", nil, nil); uerr != nil {
				return nil, uerr
			}
			return &VersionInfo{Version: "unknown（网关未放行 /api/v1/version，服务可达）"}, nil
		}
		return nil, err
	}
	return &info, nil
}

// GetProject 查询指定 ArgoCD AppProject 是否存在且当前 Token 有读取权限（环境连通性测试校验用）。
func (c *Client) GetProject(ctx context.Context, name string) (map[string]any, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "default"
	}
	var proj map[string]any
	if err := c.withoutRedirects().do(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(name), nil, &proj); err != nil {
		return nil, err
	}
	return proj, nil
}

type ResourceNode struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Health    string `json:"health"`
}

type resourceTreeResponse struct {
	Nodes []struct {
		// ArgoCD 不同版本字段位置不同：资源标识在顶层或 resourceRef 内，两者兼容取值
		Group       string `json:"group"`
		Kind        string `json:"kind"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
		ResourceRef struct {
			Group     string `json:"group"`
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"resourceRef"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
	} `json:"nodes"`
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *Client) GetResourceTree(ctx context.Context, name string) ([]ResourceNode, error) {
	return c.GetResourceTreeInProject(ctx, name, "", "")
}

func (c *Client) GetResourceTreeInProject(ctx context.Context, name, project, appNamespace string) ([]ResourceNode, error) {
	path := appPath(name) + "/resource-tree"
	query := url.Values{}
	if project != "" {
		query.Set("project", project)
	}
	if appNamespace != "" {
		query.Set("appNamespace", appNamespace)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var tree resourceTreeResponse
	if err := c.withoutRedirects().do(ctx, http.MethodGet, path, nil, &tree); err != nil {
		return nil, err
	}
	nodes := make([]ResourceNode, 0, len(tree.Nodes))
	for _, n := range tree.Nodes {
		nodes = append(nodes, ResourceNode{
			Group:     firstNonEmpty(n.Group, n.ResourceRef.Group),
			Kind:      firstNonEmpty(n.Kind, n.ResourceRef.Kind),
			Namespace: firstNonEmpty(n.Namespace, n.ResourceRef.Namespace),
			Name:      firstNonEmpty(n.Name, n.ResourceRef.Name),
			Health:    orUnknown(n.Health.Status),
		})
	}
	return nodes, nil
}

func orUnknown(s string) string {
	if s == "" {
		return "Unknown"
	}
	return s
}

// ManagedResource ArgoCD managed-resources 接口返回的单个受管资源状态（含 live/target/normalized 文本）
type ManagedResource struct {
	Group               string `json:"group"`
	Version             string `json:"version"`
	Kind                string `json:"kind"`
	Namespace           string `json:"namespace"`
	Name                string `json:"name"`
	TargetState         string `json:"targetState"`
	LiveState           string `json:"liveState"`
	NormalizedLiveState string `json:"normalizedLiveState"`
	PredictedLiveState  string `json:"predictedLiveState"`
	Diff                string `json:"diff"`
	Modified            bool   `json:"modified"`
}

// GetManagedResources 拉取 ArgoCD 应用受管资源的精确差异状态（用于漂移字段级定位与一键加免管）
func (c *Client) GetManagedResources(ctx context.Context, name, project string) ([]ManagedResource, error) {
	path := appPath(name) + "/managed-resources"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	var resp struct {
		Items []ManagedResource `json:"items"`
	}
	if err := c.withoutRedirects().do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

// RefreshApplicationInProject 触发 ArgoCD 对指定项目下应用的 Git 硬刷新，
// 避免纯 GitOps 提交 values.yaml 后干等 3 分钟默认轮询周期。
func (c *Client) RefreshApplicationInProject(ctx context.Context, name, project string) error {
	path := appPathInProject(name, project)
	if strings.Contains(path, "?") {
		path += "&refresh=hard"
	} else {
		path += "?refresh=hard"
	}
	return c.withoutRedirects().do(ctx, http.MethodGet, path, nil, nil)
}
