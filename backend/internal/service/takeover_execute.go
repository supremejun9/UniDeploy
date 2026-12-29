package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
)

func (s *TakeoverService) Scan(ctx context.Context, envID string) ([]takeover.ScannedDeployment, error) {
	discovered, err := s.scanAnnotated(ctx, envID)
	if err != nil {
		return nil, err
	}
	result := make([]takeover.ScannedDeployment, 0, len(discovered))
	for _, d := range discovered {
		result = append(result, d.Info)
	}
	return result, nil
}

// scanAnnotated 扫描 + 平台占用标注 + 自家产物放宽：Scan / runItems / executeItem
// 三处统一走此口径，保证 AlreadyManaged 判定完全一致——否则他环境自家产物触发的
// already_managed 只在扫描侧被放宽，执行阶段仍按已纳管跳过（扫描可选但执行必跳）
func (s *TakeoverService) scanAnnotated(ctx context.Context, envID string) ([]takeover.DiscoveredDeployment, error) {
	discovered, err := s.scan(ctx, envID)
	if err != nil {
		return nil, err
	}
	if s.apps == nil || len(discovered) == 0 {
		return discovered, nil
	}
	names := make([]string, 0, len(discovered))
	for _, d := range discovered {
		names = append(names, d.Info.Name)
	}
	apps, err := s.apps.FindActiveByNames(ctx, names)
	if err != nil {
		logger.L.Warn("接管占用标注查询失败，按未占用处理", zap.Error(err))
		return discovered, nil
	}
	bindingEnvs, bindingRows := s.loadBindings(ctx, apps)
	envNames := s.envNamesFor(ctx, apps, bindingRows)
	if _, ok := envNames[envID]; !ok {
		if env, e := s.envRepo.FindByID(ctx, envID); e == nil {
			envNames[envID] = env.Name
		}
	}
	infos := make([]takeover.ScannedDeployment, len(discovered))
	for i := range discovered {
		infos[i] = discovered[i].Info
	}
	annotatePlatformManaged(infos, apps, envNames, envID, bindingEnvs)
	relaxAlreadyManagedForOwnArtifacts(infos, apps, bindingEnvs, bindingRows, envNames, envID)
	for i := range discovered {
		discovered[i].Info = infos[i]
	}
	return discovered, nil
}

// scan 扫描环境并返回携带完整 Deployment 的内部结果
func (s *TakeoverService) scan(ctx context.Context, envID string) ([]takeover.DiscoveredDeployment, error) {
	env, err := s.envRepo.FindByID(ctx, envID)
	if err != nil {
		return nil, err
	}
	clientset, err := s.clientsets.Get(env.ID, []byte(env.K8sKubeconfig))
	if err != nil {
		return nil, fmt.Errorf("构造 K8s 客户端失败: %w", err)
	}
	lister := deploymentLister{
		deployments: clientset.AppsV1().Deployments(corev1.NamespaceAll),
	}
	argo := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	scanner := takeover.NewScanner(lister, argocdAppNames{client: argo}, env.Name).
		WithCompanions(takeover.CompanionListers{
			StatefulSets: clientset.AppsV1().StatefulSets(corev1.NamespaceAll),
			CronJobs:     clientset.BatchV1().CronJobs(corev1.NamespaceAll),
			HPAs:         clientset.AutoscalingV2().HorizontalPodAutoscalers(corev1.NamespaceAll),
			HPAsV1:       clientset.AutoscalingV1().HorizontalPodAutoscalers(corev1.NamespaceAll),
		})
	discovered, err := scanner.Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("扫描 Deployment 失败: %w", err)
	}
	if len(discovered) > 0 && discovered[0].Info.HPAProbeWarning != "" {
		logger.L.Warn("接管扫描 HPA 探测失败，执行阶段将 fail-closed 拦截",
			zap.String("env_id", env.ID),
			zap.String("env_name", env.Name),
			zap.String("warning", discovered[0].Info.HPAProbeWarning),
		)
	}
	return discovered, nil
}

// ExecuteOptions 接管任务选项
type ExecuteOptions struct {
	AutoSync      bool   `json:"auto_sync"`
	CreateMR      bool   `json:"create_mr"`
	CommitMessage string `json:"commit_message"`
	// Overwrite 模板文件已存在且内容不同时允许覆盖（默认 false：该项 failed 并提示需 overwrite）
	Overwrite bool `json:"overwrite"`
	// AllowPlaintextSensitiveEnv 仅非生产环境允许显式确认后放行明文敏感环境变量护栏（生产环境强制拒绝）
	AllowPlaintextSensitiveEnv bool              `json:"allow_plaintext_sensitive_env,omitempty"`
	TargetContainers           map[string]string `json:"target_containers,omitempty"`
	IncludeServices            *bool             `json:"include_services,omitempty"`
	IncludeIngresses           *bool             `json:"include_ingresses,omitempty"`
}

// ExecuteRequest 执行接管请求
type ExecuteRequest struct {
	EnvID       string         `json:"env_id" binding:"required"`
	Deployments []string       `json:"deployments" binding:"required,min=1"`
	Options     ExecuteOptions `json:"options"`
}

// Execute 创建接管任务并异步执行。同步段完成扫描校验与 task/items 落库，
// 返回后由后台 goroutine 逐项执行：反推 → 渲染验证 → GitLab 写入 → ArgoCD 创建。
// 生产环境仅 admin/ops 可执行：接管直写 GitOps 仓与 ArgoCD、绕过部署审批门禁，
// developer（仅持有 deployments:create）放行会打开生产旁路（预览仍可用）
// takeoverRoleAllowed 接管执行类写操作的岗位门禁：生产环境或开启部署审批的环境
// 仅 admin/ops 可执行（developer 可扫描/预览确认影响面）
func takeoverRoleAllowed(env *model.Environment, role string, extraRoles ...string) bool {
	if !env.IsProduction && !env.RequireApproval {
		return true
	}
	if role == model.RoleAdmin || role == model.RoleOps {
		return true
	}
	for _, r := range extraRoles {
		if r == model.RoleAdmin || r == model.RoleOps {
			return true
		}
	}
	return false
}

func (s *TakeoverService) Execute(ctx context.Context, req ExecuteRequest, operator string, role string, extraRoles ...string) (*model.TakeoverTask, error) {
	// The Application is always created with manual sync. A request from an older
	// frontend must not silently turn automated sync back on.
	if req.Options.AutoSync {
		return nil, errx.Validation("接管后请在任务详情中手动确认同步，不支持自动同步")
	}
	if req.Options.CreateMR {
		return nil, fmt.Errorf("接管前需将资源清单写入 ArgoCD 所引用的分支，暂不支持 MR 模式")
	}
	env, err := s.envRepo.FindByID(ctx, req.EnvID)
	if err != nil {
		return nil, err
	}
	if !takeoverRoleAllowed(env, role, extraRoles...) {
		return nil, errx.Forbidden("生产/需审批环境的存量接管仅 admin/ops 可执行；developer 可使用预览确认影响面")
	}
	if req.Options.AllowPlaintextSensitiveEnv && env.IsProduction {
		return nil, errx.Validation("生产环境禁止跳过明文敏感环境变量护栏，请先改为加密 Secret 引用后再接管")
	}
	discovered, err := s.scan(ctx, req.EnvID)
	if err != nil {
		return nil, err
	}
	selected, err := resolveTakeoverTargets(discovered, req.Deployments)
	if err != nil {
		return nil, err
	}
	// GitOps paths and ArgoCD names still use the app name: do not silently
	// overwrite two same-name workloads in one batch.
	names := map[string]bool{}
	for _, d := range selected {
		if names[d.Info.Name] {
			return nil, fmt.Errorf("同批次不能接管不同命名空间的同名应用 %s，请分别处理并核对 GitOps 命名", d.Info.Name)
		}
		names[d.Info.Name] = true
	}
	if err := s.rejectPlatformOccupied(ctx, req.EnvID, selected); err != nil {
		return nil, err
	}
	// 深度护栏同步拦截：明文敏感 env（除非非生产环境显式确认放行）/ HPA 探测失败直接拒绝发起，避免生成注定失败的 task
	allowPlaintext := req.Options.AllowPlaintextSensitiveEnv && !env.IsProduction
	for _, d := range selected {
		if err := rejectGuardrailBlockingWithOptions(d.Info, allowPlaintext); err != nil {
			return nil, err
		}
	}
	// 在途去重：同一 (env_id, app_name) 已有 pending/running 明细时拒绝重复发起，防双击/并发建重
	inflightNames := make([]string, 0, len(selected))
	for _, d := range selected {
		inflightNames = append(inflightNames, d.Info.Name)
	}
	inflight, err := s.takeoverRepo.InFlightAppNames(ctx, req.EnvID, inflightNames)
	if err != nil {
		return nil, err
	}
	if len(inflight) > 0 {
		return nil, errx.Conflict(fmt.Sprintf("应用 %s 已有进行中的接管任务，请等待其完成后再发起", strings.Join(inflight, "、")))
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	task := &model.TakeoverTask{
		EnvID:     env.ID,
		Status:    model.TakeoverStatusPending,
		Total:     len(req.Deployments),
		Options:   model.TakeoverTaskOptions(req.Options),
		CreatedBy: operator,
	}
	items := make([]model.TakeoverItem, 0, len(req.Deployments))
	for _, d := range selected {
		items = append(items, model.TakeoverItem{
			AppName:    d.Info.Name,
			Namespace:  d.Info.Namespace,
			Template:   d.Info.MatchedTemplate,
			Confidence: d.Info.Confidence,
			Status:     model.TakeoverStatusPending,
			SyncStatus: "pending",
		})
	}
	if err := s.takeoverRepo.CreateTaskWithItems(ctx, task, items); err != nil {
		return nil, err
	}
	// 后台执行：不跟随请求 ctx（请求返回后任务继续）
	go s.runTask(task.ID)
	return task, nil
}

// takeoverRunTimeout 单次接管任务执行上限：runTask/runItems 共用；
// 悬挂任务恢复阈值在此基础上留落库收尾余量，避免误判其它副本仍在执行的合法任务
const (
	takeoverRunTimeout     = 30 * time.Minute
	takeoverStaleTaskAfter = takeoverRunTimeout + 10*time.Minute
)

// RecoverStaleTasks 恢复进程中断遗留的悬挂接管任务（leader 周期调用）：
// 执行者崩溃后任务永久停在 pending/running 且无重试入口；超阈值未推进的任务
// 收敛 failed，未完结明细同步收敛，使 RetryTask 可用
func (s *TakeoverService) RecoverStaleTasks(ctx context.Context) error {
	n, err := s.takeoverRepo.RecoverStaleTasks(ctx, time.Now().Add(-takeoverStaleTaskAfter))
	if err != nil {
		return err
	}
	if n > 0 {
		logger.L.Warn("恢复悬挂接管任务（执行进程中断遗留）", zap.Int64("recovered", n))
	}
	return nil
}

// runTask 后台逐项执行接管流水线
func (s *TakeoverService) runTask(taskID string) {
	// 后台 goroutine 不在 Gin Recovery 覆盖内，panic 会崩整个进程；
	// 接管要消化集群返回的任意畸形 live 对象，兜底转错误并把任务置 failed
	defer func() {
		if r := recover(); r != nil {
			logger.L.Error("接管任务 goroutine panic", zap.String("task_id", taskID), zap.Any("panic", r), zap.Stack("stack"))
			persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer persistCancel()
			if err := s.takeoverRepo.FailTaskAndInFlightItems(persistCtx, taskID, fmt.Sprintf("接管执行异常终止: %v", r)); err != nil {
				logger.L.Error("接管任务收尾更新失败", zap.String("task_id", taskID), zap.Error(err))
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), takeoverRunTimeout)
	defer cancel()

	task, err := s.takeoverRepo.FindTaskByID(ctx, taskID)
	if err != nil {
		logger.L.Error("接管任务读取失败", zap.String("task_id", taskID), zap.Error(err))
		return
	}
	task.Status = model.TakeoverStatusRunning
	if err := s.takeoverRepo.SaveTask(ctx, task); err != nil {
		logger.L.Error("接管任务状态更新失败", zap.String("task_id", taskID), zap.Error(err))
		return
	}

	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		task.Status = model.TakeoverStatusFailed
		now := time.Now()
		task.FinishedAt = &now
		_ = s.takeoverRepo.SaveTask(ctx, task)
		logger.L.Error("接管任务明细读取失败", zap.String("task_id", taskID), zap.Error(err))
		return
	}
	s.runItems(runSpec{task: task, items: items, operator: task.CreatedBy, baseCompleted: 0, options: task.Options, discovered: nil})
}

// findTarget 从预扫结果中定位 item 对应的 Deployment
// rejectGuardrailBlocking 深度护栏：阻断级发现项（明文敏感 env / HPA 探测失败）拒绝接管
func rejectGuardrailBlocking(info takeover.ScannedDeployment) error {
	return rejectGuardrailBlockingWithOptions(info, false)
}

// rejectGuardrailBlockingWithOptions 深度护栏校验；仅当调用方确认非生产环境显式放行时，
// 允许跳过 plaintext_env 阻断（其余阻断项如 HPA 探测失败仍强制 fail-closed 拦截）
func rejectGuardrailBlockingWithOptions(info takeover.ScannedDeployment, allowPlaintextSensitiveEnv bool) error {
	var blocked []string
	for _, f := range takeover.GuardrailFindings(info) {
		if f.Severity == takeover.GuardrailBlock {
			if f.Kind == "plaintext_env" && allowPlaintextSensitiveEnv {
				continue
			}
			blocked = append(blocked, f.Message)
		}
	}
	if len(blocked) == 0 {
		return nil
	}
	return errx.Validation("深度护栏拦截：" + strings.Join(blocked, "；"))
}

func findTarget(discovered []takeover.DiscoveredDeployment, namespace, name string) *takeover.DiscoveredDeployment {
	for i := range discovered {
		if discovered[i].Info.Name == name && discovered[i].Info.Namespace == namespace {
			return &discovered[i]
		}
	}
	return nil
}

// executeItem 单个应用的接管流水线：反推 → 渲染验证 → GitLab 写入 → ArgoCD 创建
func (s *TakeoverService) executeItem(ctx context.Context, item *model.TakeoverItem, envID, operator string, options model.TakeoverTaskOptions, discovered []takeover.DiscoveredDeployment) {
	item.Status = model.TakeoverStatusRunning
	if err := s.takeoverRepo.SaveExecutionItem(ctx, item, model.TakeoverStatusPending); err != nil {
		item.Status = model.TakeoverStatusFailed
		logger.L.Error("无法领取接管明细", zap.String("item_id", item.ID), zap.Error(err))
		return
	}
	finish := func(status, message string) bool {
		now := time.Now()
		item.Status, item.Error, item.FinishedAt = status, message, &now
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.takeoverRepo.SaveExecutionItem(persistCtx, item, model.TakeoverStatusRunning); err != nil {
			item.Status = model.TakeoverStatusFailed
			logger.L.Error("接管明细收尾更新失败", zap.String("item_id", item.ID), zap.Error(err))
			return false
		}
		return true
	}

	if discovered == nil {
		var err error
		discovered, err = s.scanAnnotated(ctx, envID)
		if err != nil {
			finish(model.TakeoverStatusFailed, "扫描失败: "+err.Error())
			return
		}
	}
	target := findTarget(discovered, item.Namespace, item.AppName)
	if target == nil {
		finish(model.TakeoverStatusSkipped, "Deployment 不存在（可能已被删除）")
		return
	}
	if target.Info.AlreadyManaged {
		finish(model.TakeoverStatusSkipped, "已被 ArgoCD 纳管，跳过")
		return
	}
	if target.Info.OwnerReferenced {
		finish(model.TakeoverStatusSkipped, "被其它资源管理（ownerReferences），跳过")
		return
	}
	env, err := s.envRepo.FindByID(ctx, envID)
	if err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	// 深度护栏复检：扫描到执行之间集群可能新增明文敏感 env 或 HPA 探测失败；生产环境绝不允许跳过明文敏感 env 护栏
	allowPlaintext := options.AllowPlaintextSensitiveEnv && !env.IsProduction
	if err := rejectGuardrailBlockingWithOptions(target.Info, allowPlaintext); err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	// 平台占用复检：Execute/RetryTask 入口到后台执行之间他环境可能已进入接管或本环境已绑定；
	// 命中占用在触碰 GitLab/ArgoCD 前直接失败，避免最后一步登记才报冲突留下外部孤儿资源
	if err := s.rejectPlatformOccupied(ctx, envID, []takeover.DiscoveredDeployment{*target}); err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	createdAt := item.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	targetContainer := ""
	if len(options.TargetContainers) > 0 {
		if c := strings.TrimSpace(options.TargetContainers[item.Namespace+"/"+item.AppName]); c != "" {
			targetContainer = c
		} else if c := strings.TrimSpace(options.TargetContainers[item.AppName]); c != "" {
			targetContainer = c
		}
	}
	includeServices := false
	if options.IncludeServices != nil {
		includeServices = *options.IncludeServices
	}
	includeIngresses := false
	if options.IncludeIngresses != nil {
		includeIngresses = *options.IncludeIngresses
	}
	files, err := takeover.GenerateFilesWithOptions(target, takeover.BrownfieldFileOptions{
		AppName:          item.AppName,
		EnvName:          env.Name,
		Operator:         operator,
		GeneratedAt:      createdAt,
		TargetContainer:  targetContainer,
		IncludeServices:  includeServices,
		IncludeIngresses: includeIngresses,
	})
	if err != nil {
		finish(model.TakeoverStatusFailed, "生成 Kustomize 清单失败: "+err.Error())
		return
	}

	if options.CreateMR || options.AutoSync {
		finish(model.TakeoverStatusFailed, "存量任务的自动同步或 MR 模式已停用，请重新发起接管")
		return
	}
	repo, branch, err := resolveGitOpsRepoForEnv(ctx, s.gitlabRepoRepo, env)
	if err != nil {
		finish(model.TakeoverStatusFailed, "读取 GitOps 配置仓失败: "+err.Error())
		return
	}
	if item.RepoURL != "" && (item.RepoURL != repo.URL || item.Revision != branch || item.ArgoURL != takeoverArgoURL(env.ArgoCDURL) || item.ArgoProject != env.EffectiveArgoCDProject()) {
		finish(model.TakeoverStatusFailed, "原接管来源已变化，请先核对残留资源")
		return
	}
	validation, err := validateTakeoverFiles(files, target)
	if err != nil {
		finish(model.TakeoverStatusFailed, "渲染验证失败: "+err.Error())
		return
	}
	consistent := validation.Consistent
	item.RenderConsistent = &consistent
	item.Severity = validation.Severity
	item.Diff = validation.Diff
	if validation.Severity == takeover.SeverityMajor {
		finish(model.TakeoverStatusSkipped, "渲染不一致（major），拒绝接管；详情见 diff")
		return
	}

	writer, err := s.templateWriterFor(repo, branch)
	if err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	item.EnvironmentID, item.ArgoProject, item.ArgoURL = env.ID, env.EffectiveArgoCDProject(), takeoverArgoURL(env.ArgoCDURL)
	item.ArgoCDAppName = ArgoCDApplicationName(item.AppName, env.Name)
	item.RepoURL, item.Revision, item.ChartPath, item.ValuesPath = repo.URL, branch, "", ""
	item.KustomizePath, item.WorkloadKind, item.WorkloadName = files.KustomizePath, model.WorkloadKindDeployment, files.WorkloadName
	item.TargetContainer, item.HPAManaged = files.TargetContainer, files.HPAManaged
	client := argocd.NewClient(item.ArgoURL, env.ArgoCDToken)
	mgr := argoAppManager{client: client}
	attach := func(live map[string]any) error {
		meta, _ := live["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		if labels[takeover.LabelTakeoverItem] != item.ID {
			return errx.Conflict("同名 ArgoCD 应用已存在，不覆盖")
		}
		_, uid, err := verifyTakeoverApp(live, item, env)
		if err == nil {
			item.ArgoUID = uid
		}
		return err
	}
	live, err := client.GetApplicationInProject(ctx, item.ArgoCDAppName, item.ArgoProject)
	if err == nil {
		if err := attach(live); err != nil {
			finish(model.TakeoverStatusFailed, err.Error())
			return
		}
	} else {
		if !errors.Is(err, argocd.ErrApplicationNotFound) || item.ArgoUID != "" {
			finish(model.TakeoverStatusFailed, "无法确认接管 Application 归属: "+err.Error())
			return
		}
		if err := s.takeoverRepo.SaveExecutionItem(ctx, item, model.TakeoverStatusRunning); err != nil {
			finish(model.TakeoverStatusFailed, "保存接管目标失败: "+err.Error())
			return
		}
		result, err := writer.Write(ctx, takeover.AppTemplateFiles{
			AppName: item.AppName, EnvName: env.Name, WorkloadName: files.WorkloadName, Namespace: item.Namespace, Operator: operator,
			Files: takeover.FilesFromTakeoverFiles(files), LocalFiles: files.LocalFiles,
		}, takeover.WriteOptions{Overwrite: options.Overwrite})
		if err != nil {
			if errors.Is(err, takeover.ErrFileConflict) {
				finish(model.TakeoverStatusSkipped, takeover.ErrFileConflict.Error()+"，可在重试时勾选 overwrite 覆盖: "+err.Error())
				return
			}
			finish(model.TakeoverStatusFailed, "模板仓写入失败: "+err.Error())
			return
		}
		item.Revision = result.Branch
		if result.CommitSHA != "" {
			item.GitCommitSHA = result.CommitSHA
		} else if item.GitCommitSHA == "" && result.ExistingCommitSHA != "" {
			item.GitCommitSHA = result.ExistingCommitSHA
		}
		if err := s.takeoverRepo.SaveExecutionItem(ctx, item, model.TakeoverStatusRunning); err != nil {
			finish(model.TakeoverStatusFailed, "保存模板仓写入结果失败: "+err.Error())
			return
		}
		allowNS := env.AllowCreateNamespace
		createErr := takeover.EnsureTakeoverApplication(ctx, mgr, takeover.ArgoAppConfig{
			Name: item.ArgoCDAppName, Project: item.ArgoProject, SystemNamespace: "argocd",
			DestinationServer: env.EffectiveArgoCDDestinationServer(), DestinationNamespace: item.Namespace,
			RepoURL: item.RepoURL, Branch: item.Revision, KustomizePath: item.KustomizePath,
			AppName: item.AppName, WorkloadName: item.WorkloadName, EnvironmentID: env.ID, EnvironmentName: env.Name,
			ItemID: item.ID, AllowCreateNamespace: &allowNS, HPAManaged: item.HPAManaged,
			IgnoreDifferences: takeover.DefaultTakeoverIgnoreDifferences(target.Deployment, item.HPAManaged),
		})
		live, err := client.GetApplicationInProject(ctx, item.ArgoCDAppName, item.ArgoProject)
		if err == nil {
			err = attach(live)
		}
		if err != nil {
			finish(model.TakeoverStatusFailed, "ArgoCD 接管结果未确认: "+errors.Join(createErr, err).Error())
			return
		}
	}
	if !finish(model.TakeoverStatusSuccess, "") {
		return
	}
	registerCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	binding := repository.TakeoverItemBinding(item)
	if len(binding.IgnoreFields) == 0 {
		binding.IgnoreFields = takeover.DefaultTakeoverUserIgnoreFields(target.Deployment)
	}
	registered, err := s.takeoverRepo.RegisterApplication(registerCtx, item.ID, binding, item.ArgoUID, item.ArgoURL)
	if err != nil {
		if saveErr := s.takeoverRepo.SaveRegistrationError(registerCtx, item.ID, err.Error()); saveErr != nil {
			logger.L.Error("保存补登记原因失败", zap.String("item_id", item.ID), zap.Error(saveErr))
		}
		return
	}
	item.ApplicationID = registered.ID
	s.notifyTakeoverChanged(registered.ID, item.EnvironmentID)
}

// envNameByID 解析环境名；失败如实上抛，禁止降级 "env" 生成错误 ArgoCD 应用名并落库
func (s *TakeoverService) envNameByID(ctx context.Context, envID string) (string, error) {
	env, err := s.envRepo.FindByID(ctx, envID)
	if err != nil {
		return "", fmt.Errorf("解析环境名失败: %w", err)
	}
	return env.Name, nil
}

func (s *TakeoverService) templateWriterFor(repo *model.GitLabRepo, revision string) (*takeover.TemplateWriter, error) {
	projectID, err := gitlab.ParseProjectID(repo.URL)
	if err != nil {
		return nil, fmt.Errorf("模板仓地址非法: %w", err)
	}
	client := gitlab.NewClient(repo.URL, repo.Token, gitlab.WithRetries(1))
	writer := takeover.NewTemplateWriter(client, projectID, revision)
	if s.gitOpsLocker != nil {
		writer.SetLocker(s.gitOpsLocker, repo.URL)
	}
	return writer, nil
}

// GetTask 查询任务与明细。
// 读接口不再隐式写：stale syncing 明细恢复收敛到 leader 周期扫描
// RecoverStaleItemSync（多副本下非 leader 读也触发写的旧行为消除）
