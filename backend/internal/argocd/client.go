package argocd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/rt"
)

var (
	ErrApplicationNotFound = errors.New("argocd application not found")
	ErrApplicationExists   = errors.New("argocd application already exists")
	// ErrConflict 表示 PUT 更新冲突（携带的 resourceVersion 已过期）：
	// 多副本部署或外部直接修改 ArgoCD 时的读-改-写竞态，应重新 GET 后重试
	ErrConflict = errors.New("argocd application modified concurrently")
	// ErrEndpointNotFound 表示 ArgoCD 网关未放行某个非核心接口（如 /api/v1/version）
	ErrEndpointNotFound = errors.New("ArgoCD 接口不存在，请确认地址指向 ArgoCD 根路径")
	// ErrMissingHelmSource 表示 Application 既无 spec.source 也无 spec.sources，无法更新 Helm 参数
	ErrMissingHelmSource = errors.New("ArgoCD Application 缺少 Helm source 配置")
)

// DefaultReplicaParamKey 是 Helm 副本数参数的标准键名，与 Application 模板保持统一；
// Chart 使用非标准键名时通过 ApplicationSpec.ReplicaParamKey 覆盖
const DefaultReplicaParamKey = "replicaCount"

// ImagePullSecretParamKey 是 Helm 镜像拉取凭证参数键：模板 values 的
// imagePullSecrets[0].name（generic 系 chart 以 {{- with .Values.imagePullSecrets }}
// 条件渲染，参数注入空数组时字段自动消失）
const ImagePullSecretParamKey = "imagePullSecrets[0].name"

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
		http:    &http.Client{Timeout: 15 * time.Second},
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
	case http.StatusNotFound:
		if strings.HasPrefix(path, "/api/v1/applications") {
			return fmt.Errorf("%w: %s %s（HTTP 404）", ErrApplicationNotFound, method, path)
		}
		return fmt.Errorf("%w（HTTP 404）: %s %s: %s", ErrEndpointNotFound, method, path, truncate(string(data), 256))
	case http.StatusConflict:
		// POST 409 = 应用已存在（创建语义）；其余方法 409 = 并发修改冲突
		if method == http.MethodPost {
			return ErrApplicationExists
		}
		return fmt.Errorf("%w: %s %s（HTTP 409）", ErrConflict, method, path)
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
	Takeover             bool
	DestinationNamespace string
	DestinationServer    string
	ImageTag             string
	// Replicas 期望副本数（helm 参数 replicaCount；<=0 时渲染为 1）
	Replicas int
	// ReplicaParamKey Helm 副本数参数键名；空值渲染为 DefaultReplicaParamKey（replicaCount），
	// Chart 使用非标准键名（如 replicas）时显式覆盖，保证与 SetHelmParameters 使用同一键名
	ReplicaParamKey string
	// ImagePullSecret 镜像拉取凭证 Secret 名（helm 参数 imagePullSecrets[0].name）；
	// 空值不渲染该参数（全量 PUT 语义下同时实现解绑时参数清除）
	ImagePullSecret string
}

func (c *Client) CreateApplication(ctx context.Context, spec ApplicationSpec) error {
	manifest, err := RenderApplicationMap(spec)
	if err != nil {
		return err
	}
	// upsert=true：应用已存在且 spec 不同（如镜像版本变化）时直接更新，避免 ArgoCD 400/409 分歧
	return c.do(ctx, http.MethodPost, "/api/v1/applications?upsert=true", manifest, nil)
}

// PostApplication 创建 Application（不带 upsert：已存在返回 ErrApplicationExists，
// 供接管等"冲突即失败"场景）
func (c *Client) PostApplication(ctx context.Context, manifest map[string]any) error {
	return c.do(ctx, http.MethodPost, "/api/v1/applications", manifest, nil)
}

// GetApplication 返回 Application 完整 manifest（读-改-写场景用）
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

// DeleteApplication 删除 Application（级联删除行为由 ArgoCD 侧 finalizer 配置决定）
func (c *Client) DeleteApplication(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, appPath(name), nil, nil)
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

// HasApplication 判断 ArgoCD Application 是否已存在：
// 回滚/审批执行以「仅 patch 镜像参数」为首选路径的前置判断，
// 应用不存在（首次部署/被外部删除）时由调用方回退完整创建
func (c *Client) HasApplication(ctx context.Context, name string, project string) (bool, error) {
	var app map[string]any
	// 显式指定项目，ArgoCD 才会对不属于该项目的应用返回 404；
	// 未指定时可能返回用于隐藏存在性的 403。
	// 真正的权限不足仍应返回错误，不能将所有 403 当作不存在。
	if err := c.do(ctx, http.MethodGet, appPath(name)+"?project="+url.QueryEscape(project), nil, &app); err != nil {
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
		helm["parameters"] = kept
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

type ApplicationStatus struct {
	Images []string `json:"images,omitempty"`
	Health string   `json:"health"`
	Sync   string   `json:"sync"`
}

type applicationResponse struct {
	Status struct {
		Summary struct {
			Images []string `json:"images"`
		} `json:"summary"`
		Health struct {
			Status string `json:"status"`
		} `json:"health"`
		Sync struct {
			Status string `json:"status"`
		} `json:"sync"`
	} `json:"status"`
}

func (c *Client) GetApplicationStatus(ctx context.Context, name string) (*ApplicationStatus, error) {
	var app applicationResponse
	if err := c.do(ctx, http.MethodGet, appPath(name), nil, &app); err != nil {
		return nil, err
	}
	return &ApplicationStatus{
		Images: app.Status.Summary.Images,
		Health: orUnknown(app.Status.Health.Status),
		Sync:   orUnknown(app.Status.Sync.Status),
	}, nil
}

// ApplicationSummary 是应用列表的精简视图
type ApplicationSummary struct {
	Name              string
	Health            string
	Sync              string
	DestinationServer string
}

// ListApplications 返回 ArgoCD 实例中的应用列表（仪表盘健康统计用）
func (c *Client) ListApplications(ctx context.Context) ([]ApplicationSummary, error) {
	var payload struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Health struct {
					Status string `json:"status"`
				} `json:"health"`
				Sync struct {
					Status string `json:"status"`
				} `json:"sync"`
			} `json:"status"`
			Spec struct {
				Destination struct {
					Server string `json:"server"`
				} `json:"destination"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/applications", nil, &payload); err != nil {
		return nil, err
	}
	apps := make([]ApplicationSummary, 0, len(payload.Items))
	for _, item := range payload.Items {
		apps = append(apps, ApplicationSummary{
			Name:              item.Metadata.Name,
			Health:            orUnknown(item.Status.Health.Status),
			Sync:              orUnknown(item.Status.Sync.Status),
			DestinationServer: item.Spec.Destination.Server,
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
	var tree resourceTreeResponse
	if err := c.do(ctx, http.MethodGet, appPath(name)+"/resource-tree", nil, &tree); err != nil {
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

// RefreshApplication resolves the committed branch before requesting synchronization.
func (c *Client) RefreshApplication(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodGet, "/api/v1/applications/"+name+"?refresh=hard", nil, nil)
}

// DeleteApplicationPreservingResources removes management without deleting cluster workloads.
func (c *Client) DeleteApplicationPreservingResources(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, appPath(name)+"?cascade=false", nil, nil)
}
