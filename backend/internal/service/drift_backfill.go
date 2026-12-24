package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	yamlv3 "gopkg.in/yaml.v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/yaml"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 漂移回填状态
const (
	// DriftBackfillReady 可回填：反推 values 与仓库当前内容有差异，且渲染校验通过
	DriftBackfillReady = "ready"
	// DriftBackfillUnmanaged 非管辖：漂移应用不是本环境已登记接管的平台应用，平台无回填通道
	DriftBackfillUnmanaged = "unmanaged"
	// DriftBackfillNoChange 反推 values 与仓库一致：漂移来自 live-only 元数据（Rancher 注入等），
	// values 回填无效，应改用接管设置的 ignoreDifferences 免管
	DriftBackfillNoChange = "no_change"
	// DriftBackfillBlocked 反推 values 渲染结果与 live 存在 major 差异：
	// 回填后 ArgoCD 仍无法收敛（模板未覆盖的字段），提交只会制造新的持续漂移
	DriftBackfillBlocked = "blocked"
	// DriftBackfillMissingLive 集群中已不存在该工作负载：漂移形态超出回填语义
	DriftBackfillMissingLive = "missing_live"
)

// DriftBackfillRequest 漂移回填预览/提交请求：
// environment 为环境名（漂移列表口径），application 为 ArgoCD 应用名；
// TargetContent 仅提交时使用——预览返回的目标 values 原文，提交时重算比对，
// 不一致即拒绝（集群在预览后再次被直发的护栏）
type DriftBackfillRequest struct {
	Environment   string   `json:"environment" binding:"required"`
	Application   string   `json:"application" binding:"required"`
	TargetContent string   `json:"target_content,omitempty"`
	IgnoreFields  []string `json:"ignore_fields,omitempty"`
}

// DriftFieldDiff ArgoCD managed-resources 返回的 Deployment 字段级实时差异（含可直接写入 ignoreDifferences 的 RFC 6901 JSON Pointer）
type DriftFieldDiff struct {
	Path        string `json:"path"`
	JSONPointer string `json:"json_pointer"`
	Live        any    `json:"live"`
	Target      any    `json:"target"`
	Ignorable   bool   `json:"ignorable"`
}

// DriftIgnoreFieldsRequest 漂移抽屉一键将指定 JSON Pointer 字段加入 ArgoCD ignoreDifferences 的请求
type DriftIgnoreFieldsRequest struct {
	Environment string   `json:"environment" binding:"required"`
	Application string   `json:"application" binding:"required"`
	Fields      []string `json:"fields" binding:"required,min=1"`
}

// DriftBackfillPreview 回填预览结果
type DriftBackfillPreview struct {
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Application string `json:"application"`
	PlatformApp string `json:"platform_app,omitempty"`
	// PlatformAppID 平台应用 ID：前端据此跳转应用详情或一键配置免管字段
	PlatformAppID string `json:"platform_app_id,omitempty"`
	Environment   string `json:"environment"`
	EnvironmentID string `json:"environment_id,omitempty"`
	Namespace     string `json:"namespace,omitempty"`
	RepoURL       string `json:"repo_url,omitempty"`
	Branch        string `json:"branch,omitempty"`
	ValuesPath    string `json:"values_path,omitempty"`
	// CurrentContent 仓库当前 values；TargetContent 以集群 live 反推的目标 values
	CurrentContent string `json:"current_content,omitempty"`
	TargetContent  string `json:"target_content,omitempty"`
	Diff           string `json:"diff,omitempty"`
	// RenderSeverity none/minor/major；minor 仍可提交（需确认），major 已阻断
	RenderSeverity string                `json:"render_severity,omitempty"`
	RenderDetails  []takeover.DiffDetail `json:"render_details,omitempty"`
	// ArgoDiffDetails ArgoCD managed-resources 实时对比出的 Deployment 漂移字段（含 JSON Pointer，支持一键加免管）
	ArgoDiffDetails []DriftFieldDiff `json:"argo_diff_details,omitempty"`
	// CanIgnoreFields 是否支持对当前平台应用（接管或已毕业 GitOps）一键写入免管字段
	CanIgnoreFields bool `json:"can_ignore_fields,omitempty"`
	// PendingInitialSync 为 true 表示应用处于「接管待首同步」观察态（尚未开启自动同步或完成首次 ArgoCD 同步打标）
	PendingInitialSync bool `json:"pending_initial_sync,omitempty"`
}

// driftBackfillPlan 预览/提交共用的完整推导产物
type driftBackfillPlan struct {
	status       string
	message      string
	env          *model.Environment
	app          *model.Application
	t            *envValuesTarget
	target       string
	current      string
	lastCommitID string
	render       *takeover.ValidationResult
}

// resolveDriftBackfillApp 按 ArgoCD 应用名解析本环境已登记接管的平台应用；
// 找不到返回 nil（非管辖漂移，不报错——这是合法状态不是异常）
func (s *ApplicationService) resolveDriftBackfillApp(ctx context.Context, env *model.Environment, argoAppName string) (*model.Application, error) {
	apps, err := s.apps.FindRegisteredTakeoverByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	for i := range apps {
		b := apps[i].Takeover
		if b == nil {
			continue
		}
		if b.ArgoCDApplication == argoAppName || ArgoCDApplicationName(apps[i].Name, env.Name) == argoAppName {
			return &apps[i], nil
		}
	}
	// 毕业应用：takeover 已清空，部署源迁到 (应用×环境) 绑定表或主绑定 gitops——
	// 同样是平台管辖的 values 通道，漂移归因/回填按同一 ArgoCD 应用名寻址
	if s.gitopsBindings != nil {
		rows, err := s.gitopsBindings.FindByEnvironment(ctx, env.ID)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			app, err := s.apps.FindByID(ctx, row.ApplicationID)
			if err != nil {
				if errors.Is(err, model.ErrApplicationNotFound) {
					continue
				}
				return nil, err
			}
			if row.ArgoCDApplication == argoAppName || ArgoCDApplicationName(app.Name, env.Name) == argoAppName {
				return app, nil
			}
		}
	}
	mains, err := s.apps.FindGitOpsByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	for i := range mains {
		g := mains[i].GitOps
		if g == nil {
			continue
		}
		if g.ArgoCDApplication == argoAppName || ArgoCDApplicationName(mains[i].Name, env.Name) == argoAppName {
			return &mains[i], nil
		}
	}
	return nil, nil
}

// computeDriftBackfillPlan 解析目标 → 读 live → 反推 values → 读仓库 → 渲染校验。
// 管辖/无变化/阻断/缺 live 都以 plan.status 表达，不作为错误上抛（前端按状态渲染）
// requireManage=true 时要求应用管理权（owner/admin，用于 Commit 写路径）；false 要求可见权（Preview 只读）
func (s *ApplicationService) computeDriftBackfillPlan(ctx context.Context, in DriftBackfillRequest, userID string, isAdmin bool, requireManage bool) (*driftBackfillPlan, error) {
	plan := &driftBackfillPlan{}
	env, err := s.envs.FindByName(ctx, in.Environment)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	plan.env = env
	app, err := s.resolveDriftBackfillApp(ctx, env, in.Application)
	if err != nil {
		return nil, err
	}
	if app == nil {
		plan.status = DriftBackfillUnmanaged
		plan.message = "该漂移应用不是本环境已登记接管的平台应用，平台没有它的 values 通道，无法回填；请确认归属或先完成接管登记"
		return plan, nil
	}
	plan.app = app
	// 归属校验（P0 越权封堵）：漂移接口按 环境名+ArgoCD 应用名 寻址，
	// 预览要求应用可见（RequireVisible），提交回填要求应用管理权（RequireManageable：owner/admin）
	if s.memberGate != nil {
		if requireManage {
			if err := s.memberGate.RequireManageable(ctx, app.ID, userID, isAdmin); err != nil {
				return nil, err
			}
		} else {
			if err := s.memberGate.RequireVisible(ctx, app.ID, userID, isAdmin); err != nil {
				return nil, err
			}
		}
	}
	t, err := s.valuesTargetForEnv(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	plan.t = t
	live, err := k8s.GetDeployment(ctx, []byte(env.K8sKubeconfig), t.binding.Namespace, app.Name)
	if err != nil && apierrors.IsNotFound(err) && in.Application != "" && in.Application != app.Name {
		// 兼容工作负载名与应用名不一致的接管形态（与漂移归因同口径）
		live, err = k8s.FindDeploymentByInstance(ctx, []byte(env.K8sKubeconfig), t.binding.Namespace, in.Application)
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			plan.status = DriftBackfillMissingLive
			plan.message = fmt.Sprintf("集群中已不存在工作负载 %s/%s，漂移形态超出回填语义（回填只会写入不存在的期望），请先核实工作负载去向", t.binding.Namespace, app.Name)
			return plan, nil
		}
		return nil, errx.ServiceUnavailableDetail("无法读取集群工作负载: ", err)
	}
	reversed, err := takeover.ReverseDeployment(live)
	if err != nil {
		return nil, err
	}

	f, err := t.client.GetFile(ctx, t.project, t.binding.ValuesPath, t.binding.Revision)
	if err != nil {
		return nil, valuesGitError(err)
	}
	current, err := f.DecodedContent()
	if err != nil {
		return nil, errx.Validation("values 文件无法解码")
	}
	plan.current = current
	plan.lastCommitID = f.LastCommitID

	// 结构化增量合并（Merge-back）：保留仓库现有 values.yaml 中的 service、ingress、
	// app.business/team、注释与自定义扩展字段，只将集群 Deployment 反推字段写回对应键，
	// 彻底避免整文件覆盖误删 Service/Ingress 或产生大量字段重排假差异。
	mergedYAML, changed, mergedMap, err := mergeBackfillValues(current, reversed)
	if err != nil {
		return nil, fmt.Errorf("合并目标 values 失败: %w", err)
	}
	plan.target = ensureYAMLTrailingNewline(mergedYAML)

	if !changed {
		plan.status = DriftBackfillNoChange
		plan.message = "以集群反推的 Deployment 配置与仓库 values 语义一致：漂移来自 live-only 元数据（如 Rancher 注入的 cattle.io 注解或 Webhook 字段），values 回填无法消除。请在下方或应用详情「GitOps 配置」中将这些字段加入免管（ignoreDifferences）"
		return plan, nil
	}

	// 渲染校验：合并后的目标 values + 模板仓 chart 渲染出的 Deployment 必须能对齐 live，
	// 否则回填后 ArgoCD 依旧 OutOfSync（提交无意义且制造假收敛）
	source, err := takeover.NewRemoteChartSource(&gitlabChartFetcher{client: t.client, projectID: t.project, branch: t.binding.Revision})
	if err != nil {
		return nil, err
	}
	defer source.Close()
	dir, err := source.ChartDir(ctx, strings.TrimPrefix(t.binding.ChartPath, "templates/"))
	if err != nil {
		return nil, errx.ServiceUnavailable("无法读取部署模板 Chart，请稍后重试")
	}
	result, err := takeover.ValidateFromFiles(dir, mergedMap, live)
	if err != nil {
		return nil, errx.Validation("目标形态渲染失败，无法回填：请检查部署模板与 live 工作负载的兼容性")
	}
	plan.render = result
	if !result.Consistent && result.Severity == takeover.SeverityMajor {
		plan.status = DriftBackfillBlocked
		plan.message = "反推 values 的渲染结果与集群 live 存在结构性差异（模板未覆盖的字段）：回填后 ArgoCD 仍无法收敛，已阻断提交。差异明细见下方"
		return plan, nil
	}
	plan.status = DriftBackfillReady
	return plan, nil
}

// DriftBackfillPreview 漂移回填预览：以集群 live 反推目标 values 并与仓库 diff，
// 附管辖/渲染护栏结论，不写入任何目标（Git/ArgoCD/K8s 均只读）
func (s *ApplicationService) DriftBackfillPreview(ctx context.Context, in DriftBackfillRequest, userID string, isAdmin bool) (*DriftBackfillPreview, error) {
	plan, err := s.computeDriftBackfillPlan(ctx, in, userID, isAdmin, false)
	if err != nil {
		return nil, err
	}
	out := &DriftBackfillPreview{
		Status:      plan.status,
		Message:     plan.message,
		Application: in.Application,
		Environment: in.Environment,
	}
	if plan.app != nil {
		out.PlatformApp = plan.app.Name
		out.PlatformAppID = plan.app.ID
		out.CanIgnoreFields = plan.t != nil
	}
	if plan.env != nil {
		out.EnvironmentID = plan.env.ID
	}
	if plan.t != nil {
		out.Namespace = plan.t.binding.Namespace
		out.RepoURL = plan.t.binding.RepoURL
		out.Branch = plan.t.binding.Revision
		out.ValuesPath = plan.t.binding.ValuesPath
		out.CurrentContent = plan.current
	}
	if plan.target != "" {
		out.TargetContent = plan.target
	}
	if plan.status == DriftBackfillReady {
		out.Diff = unifiedLineDiff(plan.current, plan.target)
	}
	if plan.render != nil {
		out.RenderSeverity = plan.render.Severity
		out.RenderDetails = plan.render.Details
	}
	// 尽力拉取 ArgoCD managed-resources 与 status.resources 的精确字段/资源级差异（失败静默降级，不阻断回填预览）
	if plan.env != nil {
		project := plan.env.Name
		if plan.t != nil && plan.t.binding != nil && strings.TrimSpace(plan.t.binding.Project) != "" {
			project = strings.TrimSpace(plan.t.binding.Project)
		}
		diffs, pendingSync := s.fetchArgoDriftInspect(ctx, plan.env, in.Application, project)
		if len(diffs) > 0 {
			out.ArgoDiffDetails = diffs
		}
		out.PendingInitialSync = pendingSync
		if out.Status == DriftBackfillNoChange && len(diffs) == 0 {
			if pendingSync {
				out.Message = "Git 配置与集群现值已 100% 对齐（0 业务差异、0 待免管元数据差异）。当前 OutOfSync 仅因应用处于「接管待首同步」观察态、尚未执行首次 ArgoCD 同步握手打标；前往应用详情执行一次同步即可收敛为 Synced（Pod 模板一致，不会重启 Pod）"
			} else {
				out.Message = "以集群反推的 Deployment 配置与仓库 values 语义一致，且当前未检出待免管的 Deployment 字段差异；请前往应用详情核对 ArgoCD 同步状态或触发刷新"
			}
		}
	}
	return out, nil
}

// AppendDriftIgnoreFields 漂移抽屉一键将指定字段追加到 ArgoCD ignoreDifferences（支持接管与已毕业 GitOps 应用）。
func (s *ApplicationService) AppendDriftIgnoreFields(ctx context.Context, in DriftIgnoreFieldsRequest, userID string, isAdmin bool) (*GitOpsIgnoreFieldsResult, error) {
	envName := strings.TrimSpace(in.Environment)
	argoApp := strings.TrimSpace(in.Application)
	if envName == "" || argoApp == "" || len(in.Fields) == 0 {
		return nil, errx.Validation("environment、application 与 fields 必填")
	}
	env, err := s.envs.FindByName(ctx, envName)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	app, err := s.resolveDriftBackfillApp(ctx, env, argoApp)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, errx.Conflict("该漂移应用不是平台纳管或已毕业的 GitOps 应用，无法通过平台配置免管字段")
	}
	if s.memberGate != nil {
		if err := s.memberGate.RequireManageable(ctx, app.ID, userID, isAdmin); err != nil {
			return nil, err
		}
	}
	return s.UpdateGitOpsIgnoreFields(ctx, app.ID, env.ID, in.Fields, true)
}

// fetchArgoDriftInspect 从 ArgoCD managed-resources 与 Application.status.resources 读取实时差异明细，
// 并识别应用是否处于「接管待首同步」观察态。
func (s *ApplicationService) fetchArgoDriftInspect(ctx context.Context, env *model.Environment, argoAppName, project string) ([]DriftFieldDiff, bool) {
	if env == nil || strings.TrimSpace(env.ArgoCDURL) == "" || strings.TrimSpace(argoAppName) == "" {
		return nil, false
	}
	client, err := s.driftArgoClient(env)
	if err != nil || client == nil {
		return nil, false
	}
	qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var manifest map[string]any
	if project != "" {
		manifest, _ = client.GetApplicationInProject(qctx, argoAppName, project)
	} else {
		manifest, _ = client.GetApplication(qctx, argoAppName)
	}
	pendingInitialSync := isArgoPendingInitialSync(manifest)

	resources, err := client.GetManagedResources(qctx, argoAppName, project)
	if err != nil {
		resources = nil
	}
	var chosen *argocd.ManagedResource
	for i := range resources {
		r := &resources[i]
		if r.Kind == "Deployment" && (r.Group == "apps" || r.Group == "") {
			if r.Modified || chosen == nil {
				chosen = r
				if r.Modified {
					break
				}
			}
		}
	}
	out := make([]DriftFieldDiff, 0)
	if chosen != nil {
		liveRaw := strings.TrimSpace(chosen.NormalizedLiveState)
		if liveRaw == "" {
			liveRaw = strings.TrimSpace(chosen.LiveState)
		}
		// ArgoCD 实际按 NormalizedLiveState vs PredictedLiveState（3-way merge 结果）判定是否 Modified；
		// 仅当 PredictedLiveState 为空时回退到 TargetState。
		targetRaw := strings.TrimSpace(chosen.PredictedLiveState)
		if targetRaw == "" {
			targetRaw = strings.TrimSpace(chosen.TargetState)
		}
		if liveRaw != "" && targetRaw != "" {
			var liveObj, targetObj map[string]any
			if json.Unmarshal([]byte(liveRaw), &liveObj) == nil && json.Unmarshal([]byte(targetRaw), &targetObj) == nil {
				out = append(out, diffArgoManagedObjects(liveObj, targetObj, 30)...)
			}
		}
	}
	seenResources := map[string]bool{}
	// 若存在非 Deployment 受管资源（如 Service / Ingress / ConfigMap）本身处于 Modified/缺失态，
	// 补充展示资源级摘要，避免 Deployment 已 0 差异时用户困惑「为何 ArgoCD 仍 OutOfSync」。
	for i := range resources {
		r := &resources[i]
		if r.Kind == "Deployment" && (r.Group == "apps" || r.Group == "") {
			continue
		}
		liveEmpty := strings.TrimSpace(r.LiveState) == "" || strings.TrimSpace(r.LiveState) == "null"
		targetEmpty := strings.TrimSpace(r.TargetState) == "" || strings.TrimSpace(r.TargetState) == "null"
		if !r.Modified && !(liveEmpty != targetEmpty) {
			continue
		}
		if len(out) >= 30 {
			break
		}
		label := r.Kind + "/" + r.Name
		seenResources[label] = true
		liveDesc := "与 Git 期望不一致"
		targetDesc := "Git 模板已声明（非 Deployment 资源）"
		switch {
		case liveEmpty && !targetEmpty:
			liveDesc = "集群未创建（Missing）"
		case !liveEmpty && targetEmpty:
			liveDesc = "仅集群存在（待清理或未纳管）"
			targetDesc = "Git 模板未声明"
		}
		out = append(out, DriftFieldDiff{
			Path:        label,
			JSONPointer: "resource:" + label,
			Live:        liveDesc,
			Target:      targetDesc,
			Ignorable:   false,
		})
	}
	// 兜底检查 Application.status.resources 中仍标记 OutOfSync 的非 Deployment 资源
	if statusMap, ok := manifest["status"].(map[string]any); ok {
		if resList, ok := statusMap["resources"].([]any); ok {
			for _, raw := range resList {
				if len(out) >= 30 {
					break
				}
				rm, ok := raw.(map[string]any)
				if !ok || rm["status"] != "OutOfSync" {
					continue
				}
				kind, _ := rm["kind"].(string)
				group, _ := rm["group"].(string)
				name, _ := rm["name"].(string)
				if kind == "" || name == "" || (kind == "Deployment" && (group == "apps" || group == "")) {
					continue
				}
				label := kind + "/" + name
				if seenResources[label] {
					continue
				}
				seenResources[label] = true
				out = append(out, DriftFieldDiff{
					Path:        label,
					JSONPointer: "resource:" + label,
					Live:        "ArgoCD 标记为 OutOfSync",
					Target:      "非 Deployment 附属资源待同步",
					Ignorable:   false,
				})
			}
		}
	}
	return out, pendingInitialSync
}

func isArgoPendingInitialSync(manifest map[string]any) bool {
	if manifest == nil || liveHasAutomatedSync(manifest) {
		return false
	}
	if meta, ok := manifest["metadata"].(map[string]any); ok {
		if labels, ok := meta["labels"].(map[string]any); ok && labels["unideploy.io/takeover"] == "true" {
			return true
		}
	}
	if statusMap, ok := manifest["status"].(map[string]any); ok {
		if _, hasOp := statusMap["operationState"]; !hasOp {
			return true
		}
	}
	return false
}

var driftJSONPointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

// diffArgoManagedObjects 对比 ArgoCD 归一化后的 live 与 target 对象，产出带 JSON Pointer 的差异列表。
func diffArgoManagedObjects(live, target map[string]any, maxItems int) []DriftFieldDiff {
	out := make([]DriftFieldDiff, 0)
	var walk func(dotPath, ptrPath string, a, b any)
	walk = func(dotPath, ptrPath string, a, b any) {
		if len(out) >= maxItems {
			return
		}
		if reflect.DeepEqual(a, b) {
			return
		}
		aMap, aIsMap := a.(map[string]any)
		bMap, bIsMap := b.(map[string]any)
		if aIsMap && bIsMap {
			keys := unionSortedKeys(aMap, bMap)
			for _, k := range keys {
				if len(out) >= maxItems {
					return
				}
				av, aok := aMap[k]
				bv, bok := bMap[k]
				if isArgoSystemIgnoredField(dotPath, k, aok, bok) {
					continue
				}
				if aok && !bok && isK8sLiveDefaultField(dotPath, k, av, aMap) {
					continue
				}
				childDot := k
				if dotPath != "" {
					childDot = dotPath + "." + k
				}
				childPtr := ptrPath + "/" + driftJSONPointerEscape.Replace(k)
				// metadata / annotations / labels 任一侧缺省时展开到子键，既能过滤系统元数据/默认值，也能产出精确的单键 JSON Pointer
				if k == "metadata" || k == "annotations" || k == "labels" {
					am, aMapOK := av.(map[string]any)
					bm, bMapOK := bv.(map[string]any)
					if (!aok && bMapOK) || (!bok && aMapOK) {
						if !aok {
							am = map[string]any{}
						}
						if !bok {
							bm = map[string]any{}
						}
						walk(childDot, childPtr, am, bm)
						continue
					}
				}
				if !aok {
					out = append(out, DriftFieldDiff{Path: childDot, JSONPointer: childPtr, Live: nil, Target: bv, Ignorable: isIgnorableDeploymentPointer(childPtr)})
					continue
				}
				if !bok {
					out = append(out, DriftFieldDiff{Path: childDot, JSONPointer: childPtr, Live: av, Target: nil, Ignorable: isIgnorableDeploymentPointer(childPtr)})
					continue
				}
				walk(childDot, childPtr, av, bv)
			}
			return
		}
		aSlice, aIsSlice := a.([]any)
		bSlice, bIsSlice := b.([]any)
		if aIsSlice && bIsSlice {
			n := len(aSlice)
			if len(bSlice) > n {
				n = len(bSlice)
			}
			for i := 0; i < n && len(out) < maxItems; i++ {
				idxStr := strconv.Itoa(i)
				childDot := dotPath + "[" + idxStr + "]"
				childPtr := ptrPath + "/" + idxStr
				switch {
				case i >= len(aSlice):
					out = append(out, DriftFieldDiff{Path: childDot, JSONPointer: childPtr, Live: nil, Target: bSlice[i], Ignorable: isIgnorableDeploymentPointer(childPtr)})
				case i >= len(bSlice):
					out = append(out, DriftFieldDiff{Path: childDot, JSONPointer: childPtr, Live: aSlice[i], Target: nil, Ignorable: isIgnorableDeploymentPointer(childPtr)})
				default:
					walk(childDot, childPtr, aSlice[i], bSlice[i])
				}
			}
			return
		}
		out = append(out, DriftFieldDiff{
			Path:        dotPath,
			JSONPointer: ptrPath,
			Live:        a,
			Target:      b,
			Ignorable:   isIgnorableDeploymentPointer(ptrPath),
		})
	}
	walk("", "", live, target)
	return out
}

// isArgoSystemIgnoredField 过滤 K8s API Server 只读系统元数据与 ArgoCD 自身跟踪标记，
// 避免在「ArgoCD 实时漂移字段」中展示 managedFields/uid/last-applied-configuration 等噪音项。
func isArgoSystemIgnoredField(parentDot, key string, inLive, inTarget bool) bool {
	if parentDot == "" {
		return key == "status" || key == "apiVersion" || key == "kind"
	}
	if parentDot == "metadata" {
		switch key {
		case "managedFields", "uid", "resourceVersion", "generation",
			"creationTimestamp", "selfLink", "deletionTimestamp", "deletionGracePeriodSeconds":
			return true
		}
	}
	if parentDot == "metadata.annotations" {
		if key == "deployment.kubernetes.io/revision" ||
			key == "kubectl.kubernetes.io/last-applied-configuration" ||
			strings.HasPrefix(key, "argocd.argoproj.io/") {
			return true
		}
	}
	if parentDot == "metadata.labels" && key == "app.kubernetes.io/instance" && inLive && !inTarget {
		return true
	}
	return false
}

// isK8sLiveDefaultField 过滤仅存在于 live 且等于 K8s API Server Schema 默认填充值的字段；
// ArgoCD 3-way diff 本身就会忽略这些默认值，避免将其误展示给用户或误写入 ignoreDifferences。
// 若 target 显式声明了该字段或 live 为非默认值，绝不过滤。
func isK8sLiveDefaultField(parentDot, key string, liveVal any, parentLive map[string]any) bool {
	switch parentDot {
	case "spec":
		switch key {
		case "revisionHistoryLimit":
			return isJSONNumber(liveVal, 10)
		case "progressDeadlineSeconds":
			return isJSONNumber(liveVal, 600)
		case "paused":
			b, ok := liveVal.(bool)
			return ok && !b
		case "minReadySeconds":
			return isJSONNumber(liveVal, 0)
		case "strategy":
			return isDefaultRollingUpdateStrategy(liveVal)
		}
	case "spec.strategy":
		if key == "type" {
			return liveVal == "RollingUpdate"
		}
	case "spec.strategy.rollingUpdate":
		if key == "maxSurge" || key == "maxUnavailable" {
			return liveVal == "25%"
		}
	case "spec.template.metadata":
		if key == "creationTimestamp" {
			return liveVal == nil
		}
	case "spec.template.spec":
		switch key {
		case "restartPolicy":
			return liveVal == "Always"
		case "dnsPolicy":
			return liveVal == "ClusterFirst"
		case "schedulerName":
			return liveVal == "default-scheduler"
		case "terminationGracePeriodSeconds":
			return isJSONNumber(liveVal, 30)
		case "securityContext":
			return isEmptyJSONMap(liveVal)
		case "serviceAccount":
			sa, ok := liveVal.(string)
			saName, _ := parentLive["serviceAccountName"].(string)
			return ok && sa == saName
		}
	}
	if isContainerDotPath(parentDot) {
		switch key {
		case "terminationMessagePath":
			return liveVal == "/dev/termination-log"
		case "terminationMessagePolicy":
			return liveVal == "File"
		case "resources", "securityContext":
			return isEmptyJSONMap(liveVal)
		case "resizePolicy":
			return isDefaultContainerResizePolicy(liveVal)
		}
	}
	if strings.HasSuffix(parentDot, "]") && strings.Contains(parentDot, ".ports[") && key == "protocol" {
		return liveVal == "TCP"
	}
	if strings.HasPrefix(parentDot, "spec.template.spec.volumes[") {
		if key == "defaultMode" && isJSONNumber(liveVal, 420) {
			return true
		}
		if strings.HasSuffix(parentDot, ".hostPath") && key == "type" && liveVal == "" {
			return true
		}
	}
	if strings.HasSuffix(parentDot, ".fieldRef") && key == "apiVersion" && liveVal == "v1" {
		return true
	}
	if strings.HasSuffix(parentDot, "Probe") {
		switch key {
		case "timeoutSeconds":
			return isJSONNumber(liveVal, 1)
		case "periodSeconds":
			return isJSONNumber(liveVal, 10)
		case "successThreshold":
			return isJSONNumber(liveVal, 1)
		case "failureThreshold":
			return isJSONNumber(liveVal, 3)
		case "initialDelaySeconds":
			return isJSONNumber(liveVal, 0)
		}
	}
	if strings.HasSuffix(parentDot, "Probe.httpGet") && key == "scheme" && liveVal == "HTTP" {
		return true
	}
	return false
}

func isContainerDotPath(dot string) bool {
	if !strings.HasSuffix(dot, "]") {
		return false
	}
	for _, prefix := range []string{"spec.template.spec.containers[", "spec.template.spec.initContainers["} {
		if strings.HasPrefix(dot, prefix) && !strings.Contains(dot[len(prefix):], ".") {
			return true
		}
	}
	return false
}

func isEmptyJSONMap(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 0
}

func isDefaultContainerResizePolicy(v any) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if rp, _ := m["restartPolicy"].(string); rp != "" && rp != "NotRequired" {
			return false
		}
	}
	return true
}

func isJSONNumber(v any, want float64) bool {
	switch n := v.(type) {
	case float64:
		return n == want
	case int:
		return float64(n) == want
	case int64:
		return float64(n) == want
	default:
		return false
	}
}

func isDefaultRollingUpdateStrategy(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m["type"] != "RollingUpdate" {
		return false
	}
	ru, ok := m["rollingUpdate"].(map[string]any)
	if !ok {
		return len(m) == 1
	}
	return len(m) == 2 && len(ru) == 2 && ru["maxSurge"] == "25%" && ru["maxUnavailable"] == "25%"
}

func unionSortedKeys(a, b map[string]any) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := seen[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func isIgnorableDeploymentPointer(ptr string) bool {
	if !strings.HasPrefix(ptr, "/") || len(ptr) > 200 {
		return false
	}
	// 禁止免管名称/命名空间/不可变选择器，防止误把整个工作负载身份免管掉
	if ptr == "/metadata/name" || ptr == "/metadata/namespace" || strings.HasPrefix(ptr, "/spec/selector") {
		return false
	}
	return strings.HasPrefix(ptr, "/metadata/") || strings.HasPrefix(ptr, "/spec/")
}

// DriftBackfillCommit 漂移回填提交：重算目标 values（含集群再变化校验），
// 走与在线编辑同款的 审批门禁 → 应用写互斥 → 仓库锁 → 乐观锁 提交链
func (s *ApplicationService) DriftBackfillCommit(ctx context.Context, in DriftBackfillRequest, operator string, userID string, isAdmin bool) (string, error) {
	plan, err := s.computeDriftBackfillPlan(ctx, in, userID, isAdmin, true)
	if err != nil {
		return "", err
	}
	switch plan.status {
	case DriftBackfillUnmanaged:
		return "", errx.Conflict("该漂移应用不是平台接管应用，无法回填")
	case DriftBackfillMissingLive:
		return "", errx.Conflict("集群中已不存在该工作负载，无法回填")
	case DriftBackfillNoChange:
		return "", errx.Validation("values 与集群已一致，无需回填；漂移来自 live-only 元数据，请配置 ignoreDifferences 免管")
	case DriftBackfillBlocked:
		return "", errx.Conflict("反推 values 渲染结果与 live 存在结构性差异，回填无法收敛，已阻断提交")
	}
	// 预览后集群或仓库再次变化的护栏：提交内容必须与用户确认过的预览逐字一致。
	// TargetContent 为空的旧客户端直接拒绝（回填是敏感写，不允许跳过预览确认）
	if in.TargetContent == "" {
		return "", errx.Validation("缺少预览确认内容，请先回填预览后再提交")
	}
	if in.TargetContent != plan.target {
		return "", errx.Conflict("集群或仓库状态在预览后再次变化，本次预览内容已失效，请重新预览后提交")
	}
	// 门禁与在线编辑对齐：生产环境一律禁止直接提交漂移回填，非生产且要求审批的环境同样禁止直写；
	// 存量共享单文件绑定（binding.EnvironmentID == ""）一次提交影响所有环境，须经 valuesApprovalFlags 扫全量关联环境，
	// 防止借非生产环境回填绕过生产/审批保护
	if plan.t.binding != nil && plan.t.binding.EnvironmentID == "" {
		requireApproval, hasProd, ferr := s.valuesApprovalFlags(ctx, plan.app)
		if ferr != nil {
			return "", ferr
		}
		if hasProd {
			return "", errx.Forbidden("存量共享 values 文件涉及生产环境，禁止直接提交漂移回填，请通过标准部署或 Git MR 流程处理")
		}
		if requireApproval {
			return "", errx.Forbidden("存量共享 values 文件涉及要求审批的环境，漂移回填不能绕过审批；请通过部署流程变更，或联系管理员调整环境的审批设置")
		}
	}
	if plan.t.env != nil && plan.t.env.IsProduction {
		return "", errx.Forbidden("生产环境禁止直接提交漂移回填，请通过标准部署或 Git MR 流程处理")
	}
	if plan.t.env != nil && plan.t.env.RequireApproval {
		return "", errx.Forbidden("该环境要求部署审批，漂移回填不能绕过审批；请通过部署流程变更，或联系管理员调整环境的审批设置")
	}
	ignoreFields := normalizeIgnoreFields(in.IgnoreFields)
	if len(ignoreFields) > 0 {
		if err := takeover.ValidateIgnoreFields(ignoreFields); err != nil {
			return "", errx.Validation(err.Error())
		}
	}
	checkEnvID := ""
	if plan.env != nil {
		checkEnvID = plan.env.ID
	}
	if plan.t.binding != nil && plan.t.binding.EnvironmentID == "" {
		checkEnvID = ""
	}
	if err := s.ensureNoActiveDeployment(ctx, plan.app.ID, checkEnvID, "提交漂移回填"); err != nil {
		return "", err
	}

	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	deadline := time.Now().Add(60 * time.Second)
	_, release, err := claimApplicationWrite(ctx, s.apps, plan.app.ID, deadline, false)
	if err != nil {
		return "", err
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	lockCtx, releaseRepo, err := lockGitOpsRepo(ctx, s.gitOpsLocker, plan.t.binding.RepoURL)
	if err != nil {
		return "", err
	}
	repoReleased := false
	defer func() {
		if !repoReleased {
			releaseRepo()
		}
	}()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	if _, err := plan.t.client.GetBranch(opCtx, plan.t.project, plan.t.binding.Revision); err != nil {
		return "", valuesGitError(err)
	}
	// 锁内确认 values 文件自预览推导以来未被并发修改
	if _, err := confirmValuesRevision(opCtx, plan.t.client, plan.t.project, plan.t.binding.ValuesPath, plan.t.binding.Revision, plan.lastCommitID); err != nil {
		return "", err
	}
	msg := "drift backfill " + plan.app.Name + ": 以集群为准回填 values\n\nUpdated via UniDeploy drift backfill by " + operator
	commit, err := plan.t.client.CommitFiles(opCtx, plan.t.project, plan.t.binding.Revision, msg, []gitlab.CommitAction{{
		Action: "update", FilePath: plan.t.binding.ValuesPath, Content: plan.target, LastCommitID: plan.lastCommitID,
	}})
	if err != nil {
		return "", valuesGitError(err)
	}
	repoReleased = true
	releaseRepo()
	// 提交成功后即时刷新部署配置快照；若请求同时携带勾选的 live-only 免管字段，
	// 释放本次应用写租约后一并追加到 ArgoCD ignoreDifferences 并统一触发硬刷新，实现一步彻底清零。
	s.storeDeploymentConfigSnapshot(ctx, plan.app, plan.t.binding.Namespace, plan.target)
	released = true
	release()
	if len(ignoreFields) > 0 && plan.env != nil {
		if _, ierr := s.UpdateGitOpsIgnoreFields(ctx, plan.app.ID, plan.env.ID, ignoreFields, true); ierr != nil {
			logger.WithCtx(ctx).Warn("漂移回填已提交 Git，但顺带追加免管字段失败",
				zap.String("app", plan.app.Name), zap.String("env", plan.env.Name), zap.Error(ierr))
			s.refreshArgoAppForBinding(ctx, plan.env, plan.app, plan.t.binding)
		}
		return commit, nil
	}
	s.refreshArgoAppForBinding(ctx, plan.env, plan.app, plan.t.binding)
	return commit, nil
}

// deploymentOwnedValuesKeys 由 K8s Deployment 反推并管辖的顶层 values 键（不含 app）；
// service / ingress / 其他扩展键均属于非 Deployment 段落，回填时原样保留。
var deploymentOwnedValuesKeys = []string{
	"image",
	"replicas",
	"revisionHistoryLimit",
	"strategy",
	"selectorLabels",
	"selectorOmitApp",
	"selectorMatchExpressions",
	"metaOmitApp",
	"podOmitApp",
	"paused",
	"containers",
	"initContainers",
	"volumes",
	"imagePullSecrets",
	"tolerations",
	"nodeSelector",
	"affinity",
	"minReadySeconds",
	"progressDeadlineSeconds",
	"podTemplateName",
	"extraPodAnnotations",
	"extraMetaLabels",
	"extraLabels",
	"extraAnnotations",
	"extraSpec",
}

// mergeBackfillValues 将反推出的 Deployment values 增量合并回仓库现有 values.yaml：
//  1. 保留现有 values 中的 service / ingress / app.business / app.team / 自定义扩展字段与注释；
//  2. 对 K8s 默认等价形态（如 strategy: {} vs 默认 RollingUpdate 25%/25%、
//     revisionHistoryLimit=10、progressDeadlineSeconds=600、空 slice/map 占位、主容器省略 pullPolicy 继承顶层）
//     按语义等价判定，不制造假差异；
//  3. 通过 yaml.v3 AST 仅改写实际发生变化的键，未变区域字节级保持原样。
func mergeBackfillValues(currentYAML string, reversed *takeover.ReversedValues) (string, bool, map[string]any, error) {
	reversedMap, err := takeover.ValuesToMap(reversed)
	if err != nil {
		return "", false, nil, err
	}
	var currentMap map[string]any
	if strings.TrimSpace(currentYAML) != "" {
		if err := yaml.Unmarshal([]byte(currentYAML), &currentMap); err != nil {
			// 原文件异常时退化为整份反推输出（兜底安全）
			buf, merr := yaml.Marshal(reversedMap)
			if merr != nil {
				return "", false, nil, merr
			}
			return string(buf), true, reversedMap, nil
		}
	}
	if currentMap == nil {
		buf, merr := yaml.Marshal(reversedMap)
		if merr != nil {
			return "", false, nil, merr
		}
		return string(buf), true, reversedMap, nil
	}

	mergedMap := cloneAnyMap(currentMap)
	changedKeys := map[string]any{}
	deletedKeys := map[string]bool{}

	// 1. 合并 app 块：仅更新 name/namespace，保留 business/team 等自定义字段
	if revApp, ok := reversedMap["app"].(map[string]any); ok {
		curApp, _ := currentMap["app"].(map[string]any)
		nextApp := cloneAnyMap(curApp)
		appChanged := false
		for _, k := range []string{"name", "namespace"} {
			if nextApp[k] != revApp[k] {
				nextApp[k] = revApp[k]
				appChanged = true
			}
		}
		if appChanged {
			mergedMap["app"] = nextApp
			changedKeys["app"] = nextApp
		}
	}

	// 若现有 values 使用了非空 extraPodLabels，Pod 模板标签已统一收口进 reversed.extraLabels，
	// 清理非空 extraPodLabels 防止 Helm 渲染时出现重复标签键；默认空 {} 保持原样不造噪。
	if curExtraPod, exists := currentMap["extraPodLabels"]; exists && !isSemanticallyEmptyValue(curExtraPod) {
		delete(mergedMap, "extraPodLabels")
		deletedKeys["extraPodLabels"] = true
	}

	// 2. 逐键增量合并 Deployment 管辖字段
	for _, key := range deploymentOwnedValuesKeys {
		curVal, curExists := currentMap[key]
		revVal, revExists := reversedMap[key]

		if !revExists {
			if !curExists || isSemanticallyEmptyValue(curVal) {
				continue
			}
			delete(mergedMap, key)
			deletedKeys[key] = true
			continue
		}

		// K8s 默认等价形态：仓库未声明（或为空占位）而 live 带默认补全值时，语义一致不回填噪音
		if isDefaultDeploymentFieldEquivalent(key, curVal, curExists, revVal) {
			continue
		}

		// 主容器省略 imagePullPolicy 时模板自动继承顶层 image.pullPolicy，语义一致不造假差异
		if key == "containers" && containersEquivalentWithTopPullPolicy(curVal, revVal, currentMap["image"], reversedMap["image"]) {
			continue
		}

		if curExists && reflect.DeepEqual(canonicalizeForCompare(curVal), canonicalizeForCompare(revVal)) {
			continue
		}

		mergedMap[key] = revVal
		changedKeys[key] = revVal
	}

	if len(changedKeys) == 0 && len(deletedKeys) == 0 {
		return currentYAML, false, mergedMap, nil
	}

	patched, err := patchYAMLTopLevelKeys(currentYAML, changedKeys, deletedKeys)
	if err != nil {
		// AST 回写异常时退化为整份 mergedMap 序列化（仍保留 service/ingress 等全部非 Deployment 键）
		buf, merr := yaml.Marshal(mergedMap)
		if merr != nil {
			return "", false, nil, merr
		}
		return string(buf), true, mergedMap, nil
	}
	return patched, true, mergedMap, nil
}

func isDefaultDeploymentFieldEquivalent(key string, curVal any, curExists bool, revVal any) bool {
	switch key {
	case "strategy":
		if (!curExists || isSemanticallyEmptyValue(curVal)) && isDefaultRollingUpdateMap(revVal) {
			return true
		}
	case "revisionHistoryLimit":
		if !curExists && revVal == float64(10) {
			return true
		}
	case "progressDeadlineSeconds":
		if !curExists && revVal == float64(600) {
			return true
		}
	}
	return false
}

func isDefaultRollingUpdateMap(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if t, _ := m["type"].(string); t != "" && t != "RollingUpdate" {
		return false
	}
	ru, ok := m["rollingUpdate"].(map[string]any)
	if !ok {
		return true
	}
	surge, _ := ru["maxSurge"].(string)
	unavail, _ := ru["maxUnavailable"].(string)
	return (surge == "25%" || surge == "") && (unavail == "25%" || unavail == "")
}

func containersEquivalentWithTopPullPolicy(curVal, revVal, curImg, revImg any) bool {
	curList, ok1 := curVal.([]any)
	revList, ok2 := revVal.([]any)
	if !ok1 || !ok2 || len(curList) == 0 || len(curList) != len(revList) {
		return false
	}
	topPolicy := ""
	if m, ok := curImg.(map[string]any); ok {
		topPolicy, _ = m["pullPolicy"].(string)
	}
	if topPolicy == "" {
		if m, ok := revImg.(map[string]any); ok {
			topPolicy, _ = m["pullPolicy"].(string)
		}
	}
	if topPolicy == "" {
		return false
	}
	curNorm := make([]any, len(curList))
	revNorm := make([]any, len(revList))
	for i := range curList {
		cm, ok := curList[i].(map[string]any)
		rm, ok2 := revList[i].(map[string]any)
		if !ok || !ok2 {
			return false
		}
		clonedCur := cloneAnyMap(cm)
		clonedRev := cloneAnyMap(rm)
		if i == 0 {
			if _, has := clonedCur["imagePullPolicy"]; !has {
				clonedCur["imagePullPolicy"] = topPolicy
			}
		}
		stripEmptyContainerResources(clonedCur)
		stripEmptyContainerResources(clonedRev)
		curNorm[i] = clonedCur
		revNorm[i] = clonedRev
	}
	return reflect.DeepEqual(canonicalizeForCompare(curNorm), canonicalizeForCompare(revNorm))
}

func stripEmptyContainerResources(cm map[string]any) {
	res, ok := cm["resources"].(map[string]any)
	if !ok {
		return
	}
	empty := true
	for _, k := range []string{"limits", "requests", "claims"} {
		if v, exists := res[k]; exists && !isSemanticallyEmptyValue(v) {
			empty = false
			break
		}
	}
	if empty {
		delete(cm, "resources")
	}
}

func isSemanticallyEmptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	default:
		return false
	}
}

func canonicalizeForCompare(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if val == nil {
				continue
			}
			out[k] = canonicalizeForCompare(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = canonicalizeForCompare(item)
		}
		return out
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return x
	}
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// patchYAMLTopLevelKeys 在 yaml.v3 AST 上按顶层键增量替换/新增/删除，
// 最大限度保留原 values.yaml 的注释、格式与非 Deployment 段落（service/ingress 等）。
func patchYAMLTopLevelKeys(src string, updates map[string]any, deletes map[string]bool) (string, error) {
	var doc yamlv3.Node
	if err := yamlv3.Unmarshal([]byte(src), &doc); err != nil {
		return "", err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yamlv3.MappingNode {
		return "", errors.New("values 根节点不是 YAML mapping")
	}
	root := doc.Content[0]
	applied := make(map[string]bool, len(updates))

	nextContent := make([]*yamlv3.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		kNode, vNode := root.Content[i], root.Content[i+1]
		key := kNode.Value
		if deletes[key] {
			continue
		}
		if newVal, ok := updates[key]; ok {
			encodedNode, err := valueToYAMLNode(newVal)
			if err != nil {
				return "", err
			}
			nextContent = append(nextContent, kNode, encodedNode)
			applied[key] = true
			continue
		}
		nextContent = append(nextContent, kNode, vNode)
	}
	root.Content = nextContent

	// 按固定顺序追加原文件中不存在的新增键（保证确定性）
	appendOrder := append([]string{"app"}, deploymentOwnedValuesKeys...)
	for _, key := range appendOrder {
		if applied[key] {
			continue
		}
		newVal, ok := updates[key]
		if !ok {
			continue
		}
		encodedNode, err := valueToYAMLNode(newVal)
		if err != nil {
			return "", err
		}
		root.Content = append(root.Content,
			&yamlv3.Node{Kind: yamlv3.ScalarNode, Tag: "!!str", Value: key},
			encodedNode,
		)
	}

	var buf bytes.Buffer
	enc := yamlv3.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func valueToYAMLNode(v any) (*yamlv3.Node, error) {
	raw, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc yamlv3.Node
	if err := yamlv3.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return &yamlv3.Node{Kind: yamlv3.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return doc.Content[0], nil
}

// unifiedLineDiff 轻量行级 diff（unified 风格：变更区两侧各留 3 行上下文，
// 更长的未变区段折叠为一行省略号）：公共前后缀裁剪 + 中段 LCS，规模超限退化为
// 整段替换。输出行以 -/+ 开头为变更、其余为上下文，前端 DiffView 直接渲染
func unifiedLineDiff(oldStr, newStr string) string {
	a := strings.Split(strings.TrimRight(oldStr, "\n"), "\n")
	b := strings.Split(strings.TrimRight(newStr, "\n"), "\n")
	// 公共前缀
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	// 公共后缀
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	midA, midB := a[pre:len(a)-suf], b[pre:len(b)-suf]
	if len(midA) == 0 && len(midB) == 0 {
		return ""
	}
	raw := make([]string, 0, len(a)+len(b))
	raw = append(raw, lcsDiffLines(a[:pre], b[:pre])...)
	raw = append(raw, lcsDiffLines(midA, midB)...)
	raw = append(raw, lcsDiffLines(a[len(a)-suf:], b[len(b)-suf:])...)
	return strings.Join(collapseContext(raw), "\n")
}

// diffContextLines 变更区两侧保留的上下文行数
const diffContextLines = 3

// collapseContext 折叠超长的连续上下文区段：头尾各留 diffContextLines 行，
// 中间以一行省略号代替。上下文行保持原文不加前缀，仅以「非 -/+ 开头」识别
func collapseContext(lines []string) []string {
	isCtx := func(l string) bool { return !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "+ ") }
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		if !isCtx(lines[i]) {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		for j < len(lines) && isCtx(lines[j]) {
			j++
		}
		run := lines[i:j]
		if len(run) > diffContextLines*2+1 {
			out = append(out, run[:diffContextLines]...)
			out = append(out, "…")
			out = append(out, run[len(run)-diffContextLines:]...)
		} else {
			out = append(out, run...)
		}
		i = j
	}
	return out
}

// lcsDiffLines 中段差异：LCS 规模可控时按最长公共子序列交错输出 -/+ 行，
// 否则整段先删后加（values 文件通常几十到几百行，LCS 即够）
func lcsDiffLines(a, b []string) []string {
	n, m := len(a), len(b)
	if n*m > 1_000_000 {
		out := make([]string, 0, n+m)
		for _, l := range a {
			out = append(out, "- "+l)
		}
		for _, l := range b {
			out = append(out, "+ "+l)
		}
		return out
	}
	// dp[i][j] = a[i:] 与 b[j:] 的 LCS 长度
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	out := make([]string, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, a[i])
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, "- "+a[i])
	}
	for ; j < m; j++ {
		out = append(out, "+ "+b[j])
	}
	return out
}

func ensureYAMLTrailingNewline(s string) string {
	if strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}
