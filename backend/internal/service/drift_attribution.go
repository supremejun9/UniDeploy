package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/dashboard"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 漂移归因（治理层 1）：live Deployment 的 managedFields（服务端字段所有权，
// API Server 为每次写入记录 manager/operation/时间/字段集）回答「谁改的这个工作负载」。
// 全程只读：对集群与 ArgoCD 均只做 GET；旁路写入命中时经 outbox 通知应用负责人。

// 归因结论状态
const (
	// DriftAttributionBypass 存在非 ArgoCD/系统控制器的写入者：旁路写入嫌疑成立
	DriftAttributionBypass = "bypass_suspected"
	// DriftAttributionArgoCD 全部写入者均为 ArgoCD 调谐器（或仅系统控制器）
	DriftAttributionArgoCD = "argocd_only"
	// DriftAttributionUnknown 集群未返回 managedFields（旧版本/被策略剥离），无法归因
	DriftAttributionUnknown = "unknown"
)

// manager 写入者分类
const (
	DriftManagerArgoCD  = "argocd"
	DriftManagerKubectl = "kubectl"
	DriftManagerRancher = "rancher"
	DriftManagerSystem  = "system"
	DriftManagerOther   = "other"
)

// DriftAttributionEntry 单条写入记录（已按时间倒序输出）
type DriftAttributionEntry struct {
	Manager        string   `json:"manager"`
	Operation      string   `json:"operation"`
	Time           string   `json:"time,omitempty"`
	Classification string   `json:"classification"`
	Fields         []string `json:"fields,omitempty"`
	// Stale 为 true 表示该写入早于最近一次 ArgoCD 同步（可能是接管前遗留或历史非冲突元数据写入）
	Stale bool `json:"stale,omitempty"`
}

// DriftAttributionResult 归因结果：Suspect 为最近一次非 ArgoCD 写入（旁路嫌疑）
type DriftAttributionResult struct {
	Status      string                  `json:"status"`
	Message     string                  `json:"message,omitempty"`
	Application string                  `json:"application"`
	Environment string                  `json:"environment"`
	Namespace   string                  `json:"namespace,omitempty"`
	PlatformApp string                  `json:"platform_app,omitempty"`
	Suspect     *DriftAttributionEntry  `json:"suspect,omitempty"`
	Entries     []DriftAttributionEntry `json:"entries"`
	// Owners 平台应用负责人用户名（企微 userid 对齐时 @ 生效）；未登记应用为空
	Owners    []string `json:"owners,omitempty"`
	Signature string   `json:"-"`
}

// classifyDriftManager 按 manager 名分类写入来源；判定顺序即优先级
// （argocd-controller 同样以 -controller 结尾，须先于系统控制器判定）
func classifyDriftManager(manager string) string {
	switch {
	case manager == "argocd-controller" || strings.HasPrefix(manager, "argocd"):
		return DriftManagerArgoCD
	case manager == "kubectl" || strings.HasPrefix(manager, "kubectl-"):
		return DriftManagerKubectl
	case strings.Contains(manager, "rancher"):
		return DriftManagerRancher
	case strings.HasSuffix(manager, "-controller") || strings.HasPrefix(manager, "kube-") || manager == "kube-apiserver":
		return DriftManagerSystem
	default:
		return DriftManagerOther
	}
}

// extractFieldPaths 从 fieldsV1 提取改动字段路径（f: → 路径段；k: → [键] 段；
// v: 为具体取值叶点，路径已含语义故不展开），深度与条数双上限防长路径刷屏
func extractFieldPaths(fieldsV1 *metav1.FieldsV1, maxPaths int) []string {
	if fieldsV1 == nil || len(fieldsV1.Raw) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(fieldsV1.Raw, &root); err != nil {
		return nil
	}
	const maxDepth = 6
	var out []string
	var walk func(m map[string]any, prefix string, depth int)
	walk = func(m map[string]any, prefix string, depth int) {
		if len(out) >= maxPaths {
			return
		}
		if depth > maxDepth {
			// 超深路径整体记录为一条叶点，不再展开
			out = append(out, strings.TrimSuffix(prefix, "."))
			return
		}
		for k, v := range m {
			if len(out) >= maxPaths {
				return
			}
			var seg string
			switch {
			case strings.HasPrefix(k, "f:"):
				seg = k[2:]
			case strings.HasPrefix(k, "k:"):
				seg = mapKeySegment(k[2:])
			case strings.HasPrefix(k, "v:"):
				out = append(out, prefix+k[2:])
				continue
			default:
				continue
			}
			path := prefix + seg
			if child, ok := v.(map[string]any); ok && len(child) > 0 {
				walk(child, path+".", depth+1)
				continue
			}
			out = append(out, strings.TrimSuffix(path, "."))
		}
	}
	walk(root, "", 1)
	return out
}

// mapKeySegment k:{"name":"main"} → "[main]"（取第一个值；解析失败退化为 "[...]"）
func mapKeySegment(raw string) string {
	var kv map[string]any
	if err := json.Unmarshal([]byte(raw), &kv); err != nil || len(kv) == 0 {
		return "[...]"
	}
	for _, val := range kv {
		return fmt.Sprintf("[%v]", val)
	}
	return "[...]"
}

// analyzeManagedFields 汇总写入者时间线并选出旁路嫌疑：
// argocd/系统控制器的记录只进时间线；kubectl/rancher/其他中取时间最近者。
func analyzeManagedFields(d *appsv1.Deployment) []DriftAttributionEntry {
	return analyzeManagedFieldsWithBaseline(d, time.Time{})
}

// analyzeManagedFieldsWithBaseline 支持传入平台纳管/绑定创建时间作为额外基准：
// 任何早于 max(最近一次 ArgoCD 调谐时间, 平台纳管时间) 的非系统写入均标记为 Stale=true，
// 避免从未执行过首次 Sync 的接管应用把半年前的陈年 kubectl 记录误报为活跃旁路告警。
func analyzeManagedFieldsWithBaseline(d *appsv1.Deployment, baseline time.Time) []DriftAttributionEntry {
	entries := make([]DriftAttributionEntry, 0, len(d.ManagedFields))
	for _, mf := range d.ManagedFields {
		entry := DriftAttributionEntry{
			Manager:        mf.Manager,
			Operation:      string(mf.Operation),
			Classification: classifyDriftManager(mf.Manager),
		}
		if mf.Time != nil {
			entry.Time = mf.Time.UTC().Format(time.RFC3339)
		}
		entry.Fields = extractFieldPaths(mf.FieldsV1, 20)
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		ti, _ := time.Parse(time.RFC3339, entries[i].Time)
		tj, _ := time.Parse(time.RFC3339, entries[j].Time)
		return ti.After(tj)
	})
	cutoff := baseline.UTC()
	for i := range entries {
		if entries[i].Classification == DriftManagerArgoCD && entries[i].Time != "" {
			if t, err := time.Parse(time.RFC3339, entries[i].Time); err == nil && t.After(cutoff) {
				cutoff = t
			}
		}
	}
	if !cutoff.IsZero() {
		for i := range entries {
			if entries[i].Classification == DriftManagerArgoCD || entries[i].Classification == DriftManagerSystem || entries[i].Time == "" {
				continue
			}
			if t, err := time.Parse(time.RFC3339, entries[i].Time); err == nil && t.Before(cutoff) {
				entries[i].Stale = true
			}
		}
	}
	return entries
}

// suspectOf 时间线上最近一次非 ArgoCD/系统写入
func suspectOf(entries []DriftAttributionEntry) *DriftAttributionEntry {
	for i := range entries {
		switch entries[i].Classification {
		case DriftManagerKubectl, DriftManagerRancher, DriftManagerOther:
			e := entries[i]
			return &e
		}
	}
	return nil
}

// buildDriftSignature 通知去重签名：同一 (写入者, 操作, 写入时间) 只通知一次，
// 写入者再次直发（managedFields 时间推进）自然产生新签名
func buildDriftSignature(env, app string, e *DriftAttributionEntry) string {
	return env + "|" + app + "|" + e.Manager + "|" + e.Operation + "|" + e.Time
}

// DriftAttribution 对单个漂移应用归因：ArgoCD 应用清单解析命名空间 →
// 定位 live Deployment → managedFields 分析 → 平台应用负责人解析（只读）。
// 请求路径入口：先做应用成员归属校验再执行归因
func (s *ApplicationService) DriftAttribution(ctx context.Context, environment, application string, userID string, isAdmin bool) (*DriftAttributionResult, error) {
	app, env, err := s.resolveDriftAttributionTarget(ctx, environment, application)
	if err != nil {
		return nil, err
	}
	// 归属校验（P0 越权封堵）：归因结果含工作负载 managedFields 信息，
	// 非应用成员不得探测他人应用的漂移来源；未登记在平台的集群工作负载（app == nil）仅允许 admin 查看
	if app == nil {
		if !isAdmin {
			return nil, errx.Forbidden("非平台登记应用的漂移归因仅管理员可查看")
		}
	} else if s.memberGate != nil {
		if err := s.memberGate.RequireVisible(ctx, app.ID, userID, isAdmin); err != nil {
			return nil, err
		}
	}
	return s.driftAttribution(ctx, env, application, app)
}

// driftAttributionSystem 后台归因 Watcher（系统任务）专用：不做成员归属校验
func (s *ApplicationService) driftAttributionSystem(ctx context.Context, environment, application string) (*DriftAttributionResult, error) {
	app, env, err := s.resolveDriftAttributionTarget(ctx, environment, application)
	if err != nil {
		return nil, err
	}
	return s.driftAttribution(ctx, env, application, app)
}

func (s *ApplicationService) resolveDriftAttributionTarget(ctx context.Context, environment, application string) (*model.Application, *model.Environment, error) {
	environment = strings.TrimSpace(environment)
	application = strings.TrimSpace(application)
	if environment == "" || application == "" {
		return nil, nil, errx.Validation("environment 与 application 必填")
	}
	env, err := s.envs.FindByName(ctx, environment)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, nil, errx.NotFound("目标环境不存在")
		}
		return nil, nil, err
	}
	if env == nil {
		return nil, nil, errx.NotFound("目标环境不存在")
	}
	app, err := s.resolveDriftBackfillApp(ctx, env, application)
	if err != nil {
		return nil, nil, err
	}
	return app, env, nil
}

func (s *ApplicationService) driftAttribution(ctx context.Context, env *model.Environment, application string, app *model.Application) (*DriftAttributionResult, error) {
	environment := env.Name
	out := &DriftAttributionResult{
		Status:      DriftAttributionUnknown,
		Application: application,
		Environment: environment,
		Entries:     []DriftAttributionEntry{},
	}
	if app != nil {
		out.PlatformApp = app.Name
		owners, err := s.driftAppOwners(ctx, app.ID)
		if err != nil {
			return nil, err
		}
		out.Owners = owners
	}
	namespace, err := s.driftAppNamespace(ctx, env, application)
	if err != nil {
		return nil, err
	}
	out.Namespace = namespace
	workloadName := ""
	if app != nil {
		binding, _ := s.GitOpsBindingForEnv(ctx, app, env.ID)
		workloadName = effectiveWorkloadName(binding, app.Name)
	}
	live, err := k8s.FindDeploymentByInstance(ctx, []byte(env.K8sKubeconfig), namespace, application)
	if err != nil && apierrors.IsNotFound(err) && workloadName != "" && workloadName != application {
		// 待首同步阶段工作负载尚未打上 app.kubernetes.io/instance 标签，按绑定 EffectiveWorkloadName 定位
		live, err = k8s.GetDeployment(ctx, []byte(env.K8sKubeconfig), namespace, workloadName)
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			// 工作负载不在/已删除：漂移形态超出归因语义，优雅降级而非报错
			out.Status = DriftAttributionUnknown
			out.Message = fmt.Sprintf("在命名空间 %s 未找到该 ArgoCD 应用对应的 Deployment，无法归因（工作负载可能已删除或命名空间归属特殊）", namespace)
			return out, nil
		}
		return nil, errx.ServiceUnavailableDetail("无法读取集群工作负载: ", err)
	}
	var baseline time.Time
	if app != nil && !app.CreatedAt.IsZero() {
		baseline = app.CreatedAt
	}
	out.Entries = analyzeManagedFieldsWithBaseline(live, baseline)
	if len(out.Entries) == 0 {
		out.Status = DriftAttributionUnknown
		out.Message = "集群未返回 managedFields 字段所有权信息，无法归因写入来源"
		return out, nil
	}
	if suspect := suspectOf(out.Entries); suspect != nil {
		out.Status = DriftAttributionBypass
		out.Suspect = suspect
		if suspect.Stale {
			out.Message = fmt.Sprintf("发现历史遗留写入来自 %s（%s），该写入早于平台纳管或 ArgoCD 最近一次同步（不会触发旁路告警；若属 live-only 元数据可配置免管）",
				suspect.Manager, driftOperationLabel(suspect.Operation))
		} else {
			out.Message = fmt.Sprintf("检测到旁路写入：最近一次非平台写入来自 %s（%s），平台期望配置被绕过",
				suspect.Manager, driftOperationLabel(suspect.Operation))
		}
		out.Signature = buildDriftSignature(environment, application, suspect)
		return out, nil
	}
	out.Status = DriftAttributionArgoCD
	out.Message = "全部写入均来自 ArgoCD 调谐器（或仅系统控制器），未发现旁路写入"
	return out, nil
}

// driftAppNamespace 漂移应用的工作负载命名空间：ArgoCD 应用清单的 destination.namespace
// （漂移列表本就来自该 ArgoCD 实例，与其口径一致，接管与否无关）
func (s *ApplicationService) driftAppNamespace(ctx context.Context, env *model.Environment, argoAppName string) (string, error) {
	client, err := s.driftArgoClient(env)
	if err != nil {
		return "", err
	}
	manifest, err := client.GetApplication(ctx, argoAppName)
	if err != nil {
		return "", errx.ServiceUnavailableDetail("无法读取 ArgoCD 应用清单: ", err)
	}
	if spec, ok := manifest["spec"].(map[string]any); ok {
		if dest, ok := spec["destination"].(map[string]any); ok {
			if ns, _ := dest["namespace"].(string); ns != "" {
				return ns, nil
			}
		}
	}
	return "default", nil
}

func (s *ApplicationService) driftArgoClient(env *model.Environment) (*argocd.Client, error) {
	if s.argo != nil {
		return s.argo(env), nil
	}
	return argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken), nil
}

// driftAppOwners 平台应用负责人（owner 角色）用户名列表
func (s *ApplicationService) driftAppOwners(ctx context.Context, appID string) ([]string, error) {
	if s.members == nil {
		return nil, nil
	}
	members, err := s.members.ListByApplication(ctx, appID)
	if err != nil {
		return nil, err
	}
	owners := make([]string, 0, len(members))
	for _, m := range members {
		if m.Role == model.AppMemberRoleOwner && m.Username != "" {
			owners = append(owners, m.Username)
		}
	}
	return owners, nil
}

func driftOperationLabel(op string) string {
	if op == "Apply" {
		return "服务端 Apply"
	}
	return "更新"
}

// DriftAttributionWatcher 漂移归因周期任务：取漂移列表（复用 dashboard 60s 缓存）
// → 逐应用归因 → 旁路写入按签名去重后入通知发件箱（由 OutboxDispatcher 投递 @负责人）
type DriftAttributionWatcher struct {
	driftList func(ctx context.Context) (*dashboard.DriftSummary, error)
	apps      *ApplicationService
	outbox    *repository.OutboxRepository
}

func NewDriftAttributionWatcher(driftList func(ctx context.Context) (*dashboard.DriftSummary, error), apps *ApplicationService, outbox *repository.OutboxRepository) *DriftAttributionWatcher {
	return &DriftAttributionWatcher{driftList: driftList, apps: apps, outbox: outbox}
}

// ScanOnce 执行一轮归因扫描：单应用失败跳过不阻塞其余；返回本轮新入箱通知数
func (w *DriftAttributionWatcher) ScanOnce(ctx context.Context) (int, error) {
	if w.driftList == nil || w.apps == nil || w.outbox == nil {
		return 0, nil
	}
	summary, err := w.driftList(ctx)
	if err != nil {
		return 0, err
	}
	enqueued := 0
	// 旁路写入签名清单每轮只查一次：循环内逐应用查询构成 N+1 全表扫描
	seen, err := w.outbox.ListDriftBypassSignatures(ctx)
	if err != nil {
		return 0, err
	}
	for _, item := range summary.Items {
		if ctx.Err() != nil {
			return enqueued, ctx.Err()
		}
		result, err := w.apps.driftAttributionSystem(ctx, item.Environment, item.Application)
		if err != nil {
			logger.L.Warn("漂移归因失败，跳过该应用",
				zap.String("application", item.Application),
				zap.String("environment", item.Environment), zap.Error(err))
			continue
		}
		if result.Status != DriftAttributionBypass || result.Suspect == nil || result.Suspect.Stale || result.Signature == "" {
			continue
		}
		aggregate := "drift:" + item.Environment + ":" + item.Application
		if seen[result.Signature] {
			continue
		}
		payload := model.JSONValue{
			"application":  result.Application,
			"environment":  result.Environment,
			"namespace":    result.Namespace,
			"platform_app": result.PlatformApp,
			"manager":      result.Suspect.Manager,
			"operation":    result.Suspect.Operation,
			"write_time":   result.Suspect.Time,
			"fields":       anySlice(result.Suspect.Fields),
			"owners":       anySlice(result.Owners),
			"signature":    result.Signature,
		}
		if err := w.outbox.EnqueueDriftBypass(ctx, aggregate, payload); err != nil {
			return enqueued, err
		}
		enqueued++
		logger.L.Warn("检测到旁路写入，已入通知发件箱",
			zap.String("application", result.Application),
			zap.String("environment", result.Environment),
			zap.String("manager", result.Suspect.Manager),
			zap.String("signature", result.Signature))
	}
	return enqueued, nil
}

func anySlice(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}
