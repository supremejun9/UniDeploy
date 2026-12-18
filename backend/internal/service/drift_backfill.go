package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/yaml"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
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
	Environment   string `json:"environment" binding:"required"`
	Application   string `json:"application" binding:"required"`
	TargetContent string `json:"target_content,omitempty"`
}

// DriftBackfillPreview 回填预览结果
type DriftBackfillPreview struct {
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Application string `json:"application"`
	PlatformApp string `json:"platform_app,omitempty"`
	// PlatformAppID 平台应用 ID：no_change 状态前端据此跳转应用详情配置免管字段
	PlatformAppID string `json:"platform_app_id,omitempty"`
	Environment   string `json:"environment"`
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
	targetYAML, err := yaml.Marshal(reversed)
	if err != nil {
		return nil, fmt.Errorf("序列化目标 values 失败: %w", err)
	}
	plan.target = ensureYAMLTrailingNewline(string(targetYAML))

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

	if plan.current == plan.target {
		plan.status = DriftBackfillNoChange
		plan.message = "以集群反推的 values 与仓库完全一致：漂移来自 live-only 元数据（如 Rancher 注入的 cattle.io 注解），values 回填无法消除。请在该应用详情的「GitOps 配置」卡中配置免管字段（ignoreDifferences），这些字段将不再参与漂移检测"
		return plan, nil
	}

	// 渲染校验：反推 values + 模板仓 chart 渲染出的 Deployment 必须能对齐 live，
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
	valuesMap, err := takeover.ValuesToMap(reversed)
	if err != nil {
		return nil, err
	}
	result, err := takeover.ValidateFromFiles(dir, valuesMap, live)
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
	return out, nil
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

	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	deadline := time.Now().Add(60 * time.Second)
	_, release, err := claimApplicationWrite(ctx, s.apps, plan.app.ID, deadline, false)
	if err != nil {
		return "", err
	}
	defer release()
	lockCtx, releaseRepo, err := lockGitOpsRepo(ctx, s.gitOpsLocker, plan.t.binding.RepoURL)
	if err != nil {
		return "", err
	}
	defer releaseRepo()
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
	// 提交成功后即时刷新部署配置快照（与在线编辑同款，不等后台周期）
	s.storeDeploymentConfigSnapshot(ctx, plan.app, plan.t.binding.Namespace, plan.target)
	return commit, nil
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
