package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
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

// DriftBackfillPreview 回填预览结果（v2.0 Kustomize 双层协同回填：deployment.yaml + kustomization.yaml）
type DriftBackfillPreview struct {
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Application string `json:"application"`
	PlatformApp string `json:"platform_app,omitempty"`
	// PlatformAppID 平台应用 ID：前端据此跳转应用详情或一键配置免管字段
	PlatformAppID   string                `json:"platform_app_id,omitempty"`
	Environment     string                `json:"environment"`
	EnvironmentID   string                `json:"environment_id,omitempty"`
	Namespace       string                `json:"namespace,omitempty"`
	RepoURL         string                `json:"repo_url,omitempty"`
	Branch          string                `json:"branch,omitempty"`
	KustomizePath   string                `json:"kustomize_path,omitempty"`
	ValuesPath      string                `json:"values_path,omitempty"`
	CurrentContent  string                `json:"current_content,omitempty"`
	TargetContent   string                `json:"target_content,omitempty"`
	Files           map[string]string     `json:"files,omitempty"`
	Diff            string                `json:"diff,omitempty"`
	RenderedDiff    string                `json:"rendered_diff,omitempty"`
	PendingApproval bool                  `json:"pending_approval,omitempty"`
	DeploymentID    string                `json:"deployment_id,omitempty"`
	RenderSeverity  string                `json:"render_severity,omitempty"`
	RenderDetails   []takeover.DiffDetail `json:"render_details,omitempty"`
	// ArgoDiffDetails ArgoCD managed-resources 实时对比出的 Deployment 漂移字段（含 JSON Pointer，支持一键加免管）
	ArgoDiffDetails []DriftFieldDiff `json:"argo_diff_details,omitempty"`
	// CanIgnoreFields 是否支持对当前平台应用一键写入免管字段
	CanIgnoreFields bool `json:"can_ignore_fields,omitempty"`
	// PendingInitialSync 为 true 表示应用处于「接管待首同步」观察态（尚未开启自动同步或完成首次 ArgoCD 同步打标）
	PendingInitialSync bool `json:"pending_initial_sync,omitempty"`
}

// driftBackfillPlan 预览/提交共用的完整推导产物
type driftBackfillPlan struct {
	status         string
	message        string
	env            *model.Environment
	app            *model.Application
	t              *envAppTarget
	snap           *envAppSnapshot
	nextFiles      map[string]string
	current        string
	target         string
	lineDiff       string
	renderedDiff   string
	renderSeverity string
}

// resolveDriftBackfillApp 按 ArgoCD 应用名解析本环境已绑定的平台应用；
// 找不到返回 nil（非管辖漂移，不报错——这是合法状态不是异常）
func (s *ApplicationService) resolveDriftBackfillApp(ctx context.Context, env *model.Environment, argoAppName string) (*model.Application, error) {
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
	apps, err := s.apps.FindRegisteredTakeoverByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	for i := range apps {
		b := apps[i].Takeover
		if b == nil {
			if ArgoCDApplicationName(apps[i].Name, env.Name) == argoAppName {
				return &apps[i], nil
			}
			continue
		}
		if b.ArgoCDApplication == argoAppName || ArgoCDApplicationName(apps[i].Name, env.Name) == argoAppName {
			return &apps[i], nil
		}
	}
	mains, err := s.apps.FindGitOpsByEnvironment(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	for i := range mains {
		g := mains[i].GitOps
		if g == nil {
			if ArgoCDApplicationName(mains[i].Name, env.Name) == argoAppName {
				return &mains[i], nil
			}
			continue
		}
		if g.ArgoCDApplication == argoAppName || ArgoCDApplicationName(mains[i].Name, env.Name) == argoAppName {
			return &mains[i], nil
		}
	}
	return nil, nil
}

// computeDriftBackfillPlan 解析目标 → 读集群 live Deployment → 读 GitOps 目录 →
// kustomize.BackfillDriftManifests 双层协同回填（deployment.yaml + kustomization.yaml）+ krusty 终态零差异校验。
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
		plan.message = "该漂移应用不是本环境已绑定的平台应用，平台没有它的 GitOps 配置通道，无法回填；请确认归属或先完成环境接入"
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
	if s.gitopsBindings == nil {
		plan.status = DriftBackfillUnmanaged
		plan.message = "GitOps 绑定仓储未装配，无法回填"
		return plan, nil
	}
	row, err := s.gitopsBindings.Find(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		plan.status = DriftBackfillUnmanaged
		plan.message = "该应用在目标环境尚未建立标准 envs/<env>/<app> Kustomize 绑定，无法回填"
		return plan, nil
	}
	t, err := s.resolveEnvAppTarget(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	plan.t = t
	workloadName := t.binding.EffectiveWorkloadName(app.Name)
	live, err := k8s.GetDeployment(ctx, []byte(env.K8sKubeconfig), t.binding.Namespace, workloadName)
	if err != nil && apierrors.IsNotFound(err) && in.Application != "" && in.Application != workloadName {
		live, err = k8s.FindDeploymentByInstance(ctx, []byte(env.K8sKubeconfig), t.binding.Namespace, in.Application)
	}
	if err != nil {
		if apierrors.IsNotFound(err) {
			plan.status = DriftBackfillMissingLive
			plan.message = fmt.Sprintf("集群中已不存在工作负载 %s/%s，漂移形态超出回填语义（回填只会写入不存在的期望），请先核实工作负载去向", t.binding.Namespace, workloadName)
			return plan, nil
		}
		return nil, errx.ServiceUnavailableDetail("无法读取集群工作负载: ", err)
	}

	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	plan.snap = snap

	beforeYAML := ""
	if prev, rerr := kustomize.RenderInMemory(snap.files, false); rerr == nil {
		beforeYAML = prev.YAML
	}
	plan.current = ensureYAMLTrailingNewline(beforeYAML)

	nextFiles, rendered, kDiff, berr := kustomize.BackfillDriftManifests(snap.files, live, kustomize.DriftBackfillOptions{
		Header:          t.header(),
		TargetContainer: t.binding.TargetContainer,
		HPAManaged:      t.binding.HPAManaged,
	})
	if berr != nil {
		plan.status = DriftBackfillBlocked
		plan.renderSeverity = takeover.SeverityMajor
		plan.message = "双层协同回填终态校验未通过，回填后 ArgoCD 仍无法收敛，已阻断提交：" + berr.Error()
		return plan, nil
	}

	plan.nextFiles = nextFiles
	plan.target = ensureYAMLTrailingNewline(rendered.YAML)
	plan.lineDiff = unifiedLineDiff(beforeYAML, rendered.YAML)
	plan.renderedDiff = kDiff
	plan.renderSeverity = takeover.SeverityNone

	if sameFileSet(snap.files, nextFiles) || strings.TrimSpace(plan.lineDiff) == "" {
		plan.status = DriftBackfillNoChange
		plan.message = "以集群现值重算的 Kustomize 渲染清单与仓库当前配置语义一致：漂移来自 live-only 元数据（如 Rancher 注入的 cattle.io 注解或 Webhook 字段），清单回填无法消除。请在下方或应用详情中将这些字段加入免管（ignoreDifferences）"
		return plan, nil
	}

	plan.status = DriftBackfillReady
	return plan, nil
}

// DriftBackfillPreview 漂移回填预览：以集群 live 双层回填 deployment.yaml + kustomization.yaml 并与仓库渲染态 diff，
// 附管辖/渲染护栏结论，不写入任何目标（Git/ArgoCD/K8s 均只读）
func (s *ApplicationService) DriftBackfillPreview(ctx context.Context, in DriftBackfillRequest, userID string, isAdmin bool) (*DriftBackfillPreview, error) {
	plan, err := s.computeDriftBackfillPlan(ctx, in, userID, isAdmin, false)
	if err != nil {
		return nil, err
	}
	out := &DriftBackfillPreview{
		Status:         plan.status,
		Message:        plan.message,
		Application:    in.Application,
		Environment:    in.Environment,
		RenderSeverity: plan.renderSeverity,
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
		out.RepoURL = plan.t.repoURL
		out.Branch = plan.t.branch
		out.KustomizePath = plan.t.dir
		out.ValuesPath = path.Join(plan.t.dir, "kustomization.yaml")
		out.CurrentContent = plan.current
		out.PendingApproval = plan.t.requiresApproval()
	}
	if plan.target != "" {
		out.TargetContent = plan.target
	}
	if len(plan.nextFiles) > 0 {
		out.Files = plan.nextFiles
	}
	if plan.status == DriftBackfillReady {
		out.Diff = plan.lineDiff
		out.RenderedDiff = plan.lineDiff
	}
	// 尽力拉取 ArgoCD managed-resources 与 status.resources 的精确字段/资源级差异（失败静默降级，不阻断回填预览）
	if plan.env != nil {
		project := plan.env.EffectiveArgoCDProject()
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
				out.Message = "Git 配置与集群现值已 100% 对齐（0 业务差异、0 待免管元数据差异）。当前 OutOfSync 仅因应用处于「待首同步」观察态、尚未执行首次 ArgoCD 同步握手打标；前往应用详情执行一次同步即可收敛为 Synced（Pod 模板一致，不会重启 Pod）"
			} else {
				out.Message = "以集群现值重算的 Kustomize 清单与仓库语义一致，且当前未检出待免管的 Deployment 字段差异；请前往应用详情核对 ArgoCD 同步状态或触发刷新"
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

// DriftBackfillCommit 漂移回填提交：重算双层目标清单（含集群/仓库再变化护栏），
// 免审批环境直接原子提交 deployment.yaml + kustomization.yaml；
// 生产 / require_approval 环境生成 change_type="drift_backfill" 的 pending_approval 配置变更审批单。
func (s *ApplicationService) DriftBackfillCommit(ctx context.Context, in DriftBackfillRequest, operator string, userID string, isAdmin bool) (*ConfigChangeResult, error) {
	plan, err := s.computeDriftBackfillPlan(ctx, in, userID, isAdmin, true)
	if err != nil {
		return nil, err
	}
	switch plan.status {
	case DriftBackfillUnmanaged:
		return nil, errx.Conflict("该漂移应用不是平台已绑定的 GitOps 应用，无法回填")
	case DriftBackfillMissingLive:
		return nil, errx.Conflict("集群中已不存在该工作负载，无法回填")
	case DriftBackfillNoChange:
		return nil, errx.Validation("Kustomize 渲染清单与集群已一致，无需回填；漂移来自 live-only 元数据，请配置 ignoreDifferences 免管")
	case DriftBackfillBlocked:
		return nil, errx.Conflict(plan.message)
	}
	if strings.TrimSpace(in.TargetContent) == "" {
		return nil, errx.Validation("缺少预览确认内容，请先回填预览后再提交")
	}
	if ensureYAMLTrailingNewline(in.TargetContent) != plan.target {
		return nil, errx.Conflict("集群或仓库状态在预览后再次变化，本次预览内容已失效，请重新预览后提交")
	}
	ignoreFields := normalizeIgnoreFields(in.IgnoreFields)
	if len(ignoreFields) > 0 {
		if err := takeover.ValidateIgnoreFields(ignoreFields); err != nil {
			return nil, errx.Validation(err.Error())
		}
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	res, err := s.submitConfigChange(
		ctx,
		plan.t,
		plan.snap,
		plan.nextFiles,
		plan.snap.token,
		model.DeploymentChangeTypeDriftBackfill,
		"drift backfill manifests from live cluster",
		operator,
	)
	if err != nil {
		return nil, err
	}
	if len(ignoreFields) > 0 && plan.env != nil {
		if _, ierr := s.UpdateGitOpsIgnoreFields(ctx, plan.app.ID, plan.env.ID, ignoreFields, true); ierr != nil {
			logger.WithCtx(ctx).Warn("漂移回填已受理/提交，但顺带追加免管字段失败",
				zap.String("app", plan.app.Name), zap.String("env", plan.env.Name), zap.Error(ierr))
		}
	}
	return res, nil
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
