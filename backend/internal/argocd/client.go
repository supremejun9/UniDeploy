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
	"regexp"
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
	// ErrMissingHelmSource 表示 Application 既无 spec.source 也无 spec.sources，无法更新 Helm 参数
	ErrMissingHelmSource = errors.New("ArgoCD Application 缺少 Helm source 配置")
)

// DefaultReplicaParamKey 是 Helm 副本数参数的标准键名，与 Application 模板保持统一；
// Chart 使用非标准键名时通过 ApplicationSpec.ReplicaParamKey 覆盖
const DefaultReplicaParamKey = "replicaCount"

// ImagePullSecretParamKey 是 Helm 镜像拉取凭证参数键（列表首项）：模板 values 的
// imagePullSecrets[0].name（generic 系 chart 以 {{- with .Values.imagePullSecrets }}
// 条件渲染，参数注入空数组时字段自动消失）
const ImagePullSecretParamKey = "imagePullSecrets[0].name"

// ImagePullSecretParamKeyAt 指定列表索引的拉取凭证参数键。平台凭证追加在
// values 既有 imagePullSecrets 列表末尾（索引=列表长度），不顶替应用原有凭证
func ImagePullSecretParamKeyAt(index int) string {
	return fmt.Sprintf("imagePullSecrets[%d].name", index)
}

var imagePullSecretParamPattern = regexp.MustCompile(`^imagePullSecrets\[\d+]\.name$`)

// MinReplicas 是副本数兜底下限（ArgoCD/K8s 渲染 replicaCount<=0 会导致 Deployment 非法）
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
	ValuesFiles       []string
	ReleaseName       string
	UseValuesReplicas bool
	Name              string
	// Project ArgoCD AppProject 名：平台与接管应用统一按环境名派生（环境 dev → project dev）
	Project string
	// SystemNamespace Application 自身所在命名空间；空值渲染为 argocd
	SystemNamespace string
	RepoURL         string
	TargetRevision  string
	Path            string
	// Takeover 接管形态开关：不渲染 finalizer、syncPolicy.automated 与
	// image.tag 参数（接管瞬间不得突变工作负载，三项由接管渲染方追加标签）
	Takeover bool
	// PureGitOps 纯 GitOps 模式（S5）：镜像版本由 Git values.yaml 承载，不向 ArgoCD
	// 渲染 image.tag 参数，避免 helm.parameters 高优先级覆盖 Git values.yaml 与漂移回填
	PureGitOps           bool
	DestinationNamespace string
	DestinationServer    string
	ImageTag             string
	// Replicas 期望副本数（helm 参数 replicaCount；<=0 时渲染为 1）
	Replicas int
	// ReplicaParamKey Helm 副本数参数键名；空值渲染为 DefaultReplicaParamKey（replicaCount），
	// Chart 使用非标准键名（如 replicas）时显式覆盖，保证与 SetHelmParameters 使用同一键名
	ReplicaParamKey string
	// ImagePullSecret 镜像拉取凭证 Secret 名（helm 参数 imagePullSecrets[N].name）；
	// 空值不渲染该参数（同时实现解绑时参数清除）
	ImagePullSecret string
	// ImagePullSecretIndex 拉取凭证注入的列表索引：取 values 既有 imagePullSecrets
	// 列表长度（追加语义），避免 [0] 顶替应用原有第一项凭证
	ImagePullSecretIndex int
	// IgnoreDifferences ArgoCD 差异免管规则（spec.ignoreDifferences 原样透传）：
	// 反推/种子模板无法复现的集群侧字段（如原 chart 的 checksum/* 注解）在此登记，
	// 避免 ArgoCD 永久显示 drift。仅显式传入时渲染
	IgnoreDifferences []map[string]any
	// Kustomize 纯 Kustomize 目录编排模式（v2.0 标配）：source 仅输出 repoURL/targetRevision/path，绝不输出 helm 块
	Kustomize bool
	// CascadeFinalizer 显式挂载 resources-finalizer.argocd.argoproj.io；v2.0 默认 false 确保解绑默认非级联
	CascadeFinalizer bool
	// AutoSync / SelfHeal 按环境绑定精细控制 syncPolicy.automated（nil 时按 !Takeover 默认开启）
	AutoSync *bool
	SelfHeal *bool
	// AllowCreateNamespace 控制 syncOptions 是否包含 CreateNamespace=true（nil 时默认 true）
	AllowCreateNamespace *bool
	// HPAManaged HPA 接管副本数时自动在 apps/Deployment ignoreDifferences 追加 /spec/replicas
	HPAManaged bool
	// ApplicationID / EnvironmentID / EnvironmentName / Labels 顶层归属标签
	ApplicationID   string
	EnvironmentID   string
	EnvironmentName string
	Labels          map[string]string
}

// IsHelmMode 判断是否渲染 legacy helm 块；v2.0 Kustomize 模式恒返回 false。
func (s ApplicationSpec) IsHelmMode() bool {
	if s.Kustomize {
		return false
	}
	return len(s.ValuesFiles) > 0 || s.ReleaseName != "" || s.ImageTag != "" || s.ImagePullSecret != ""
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
	return EnsureReplicasIgnored(s.IgnoreDifferences)
}

// EnsureReplicasIgnored 在 apps/Deployment 的 ignoreDifferences jsonPointers 中幂等注入 /spec/replicas。
func EnsureReplicasIgnored(existing []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(existing)+1)
	foundDeployment := false
	for _, entry := range existing {
		cloned, _ := cloneJSONValue(entry).(map[string]any)
		if cloned == nil {
			continue
		}
		if cloned["group"] == "apps" && cloned["kind"] == "Deployment" {
			foundDeployment = true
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
	if !foundDeployment {
		out = append([]map[string]any{{
			"group":        "apps",
			"kind":         "Deployment",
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

// ClearApplicationFinalizersInProject 非级联摘除前清理历史残留 finalizers，防止误级联销毁线上资源。
func (c *Client) ClearApplicationFinalizersInProject(ctx context.Context, name, project string) error {
	live, err := c.GetApplicationInProject(ctx, name, project)
	if err != nil {
		if errors.Is(err, ErrApplicationNotFound) {
			return nil
		}
		return err
	}
	meta, _ := live["metadata"].(map[string]any)
	if meta == nil {
		return nil
	}
	rawFinalizers, has := meta["finalizers"]
	if !has || rawFinalizers == nil {
		return nil
	}
	switch f := rawFinalizers.(type) {
	case []any:
		if len(f) == 0 {
			return nil
		}
	case []string:
		if len(f) == 0 {
			return nil
		}
	}
	delete(meta, "finalizers")
	return c.PutApplicationInProject(ctx, name, project, live)
}

// DeleteApplicationWithCascade 按显式级联策略删除 Application：
// cascade=false（默认安全解绑）只摘除 ArgoCD CR 保留集群运行负载；cascade=true 级联销毁集群资源。
func (c *Client) DeleteApplicationWithCascade(ctx context.Context, name, project string, cascade bool) error {
	if !cascade {
		_ = c.ClearApplicationFinalizersInProject(ctx, name, project)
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
	return c.withoutRedirects().do(ctx, http.MethodDelete, path, nil, nil)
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

// PatchDeploymentImage 镜像/拉取凭证参数读改写。imagePullSecrets[*].name 参数族
// 由平台独占：注入前清除其他索引的历史注入（values 列表长度变化后残留参数会
// 顶替原有凭证），解绑（pullSecret 为空）时清除全部索引
func PatchDeploymentImage(source map[string]any, tag, pullSecret string, pullSecretIndex int) (bool, error) {
	manifest := map[string]any{"spec": map[string]any{"source": source}}
	changed := false
	if HelmParameterValue(manifest, "image.tag") != tag {
		if tag == "" {
			removed, _ := removeHelmParameter(source, "image.tag")
			changed = changed || removed
		} else {
			updated, err := upsertHelmParameter(source, "image.tag", tag)
			if err != nil {
				return false, err
			}
			changed = changed || updated
		}
	}
	key := ImagePullSecretParamKeyAt(pullSecretIndex)
	if pullSecret != "" && HelmParameterValue(manifest, key) == pullSecret && !hasStrayPullSecretParams(source, key) {
		return changed, nil
	}
	helm, _ := source["helm"].(map[string]any)
	params, _ := helm["parameters"].([]any)
	for _, p := range params {
		param, _ := p.(map[string]any)
		name, _ := param["name"].(string)
		if imagePullSecretParamPattern.MatchString(name) && name != key {
			removed, _ := removeHelmParameter(source, name)
			changed = changed || removed
		}
	}
	if pullSecret == "" {
		removed, _ := removeHelmParameter(source, key)
		return changed || removed, nil
	}
	updated, err := upsertHelmParameter(source, key, pullSecret)
	if err != nil {
		return false, err
	}
	return changed || updated, nil
}

// hasStrayPullSecretParams 是否存在注入索引之外的平台拉取凭证参数
func hasStrayPullSecretParams(source map[string]any, key string) bool {
	helm, _ := source["helm"].(map[string]any)
	params, _ := helm["parameters"].([]any)
	for _, p := range params {
		param, _ := p.(map[string]any)
		name, _ := param["name"].(string)
		if imagePullSecretParamPattern.MatchString(name) && name != key {
			return true
		}
	}
	return false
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

// SetHelmParameters 单次读-改-写批量设置 Helm 参数（兼容 spec.source 与
// spec.sources 两种结构）：value 为空删除该参数（解绑镜像拉取凭证等清除场景），
// 参数本就不存在时视为已达标；replicaCount 值小于 MinReplicas 时兜底为
// MinReplicas。全部 source 均无 helm 配置时报 ErrMissingHelmSource，所有参数
// 均已达标时不发起 PUT。同一应用的读改写按应用名粒度互斥锁串行化；
// 跨副本/外部修改引发的 409 冲突重新 GET 后重试
func (c *Client) SetHelmParameters(ctx context.Context, appName string, params map[string]string) error {
	if appName == "" || len(params) == 0 {
		return errors.New("应用名与参数不能为空")
	}

	lock := applicationParamLock(appName)
	lock.Lock()
	defer lock.Unlock()

	var lastErr error
	for i := 0; i < maxUpdateRetries; i++ {
		var app map[string]any
		if err := c.do(ctx, http.MethodGet, appPath(appName), nil, &app); err != nil {
			return err
		}
		spec, ok := app["spec"].(map[string]any)
		if !ok {
			return fmt.Errorf("%w: %s", ErrMissingHelmSource, appName)
		}
		writable := false
		changed := false
		apply := func(src map[string]any) {
			for key, value := range params {
				if value == "" {
					found, has := removeHelmParameter(src, key)
					writable = writable || has
					changed = changed || found
					continue
				}
				if key == DefaultReplicaParamKey {
					if n, err := strconv.Atoi(value); err == nil && n < MinReplicas {
						value = strconv.Itoa(MinReplicas)
					}
				}
				ok, err := upsertHelmParameter(src, key, value)
				if err != nil {
					return
				}
				writable = writable || ok
				changed = changed || ok
			}
		}
		if src, ok := spec["source"].(map[string]any); ok {
			apply(src)
		}
		if sources, ok := spec["sources"].([]any); ok {
			for _, s := range sources {
				src, ok := s.(map[string]any)
				if !ok {
					continue
				}
				apply(src)
			}
		}
		if !writable {
			return fmt.Errorf("%w: %s", ErrMissingHelmSource, appName)
		}
		if !changed {
			return nil
		}
		err := c.do(ctx, http.MethodPut, appPath(appName), app, nil)
		if err == nil || !errors.Is(err, ErrConflict) {
			return err
		}
		lastErr = err
	}
	return lastErr
}

// removeHelmParameter 从单个 source 的 helm.parameters 中删除指定参数。
// 返回（是否删除了参数，source 是否存在 helm 配置）
func removeHelmParameter(source map[string]any, key string) (bool, bool) {
	helm, ok := source["helm"].(map[string]any)
	if !ok {
		return false, false
	}
	params, ok := helm["parameters"].([]any)
	if !ok {
		return false, true
	}
	kept := make([]any, 0, len(params))
	removed := false
	for _, p := range params {
		param, ok := p.(map[string]any)
		if !ok {
			kept = append(kept, p)
			continue
		}
		if name, _ := param["name"].(string); name == key {
			removed = true
			continue
		}
		kept = append(kept, p)
	}
	if removed {
		if len(kept) == 0 {
			delete(helm, "parameters")
		} else {
			helm["parameters"] = kept
		}
	}
	return removed, true
}

// HelmParameterValue 读取应用清单 source / sources[].helm.parameters 中的参数值，
// 多 source 时返回首个命中；未配置返回空串（Webhook 收敛前比对目标镜像用）
func HelmParameterValue(app map[string]any, name string) string {
	spec, _ := app["spec"].(map[string]any)
	read := func(source map[string]any) string {
		helm, ok := source["helm"].(map[string]any)
		if !ok {
			return ""
		}
		params, ok := helm["parameters"].([]any)
		if !ok {
			return ""
		}
		for _, p := range params {
			param, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if key, _ := param["name"].(string); key == name {
				value, _ := param["value"].(string)
				return value
			}
		}
		return ""
	}
	if source, ok := spec["source"].(map[string]any); ok {
		if v := read(source); v != "" {
			return v
		}
	}
	sources, ok := spec["sources"].([]any)
	if !ok {
		return ""
	}
	for _, s := range sources {
		source, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if v := read(source); v != "" {
			return v
		}
	}
	return ""
}

// upsertHelmParameter 在单个 source 的 helm.parameters 中更新或追加参数；
// source 无 helm 配置时补齐。返回是否命中了可写的 source
func upsertHelmParameter(source map[string]any, key, value string) (bool, error) {
	helm, ok := source["helm"].(map[string]any)
	if !ok {
		source["helm"] = map[string]any{
			"parameters": []any{map[string]any{"name": key, "value": value}},
		}
		return true, nil
	}
	params, ok := helm["parameters"].([]any)
	if !ok {
		params = []any{}
	}
	for _, p := range params {
		param, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := param["name"].(string); name == key {
			param["value"] = value
			return true, nil
		}
	}
	helm["parameters"] = append(params, map[string]any{"name": key, "value": value})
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

// HistoryEntry 是 ArgoCD 部署历史的一条记录；ImageTag 从 source.helm.parameters 的 image.tag 参数中提取
type HistoryEntry struct {
	ID         int       `json:"id"`
	Revision   string    `json:"revision"`
	DeployedAt time.Time `json:"deployed_at"`
	ImageTag   string    `json:"image_tag"`
}

type helmParameters struct {
	Parameters []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"parameters"`
}

type applicationSource struct {
	Helm *helmParameters `json:"helm"`
}

type applicationHistoryResponse struct {
	Status struct {
		History []struct {
			ID         int                 `json:"id"`
			Revision   string              `json:"revision"`
			DeployedAt time.Time           `json:"deployedAt"`
			Source     *applicationSource  `json:"source"`
			Sources    []applicationSource `json:"sources"`
		} `json:"history"`
	} `json:"status"`
}

func (c *Client) GetApplicationHistory(ctx context.Context, name string) ([]HistoryEntry, error) {
	var app applicationHistoryResponse
	if err := c.do(ctx, http.MethodGet, appPath(name), nil, &app); err != nil {
		return nil, err
	}
	history := make([]HistoryEntry, 0, len(app.Status.History))
	for _, h := range app.Status.History {
		entry := HistoryEntry{ID: h.ID, Revision: h.Revision, DeployedAt: h.DeployedAt}
		extract := func(src *applicationSource) {
			if src == nil || src.Helm == nil || entry.ImageTag != "" {
				return
			}
			for _, p := range src.Helm.Parameters {
				if p.Name == "image.tag" {
					entry.ImageTag = p.Value
					return
				}
			}
		}
		extract(h.Source)
		for i := range h.Sources {
			extract(&h.Sources[i])
		}
		history = append(history, entry)
	}
	return history, nil
}

// FindHistoryIDByImageTag 在部署历史中查找部署过指定镜像 Tag 的最新记录
func FindHistoryIDByImageTag(history []HistoryEntry, imageTag string) (int, bool) {
	found := false
	historyID := -1
	for _, h := range history {
		if h.ImageTag == imageTag && h.ID > historyID {
			historyID = h.ID
			found = true
		}
	}
	return historyID, found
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

func (c *Client) RollbackApplication(ctx context.Context, name string, historyID int) error {
	body := map[string]any{"id": historyID}
	return c.do(ctx, http.MethodPost, appPath(name)+"/rollback", body, nil)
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
