package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1typed "k8s.io/client-go/kubernetes/typed/apps/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
)

// TakeoverService 存量应用自动接管
type TakeoverService struct {
	envRepo        *repository.EnvironmentRepository
	gitlabRepoRepo *repository.GitLabRepoRepository
	takeoverRepo   *repository.TakeoverRepository
	// clientsets 按 env.ID 缓存的 K8s clientset（扫描/执行复用，kubeconfig 变更自动失效）
	clientsets *k8s.ClientsetCache
	// apps 平台应用表（接管占用校验；未装配时跳过标注，仅测试场景）
	apps *repository.ApplicationRepository
	// gitopsBindings 按环境 GitOps 绑定表（跨环境毕业的环境占用判定 + 自家产物识别）；
	// 未装配时回退 applications.gitops 主绑定，单环境老应用行为不变
	gitopsBindings *repository.ApplicationGitOpsBindingRepository

	// chartSource 惰性初始化的模板 chart 源（TTL 内复用，过期重建以拉取模板仓更新）
	chartMu       sync.Mutex
	chartSource   takeover.ChartSource
	chartRepoKey  string
	chartSourceAt time.Time

	// gitOpsLocker GitOps 并发锁（可选装配，SetGitOpsLocker）：接管三件套写入
	// 与部署 patch 同仓库互斥；未装配时仅靠 last_commit_id 乐观锁兜底
	gitOpsLocker gitops.Locker
}

// SetGitOpsLocker 装配 GitOps 并发锁（main 装配点，多副本必须 Redis 锁）
func (s *TakeoverService) SetGitOpsLocker(l gitops.Locker) { s.gitOpsLocker = l }

func NewTakeoverService(envRepo *repository.EnvironmentRepository, gitlabRepoRepo *repository.GitLabRepoRepository, takeoverRepo *repository.TakeoverRepository) *TakeoverService {
	return &TakeoverService{
		envRepo:        envRepo,
		gitlabRepoRepo: gitlabRepoRepo,
		takeoverRepo:   takeoverRepo,
		clientsets:     k8s.NewClientsetCache(),
	}
}

// SetApplicationRepository 装配平台应用表（接管占用校验依赖）
func (s *TakeoverService) SetApplicationRepository(r *repository.ApplicationRepository) { s.apps = r }

// SetGitOpsBindingRepository 装配按环境 GitOps 绑定仓储（main 装配点）
func (s *TakeoverService) SetGitOpsBindingRepository(r *repository.ApplicationGitOpsBindingRepository) {
	s.gitopsBindings = r
}

// loadBindings 批量加载同名应用的按环境绑定行，并返回环境集合（主绑定 + 绑定表行）与原始行。
// 环境集合用于扫描占用判定，原始行用于识别本平台已毕业的 ArgoCD 应用（自家产物）；
// 查询失败回退仅主绑定判定，不阻断扫描
func (s *TakeoverService) loadBindings(ctx context.Context, apps []model.Application) (map[string]map[string]struct{}, []model.ApplicationGitOpsBinding) {
	envSet := make(map[string]map[string]struct{}, len(apps))
	for i := range apps {
		envSet[apps[i].ID] = map[string]struct{}{}
		if apps[i].GitOps != nil && apps[i].GitOps.EnvironmentID != "" {
			envSet[apps[i].ID][apps[i].GitOps.EnvironmentID] = struct{}{}
		}
	}
	if s.gitopsBindings == nil || len(apps) == 0 {
		return envSet, nil
	}
	ids := make([]string, 0, len(apps))
	for id := range envSet {
		ids = append(ids, id)
	}
	rows, err := s.gitopsBindings.ListByAppIDs(ctx, ids)
	if err != nil {
		return envSet, nil
	}
	for i := range rows {
		r := &rows[i]
		if set, ok := envSet[r.ApplicationID]; ok {
			set[r.EnvironmentID] = struct{}{}
		}
	}
	return envSet, rows
}

// hasBindingEnv 辅助：判断应用在指定环境是否有绑定（主绑定或绑定表行）
func hasBindingEnv(bindingEnvs map[string]map[string]struct{}, appID, envID string) bool {
	if envID == "" {
		return false
	}
	set, ok := bindingEnvs[appID]
	if !ok {
		return false
	}
	_, ok = set[envID]
	return ok
}

// platformArgoAppNames 收集同名平台应用拥有的全部 ArgoCD 应用名（主绑定 + 绑定表行 + 接管绑定）。
// 显式登记的 argocd_application 优先；为空时按平台命名规则 <appName>-<envName>（全局裸绑定为 <appName>）兜底
func platformArgoAppNames(apps []model.Application, rows []model.ApplicationGitOpsBinding, envNames map[string]string) map[string]struct{} {
	owned := map[string]struct{}{}
	add := func(name string) {
		if name != "" {
			owned[name] = struct{}{}
		}
	}
	appByID := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		appByID[a.ID] = a
		if a.Takeover != nil {
			add(a.Takeover.ArgoCDApplication)
		}
		if a.GitOps != nil {
			if a.GitOps.ArgoCDApplication != "" {
				add(a.GitOps.ArgoCDApplication)
			} else if a.GitOps.EnvironmentID == "" {
				add(a.Name)
			} else if name := envNames[a.GitOps.EnvironmentID]; name != "" {
				add(a.Name + "-" + name)
			}
		}
	}
	for i := range rows {
		r := &rows[i]
		if r.ArgoCDApplication != "" {
			add(r.ArgoCDApplication)
			continue
		}
		app, ok := appByID[r.ApplicationID]
		if !ok {
			continue
		}
		if name := envNames[r.EnvironmentID]; name != "" {
			add(app.Name + "-" + name)
		}
	}
	return owned
}

// relaxAlreadyManagedForOwnArtifacts 阶段1②：扫描目标命中本平台已毕业绑定的 ArgoCD 应用时，
// 清除 already_managed 标记，使重新纳管无需手工删除 ArgoCD 应用 / 清痕。
// 本环境已管理（PlatformManaged）与他环境接管中（CrossEnvLocked）不放宽——硬门禁仍会拦截，
// 仅让可跨环境挂靠 / 自由项重新可选。命中口径与 scan.inArgoCD 一致：<name> 或 <name>-<scanEnvName>
func relaxAlreadyManagedForOwnArtifacts(items []takeover.ScannedDeployment, apps []model.Application, bindingEnvs map[string]map[string]struct{}, rows []model.ApplicationGitOpsBinding, envNames map[string]string, scanEnvID string) {
	if len(items) == 0 || len(apps) == 0 {
		return
	}
	owned := platformArgoAppNames(apps, rows, envNames)
	if len(owned) == 0 {
		return
	}
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	scanEnvName := envNames[scanEnvID]
	for i := range items {
		it := &items[i]
		if !it.AlreadyManaged {
			continue
		}
		app, ok := byName[it.Name]
		if !ok {
			continue
		}
		// 本环境已管理：保持 already_managed（rejectPlatformManaged 仍硬拦截）
		if (app.GitOps != nil && app.GitOps.EnvironmentID == scanEnvID) || hasBindingEnv(bindingEnvs, app.ID, scanEnvID) {
			continue
		}
		// 他环境接管中（进行中绑定全局唯一）：保持暂锁
		if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			continue
		}
		candidates := []string{it.Name}
		if scanEnvName != "" {
			candidates = append(candidates, it.Name+"-"+scanEnvName)
		}
		for _, c := range candidates {
			if _, hit := owned[c]; hit {
				items[i].AlreadyManaged = false
				break
			}
		}
	}
}

// chartCacheTTL 模板 chart 本地缓存有效期：模板仓内容修订无版本事件，
// 过期重建远端源以重新拉取 chart（配置变更/进程重启同样重建）
const chartCacheTTL = 5 * time.Minute

// chartSourceFor 返回模板 chart 源：purpose=template 的 GitLab 仓库（配置变更或缓存过期时重建）。
// 未配置模板仓时报错提示用户先配置。
func (s *TakeoverService) chartSourceFor(ctx context.Context) (takeover.ChartSource, error) {
	repo, err := s.gitlabRepoRepo.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		return nil, fmt.Errorf("未配置应用模板仓（purpose=template 的 GitLab 仓库），请先在系统中配置: %w", err)
	}
	return s.chartSourceForRepo(repo)
}

func (s *TakeoverService) chartSourceForRepo(repo *model.GitLabRepo) (takeover.ChartSource, error) {
	projectID, err := gitlab.ParseProjectID(repo.URL)
	if err != nil {
		return nil, fmt.Errorf("模板仓地址非法: %w", err)
	}
	key := repo.ID + "|" + repo.URL + "|" + repo.Token + "|" + repo.DefaultBranch
	s.chartMu.Lock()
	defer s.chartMu.Unlock()
	if s.chartSource != nil && s.chartRepoKey == key && time.Since(s.chartSourceAt) < chartCacheTTL {
		return s.chartSource, nil
	}
	if s.chartSource != nil {
		_ = s.chartSource.Close()
	}
	fetcher := &gitlabChartFetcher{
		client:    gitlab.NewClient(repo.URL, repo.Token),
		projectID: projectID,
		branch:    repo.DefaultBranch,
	}
	source, err := takeover.NewRemoteChartSource(fetcher)
	if err != nil {
		return nil, err
	}
	s.chartSource = source
	s.chartRepoKey = key
	s.chartSourceAt = time.Now()
	return source, nil
}

// deploymentLister 适配全命名空间 Deployment 列表能力（满足 takeover.DeploymentLister）
type deploymentLister struct {
	deployments appsv1typed.DeploymentInterface
}

func (l deploymentLister) List(ctx context.Context, opts metav1.ListOptions) (*appsv1.DeploymentList, error) {
	return l.deployments.List(ctx, opts)
}

// argocdAppNames 适配 ArgoCD 客户端：一次拉全量应用名集合（优于逐应用探测，避免大集群打爆 ArgoCD）
type argocdAppNames struct {
	client *argocd.Client
}

func (a argocdAppNames) ApplicationNames(ctx context.Context) (map[string]struct{}, error) {
	apps, err := a.client.ListApplications(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]struct{}, len(apps))
	for _, app := range apps {
		names[app.Name] = struct{}{}
	}
	return names, nil
}

// argoAppManager 适配 argocd.Client（满足 takeover.ArgoAppManager）
type argoAppManager struct {
	client *argocd.Client
}

func (a argoAppManager) Has(ctx context.Context, name string, project string) (bool, error) {
	return a.client.HasApplication(ctx, name, project)
}

func (a argoAppManager) Create(ctx context.Context, manifest map[string]any) error {
	return a.client.PostApplicationOnce(ctx, manifest)
}

// Scan 扫描指定环境的全部 Deployment 并标记接管状态
func (s *TakeoverService) Scan(ctx context.Context, envID string) ([]takeover.ScannedDeployment, error) {
	discovered, err := s.scan(ctx, envID)
	if err != nil {
		return nil, err
	}
	result := make([]takeover.ScannedDeployment, 0, len(discovered))
	for _, d := range discovered {
		result = append(result, d.Info)
	}
	if s.apps != nil && len(result) > 0 {
		names := make([]string, 0, len(result))
		for _, d := range result {
			names = append(names, d.Name)
		}
		if apps, err := s.apps.FindActiveByNames(ctx, names); err == nil && len(apps) > 0 {
			envNames := s.envNamesFor(ctx, apps)
			if _, ok := envNames[envID]; !ok {
				if env, e := s.envRepo.FindByID(ctx, envID); e == nil {
					envNames[envID] = env.Name
				}
			}
			bindingEnvs, bindingRows := s.loadBindings(ctx, apps)
			annotatePlatformManaged(result, apps, envNames, envID, bindingEnvs)
			relaxAlreadyManagedForOwnArtifacts(result, apps, bindingEnvs, bindingRows, envNames, envID)
		} else if err != nil {
			logger.L.Warn("接管占用标注查询失败，按未占用处理", zap.Error(err))
		}
	}
	return result, nil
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
	scanner := takeover.NewScanner(lister, argocdAppNames{client: argo}, env.Name)
	discovered, err := scanner.Scan(ctx)
	if err != nil {
		return nil, fmt.Errorf("扫描 Deployment 失败: %w", err)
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
		return nil, fmt.Errorf("接管后请在任务详情中手动确认同步，不支持自动同步")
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
			if task, err := s.takeoverRepo.FindTaskByID(persistCtx, taskID); err == nil && task.Status == model.TakeoverStatusRunning {
				now := time.Now()
				task.Status = model.TakeoverStatusFailed
				task.FinishedAt = &now
				if err := s.takeoverRepo.SaveTask(persistCtx, task); err != nil {
					logger.L.Error("接管任务收尾更新失败", zap.String("task_id", taskID), zap.Error(err))
				}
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
		discovered, err = s.scan(ctx, envID)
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
	files, err := takeover.GenerateFiles(target, env.Name, operator, time.Now())
	if err != nil {
		finish(model.TakeoverStatusFailed, "反推失败: "+err.Error())
		return
	}

	if options.CreateMR || options.AutoSync {
		finish(model.TakeoverStatusFailed, "存量任务的自动同步或 MR 模式已停用，请重新发起接管")
		return
	}
	repo, err := s.gitlabRepoRepo.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		finish(model.TakeoverStatusFailed, "读取模板仓失败: "+err.Error())
		return
	}
	if item.RepoURL != "" && (item.RepoURL != repo.URL || item.Revision != repo.DefaultBranch || item.ArgoURL != takeoverArgoURL(env.ArgoCDURL) || item.ArgoProject != env.Name) {
		finish(model.TakeoverStatusFailed, "原接管来源已变化，请先核对残留资源")
		return
	}
	chartSource, err := s.chartSourceForRepo(repo)
	if err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	validation, err := s.validateItem(ctx, chartSource, target)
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

	writer, err := s.templateWriterFor(repo, repo.DefaultBranch)
	if err != nil {
		finish(model.TakeoverStatusFailed, err.Error())
		return
	}
	item.EnvironmentID, item.ArgoProject, item.ArgoURL = env.ID, env.Name, takeoverArgoURL(env.ArgoCDURL)
	item.ArgoCDAppName = ArgoCDApplicationName(item.AppName, env.Name)
	item.RepoURL, item.Revision, item.ChartPath, item.ValuesPath = repo.URL, repo.DefaultBranch, "templates/"+item.Template, files.ValuesPath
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
			AppName: item.AppName, Namespace: item.Namespace, Files: takeover.FilesFromTakeoverFiles(files),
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
		}
		if err := s.takeoverRepo.SaveExecutionItem(ctx, item, model.TakeoverStatusRunning); err != nil {
			finish(model.TakeoverStatusFailed, "保存模板仓写入结果失败: "+err.Error())
			return
		}
		createErr := takeover.EnsureTakeoverApplication(ctx, mgr, takeover.ArgoAppConfig{
			Name: item.ArgoCDAppName, Project: item.ArgoProject, SystemNamespace: "argocd",
			DestinationNamespace: item.Namespace, RepoURL: item.RepoURL, Branch: item.Revision,
			TemplateName: item.Template, AppName: item.AppName, ValuesPath: item.ValuesPath, ItemID: item.ID,
			IgnoreDifferences: takeover.ChecksumIgnoreDifferences(target.Deployment),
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
	registered, err := s.takeoverRepo.RegisterApplication(registerCtx, item.ID, binding, item.ArgoUID, item.ArgoURL)
	if err != nil {
		if saveErr := s.takeoverRepo.SaveRegistrationError(registerCtx, item.ID, err.Error()); saveErr != nil {
			logger.L.Error("保存补登记原因失败", zap.String("item_id", item.ID), zap.Error(saveErr))
		}
		return
	}
	item.ApplicationID = registered.ID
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
func (s *TakeoverService) GetTask(ctx context.Context, taskID string) (*model.TakeoverTask, []model.TakeoverItem, error) {
	task, err := s.takeoverRepo.FindTaskByID(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	task.SyncStatus = takeoverTaskSyncStatus(items)
	return task, items, nil
}

// ListTasks 任务列表。
// 读接口不再隐式写：stale syncing 明细恢复收敛到 leader 周期扫描
// RecoverStaleItemSync（多副本下非 leader 读也触发写的旧行为消除）
func (s *TakeoverService) ListTasks(ctx context.Context, limit, offset int) ([]model.TakeoverTask, int64, error) {
	tasks, total, err := s.takeoverRepo.ListTasks(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]string, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].ID
	}
	rows, err := s.takeoverRepo.ItemSyncSummaries(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	grouped := map[string][]model.TakeoverItem{}
	for _, row := range rows {
		grouped[row.TaskID] = append(grouped[row.TaskID], model.TakeoverItem{Status: row.Status, SyncStatus: row.SyncStatus, GraduatedAt: row.GraduatedAt})
	}
	for i := range tasks {
		tasks[i].SyncStatus = takeoverTaskSyncStatus(grouped[tasks[i].ID])
	}
	return tasks, total, nil
}

func takeoverTaskSyncStatus(items []model.TakeoverItem) string {
	var successes, waiting, syncing, synced int
	for _, item := range items {
		if item.Status != model.TakeoverStatusSuccess || item.GraduatedAt != nil {
			continue
		}
		successes++
		switch item.SyncStatus {
		case model.TakeoverSyncUnknown:
			return model.TakeoverSyncUnknown
		case model.TakeoverSyncPending, model.TakeoverSyncFailed:
			waiting++
		case model.TakeoverSyncRunning:
			syncing++
		case model.TakeoverSyncDone:
			synced++
		}
	}
	if syncing > 0 {
		return model.TakeoverSyncRunning
	}
	if waiting > 0 {
		return model.TakeoverSyncPending
	}
	if successes > 0 && successes == synced {
		return model.TakeoverSyncDone
	}
	return ""
}

// retryableItems 筛选可重试明细：failed 恒可重试；overwrite 冲突的 skipped 仅在显式开关下纳入
func retryableItems(items []model.TakeoverItem, includeOverwriteSkipped bool) []model.TakeoverItem {
	out := make([]model.TakeoverItem, 0)
	for _, it := range items {
		if it.ApplicationID != "" || it.GraduatedAt != nil || it.CleanupTarget != nil {
			continue
		}
		if it.Status == model.TakeoverStatusFailed {
			out = append(out, it)
			continue
		}
		if includeOverwriteSkipped && it.Status == model.TakeoverStatusSkipped &&
			strings.HasPrefix(it.Error, takeover.ErrFileConflict.Error()) {
			out = append(out, it)
		}
	}
	return out
}

// RetryTask 重试任务中可重试的项（failed 恒可重试；overwrite 冲突的 skipped 需显式开关）。
// 重置后后台重跑完整流水线；重试次数上限 MaxTakeoverRetry，Completed 以现有成功数为基数累计。
// 重试等同重新执行接管写入，生产/需审批环境与 Execute 同口径仅 admin/ops 可操作。
func (s *TakeoverService) RetryTask(ctx context.Context, taskID, operator, role string, includeOverwriteSkipped bool, extraRoles ...string) (*model.TakeoverTask, error) {
	task, err := s.takeoverRepo.FindTaskByID(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Status != model.TakeoverStatusSuccess && task.Status != model.TakeoverStatusFailed {
		return nil, errx.Conflict("任务尚未结束，无法重试")
	}
	if task.RetryCount >= model.MaxTakeoverRetry {
		return nil, errx.Conflict(fmt.Sprintf("已重试 %d 次，请核对环境后重新发起接管", model.MaxTakeoverRetry))
	}
	env, err := s.envRepo.FindByID(ctx, task.EnvID)
	if err != nil {
		return nil, err
	}
	if !takeoverRoleAllowed(env, role, extraRoles...) {
		return nil, errx.Forbidden("生产/需审批环境的存量接管仅 admin/ops 可执行；developer 可使用预览确认影响面")
	}
	items, err := s.takeoverRepo.ListItemsByTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	retryItems := retryableItems(items, includeOverwriteSkipped)
	if len(retryItems) == 0 {
		if includeOverwriteSkipped {
			return nil, errx.Validation("无可重试项，无需重试")
		}
		return nil, errx.Validation("任务无失败项，无需重试")
	}
	opts := task.Options
	opts.Overwrite = opts.Overwrite || includeOverwriteSkipped
	task.Status = model.TakeoverStatusRunning
	task.FinishedAt = nil
	task.RetryCount++
	if err := s.takeoverRepo.PrepareTaskRetry(ctx, task, retryItems); err != nil {
		return nil, err
	}
	for i := range retryItems {
		retryItems[i].Status = model.TakeoverStatusPending
		retryItems[i].Error = ""
		retryItems[i].FinishedAt = nil
	}
	// 计数基数：非重试项中已成功的数量，避免重试后 Completed 归零
	base := 0
	retryIDs := make(map[string]bool, len(retryItems))
	for _, it := range retryItems {
		retryIDs[it.ID] = true
	}
	for _, it := range items {
		if !retryIDs[it.ID] && (it.Status == model.TakeoverStatusSuccess || it.ApplicationID != "") {
			base++
		}
	}
	go s.runItems(runSpec{task: task, items: retryItems, operator: operator, baseCompleted: base, options: opts, discovered: nil})
	return task, nil
}

// runSpec 一次接管执行的运行参数(items 内含待执行明细;discovered 为预扫结果,nil 则进入时扫描一次)
type runSpec struct {
	task          *model.TakeoverTask
	items         []model.TakeoverItem
	operator      string
	baseCompleted int
	options       model.TakeoverTaskOptions
	discovered    []takeover.DiscoveredDeployment
}

// runItems 后台执行给定明细并维护任务计数与终态；completed 以 baseCompleted 为基数累计
func (s *TakeoverService) runItems(spec runSpec) {
	task, items, operator, options := spec.task, spec.items, spec.operator, spec.options
	// panic 兜底：运行中明细与任务置 failed，不留悬挂 running（重试入口 go s.runItems 同样覆盖）
	defer func() {
		if r := recover(); r != nil {
			logger.L.Error("接管执行 goroutine panic", zap.String("task_id", task.ID), zap.Any("panic", r), zap.Stack("stack"))
			persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer persistCancel()
			now := time.Now()
			for i := range items {
				item := &items[i]
				if item.Status != model.TakeoverStatusRunning {
					continue
				}
				item.Status = model.TakeoverStatusFailed
				item.Error = fmt.Sprintf("接管执行异常终止: %v", r)
				item.FinishedAt = &now
				if err := s.takeoverRepo.SaveExecutionItem(persistCtx, item, model.TakeoverStatusRunning); err != nil {
					logger.L.Error("接管明细收尾更新失败", zap.String("item_id", item.ID), zap.Error(err))
				}
			}
			task.Status = model.TakeoverStatusFailed
			task.FinishedAt = &now
			if err := s.takeoverRepo.SaveTask(persistCtx, task); err != nil {
				logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), takeoverRunTimeout)
	defer cancel()

	if spec.discovered == nil {
		var err error
		spec.discovered, err = s.scan(ctx, task.EnvID)
		if err != nil {
			persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer persistCancel()
			now := time.Now()
			for i := range items {
				item := &items[i]
				item.Status = model.TakeoverStatusFailed
				item.Error = "扫描失败: " + err.Error()
				item.FinishedAt = &now
				if err := s.takeoverRepo.SaveExecutionItem(persistCtx, item, model.TakeoverStatusPending); err != nil {
					logger.L.Error("接管明细收尾更新失败", zap.String("item_id", item.ID), zap.Error(err))
				}
			}
			task.Status = model.TakeoverStatusFailed
			task.Failed = len(items)
			task.FinishedAt = &now
			if err := s.takeoverRepo.SaveTask(persistCtx, task); err != nil {
				logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
			}
			return
		}
	}

	completed, failed := spec.baseCompleted, 0
	for i := range items {
		item := &items[i]
		s.executeItem(ctx, item, task.EnvID, operator, options, spec.discovered)
		switch item.Status {
		case model.TakeoverStatusSuccess:
			completed++
		case model.TakeoverStatusFailed:
			failed++
		}
		task.Completed = completed
		task.Failed = failed
		_ = s.takeoverRepo.SaveTask(ctx, task)
	}
	if failed > 0 {
		task.Status = model.TakeoverStatusFailed
	} else {
		task.Status = model.TakeoverStatusSuccess
	}
	now := time.Now()
	task.FinishedAt = &now
	if err := s.takeoverRepo.SaveTask(ctx, task); err != nil {
		logger.L.Error("接管任务收尾更新失败", zap.String("task_id", task.ID), zap.Error(err))
	}
}

func rollbackTaskStatus(rollbackFailed int) string {
	if rollbackFailed > 0 {
		return model.TakeoverStatusFailed
	}
	return model.TakeoverStatusSuccess
}

// Preview 预览反推结果：生成三个文件内容并渲染验证一致性，不写入任何系统。
// operator 为当前操作人（写入 meta.yaml 审计字段）
func (s *TakeoverService) Preview(ctx context.Context, envID string, appNames []string, operator string) ([]takeover.PreviewItem, error) {
	discovered, err := s.scan(ctx, envID)
	if err != nil {
		return nil, err
	}
	chartSource, err := s.chartSourceFor(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := resolveTakeoverTargets(discovered, appNames)
	if err != nil {
		return nil, err
	}
	if err := s.rejectPlatformOccupied(ctx, envID, selected); err != nil {
		return nil, err
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	envName, err := s.envNameByID(ctx, envID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	previews := make([]takeover.PreviewItem, 0, appNamesCount(appNames))
	for i := range selected {
		d := &selected[i]
		files, err := takeover.GenerateFiles(d, envName, operator, now)
		if err != nil {
			return nil, fmt.Errorf("反推 %s/%s 失败: %w", d.Info.Namespace, d.Info.Name, err)
		}
		item := takeover.PreviewItem{
			App:        d.Info.Name,
			Namespace:  d.Info.Namespace,
			Template:   d.Info.MatchedTemplate,
			Confidence: d.Info.Confidence,
			ChartYAML:  files.ChartYAML,
			ValuesYAML: files.ValuesYAML,
			MetaYAML:   files.MetaYAML,
		}
		validation, err := s.validateItem(ctx, chartSource, d)
		if err != nil {
			return nil, fmt.Errorf("渲染验证 %s/%s 失败: %w", d.Info.Namespace, d.Info.Name, err)
		}
		item.RenderConsistent = &validation.Consistent
		item.Severity = validation.Severity
		item.Diff = validation.Diff
		item.DiffDetails = validation.Details
		previews = append(previews, item)
	}
	// 请求了不存在的 Deployment 时给出明确错误，避免静默少预览
	if err := ensureRequestedResolved(selected, appNames); err != nil {
		return nil, err
	}
	return previews, nil
}

// validateItem 渲染通用模板 + 反推 values，与现有 Deployment 对比
func (s *TakeoverService) validateItem(ctx context.Context, chartSource takeover.ChartSource, d *takeover.DiscoveredDeployment) (*takeover.ValidationResult, error) {
	chartDir, err := chartSource.ChartDir(ctx, d.Info.MatchedTemplate)
	if err != nil {
		return nil, err
	}
	values, err := takeover.ReverseDeployment(d.Deployment)
	if err != nil {
		return nil, err
	}
	valuesMap, err := takeover.ValuesToMap(values)
	if err != nil {
		return nil, err
	}
	rendered, err := takeover.RenderChart(chartDir, valuesMap, d.Info.Name, d.Info.Namespace)
	if err != nil {
		return nil, err
	}
	renderedDeployment, err := takeover.ExtractRenderedDeployment(rendered, d.Info.Name)
	if err != nil {
		return nil, err
	}
	// 与 live 同一 typed 表达（Quantity 规范化等），避免等价量值（0.1 vs 100m）误判 major
	renderedDeployment, err = takeover.NormalizeDeploymentTyped(renderedDeployment)
	if err != nil {
		return nil, err
	}
	existingMap, err := takeover.DeploymentToMap(d.Deployment)
	if err != nil {
		return nil, err
	}
	return takeover.ValidateRendering(existingMap, renderedDeployment), nil
}

func appNamesCount(names []string) int { return len(names) }

// gitlabChartFetcher GitLab 模板仓拉取适配器（满足 takeover.ChartFetcher）
type gitlabChartFetcher struct {
	client    *gitlab.Client
	projectID string
	branch    string
}

func (f *gitlabChartFetcher) chartRoot(templateName string) string {
	return path.Join("templates", templateName)
}

func (f *gitlabChartFetcher) ListFiles(ctx context.Context, templateName string) ([]string, error) {
	tree, err := f.client.GetTree(ctx, f.projectID, f.chartRoot(templateName), f.branch, true)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(tree))
	prefix := f.chartRoot(templateName) + "/"
	for _, node := range tree {
		if node.Type != "blob" {
			continue
		}
		rel := strings.TrimPrefix(node.Path, prefix)
		if rel == "" || strings.Contains(rel, "..") {
			continue
		}
		files = append(files, rel)
	}
	return files, nil
}

func (f *gitlabChartFetcher) Download(ctx context.Context, templateName, relPath string) ([]byte, error) {
	fullPath := path.Join(f.chartRoot(templateName), relPath)
	file, err := f.client.GetFile(ctx, f.projectID, fullPath, f.branch)
	if err != nil {
		return nil, err
	}
	content, err := file.DecodedContent()
	if err != nil {
		return nil, err
	}
	return []byte(content), nil
}

// Requests use namespace/name. Legacy names remain accepted only when unique.
// ensureRequestedResolved 校验每个请求 key 都解析到了扫描结果（兜底防静默少预览）。
// 匹配规则与 resolveTakeoverTargets 一致（纯名或 namespace/name）：严格按纯名相等
// 会把带前缀的合法请求误报为「不存在」（页面以 ns/name 传参时必现 500）
func ensureRequestedResolved(selected []takeover.DiscoveredDeployment, requested []string) error {
	for _, key := range requested {
		found := false
		for i := range selected {
			if key == selected[i].Info.Name ||
				key == selected[i].Info.Namespace+"/"+selected[i].Info.Name {
				found = true
				break
			}
		}
		if !found {
			return errx.Validation(fmt.Sprintf("Deployment %s 不存在", key))
		}
	}
	return nil
}

func resolveTakeoverTargets(all []takeover.DiscoveredDeployment, requested []string) ([]takeover.DiscoveredDeployment, error) {
	if len(requested) == 0 {
		return nil, errx.Validation("请选择 Deployment")
	}
	out := make([]takeover.DiscoveredDeployment, 0, len(requested))
	seen := map[string]bool{}
	for _, key := range requested {
		var matches []takeover.DiscoveredDeployment
		for _, d := range all {
			if key == d.Info.Namespace+"/"+d.Info.Name || (!strings.Contains(key, "/") && key == d.Info.Name) {
				matches = append(matches, d)
			}
		}
		if len(matches) != 1 {
			return nil, errx.Validation(fmt.Sprintf("Deployment %s 不存在或名称不唯一，请使用命名空间/名称", key))
		}
		d := matches[0]
		canonical := d.Info.Namespace + "/" + d.Info.Name
		if seen[canonical] {
			return nil, errx.Validation("重复选择 Deployment " + canonical)
		}
		seen[canonical] = true
		out = append(out, d)
	}
	return out, nil
}

// annotatePlatformManaged 用平台应用记录标注扫描结果。
// 占用判定按「同名且同环境」：同名应用仅在管理当前扫描环境时视为占用（PlatformManaged）；
// 其他环境同名按跨环境接管语义标注——接管中暂锁（PlatformCrossEnvLocked，进行中绑定
// 全局唯一）或可挂靠为新增环境（PlatformCrossEnvAvailable，已毕业/历史回滚）。
// bindingEnvs 传入绑定表登记的环境集合（主绑定 + 按环境绑定行），跨环境毕业的环境
// 在此集合内时同样视为已管理（避免被误标为可挂靠新增环境）
func annotatePlatformManaged(items []takeover.ScannedDeployment, apps []model.Application, envNames map[string]string, scanEnvID string, bindingEnvs map[string]map[string]struct{}) {
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	for i := range items {
		app, ok := byName[items[i].Name]
		if !ok {
			continue
		}
		switch {
		case app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered && app.Takeover.EnvironmentID == scanEnvID:
			items[i].PlatformManaged = true
			items[i].PlatformBindingStatus = model.TakeoverBindingStatusRegistered
			items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
		case (app.GitOps != nil && app.GitOps.EnvironmentID == scanEnvID) || hasBindingEnv(bindingEnvs, app.ID, scanEnvID):
			items[i].PlatformManaged = true
			items[i].PlatformManagedEnv = envNames[scanEnvID]
		case app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered:
			items[i].PlatformManaged = true
			items[i].PlatformBindingStatus = model.TakeoverBindingStatusRegistered
			items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
			items[i].PlatformCrossEnvLocked = true
		default:
			if app.GitOps == nil && app.Takeover == nil {
				// 普通应用且无任何绑定：无法确认同名 Deployment 归属环境，保守占用（原行为）
				items[i].PlatformManaged = true
				continue
			}
			if app.Takeover != nil && app.Takeover.EnvironmentID == scanEnvID {
				// 本环境历史接管记录（已回滚）→ 占用
				items[i].PlatformManaged = true
				items[i].PlatformBindingStatus = model.TakeoverBindingStatusRolledBack
				continue
			}
			// 其他环境已毕业或存在历史回滚记录 → 可接管为新增环境
			items[i].PlatformCrossEnvAvailable = true
			if app.GitOps != nil {
				items[i].PlatformManagedEnv = envNames[app.GitOps.EnvironmentID]
			} else {
				items[i].PlatformBindingStatus = model.TakeoverBindingStatusRolledBack
				items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
			}
		}
	}
}

// rejectPlatformManaged 预览/执行前置校验：仅拦截占用与暂锁场景，跨环境可挂靠放行。
// 占用=同名应用管理当前扫描环境（主绑定或绑定表登记行）；暂锁=他环境接管中（进行中绑定全局唯一）。
// 文案按绑定状态判定，不用 PlatformManagedEnv 空串判据（环境缺失的 registered 会误判）
func rejectPlatformManaged(items []takeover.ScannedDeployment, apps []model.Application, scanEnvID string, envNames map[string]string, bindingEnvs map[string]map[string]struct{}) error {
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	envName := func(envID string) string {
		if name := envNames[envID]; name != "" {
			return name
		}
		return envID
	}
	for _, d := range items {
		app, ok := byName[d.Name]
		if !ok {
			continue
		}
		if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered && app.Takeover.EnvironmentID == scanEnvID {
			if d.PlatformManagedEnv != "" {
				return errx.Conflict(fmt.Sprintf("%s 已被本平台接管（环境 %s），不能重复接管", d.Name, d.PlatformManagedEnv))
			}
			return errx.Conflict(fmt.Sprintf("%s 已被本平台接管，不能重复接管", d.Name))
		}
		if (app.GitOps != nil && app.GitOps.EnvironmentID == scanEnvID) || hasBindingEnv(bindingEnvs, app.ID, scanEnvID) {
			return errx.Conflict(fmt.Sprintf("%s 已被本平台应用管理（环境 %s），不能重复接管", d.Name, envName(scanEnvID)))
		}
		if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			return errx.Conflict(fmt.Sprintf("%s 正在其他环境接管中（环境 %s），待其毕业或回滚后才能接管本环境", d.Name, envName(app.Takeover.EnvironmentID)))
		}
		if app.Takeover != nil && app.Takeover.EnvironmentID == scanEnvID {
			return errx.Conflict(fmt.Sprintf("%s 存在本环境历史接管记录（已回滚），请先在应用管理删除该应用后重试", d.Name))
		}
		if app.GitOps == nil && app.Takeover == nil {
			return errx.Conflict(fmt.Sprintf("%s 已被本平台普通应用占用，请先在应用管理处理同名应用后重试", d.Name))
		}
		// 其余情况：他环境已毕业 / 他环境历史回滚 → 跨环境挂靠放行
	}
	return nil
}

// rejectPlatformOccupied 执行/预览前按选中项查询平台占用（按扫描环境维度判定）
func (s *TakeoverService) rejectPlatformOccupied(ctx context.Context, envID string, selected []takeover.DiscoveredDeployment) error {
	if s.apps == nil || len(selected) == 0 {
		return nil
	}
	names := make([]string, 0, len(selected))
	for _, d := range selected {
		names = append(names, d.Info.Name)
	}
	apps, err := s.apps.FindActiveByNames(ctx, names)
	if err != nil {
		return err
	}
	infos := make([]takeover.ScannedDeployment, 0, len(selected))
	for _, d := range selected {
		infos = append(infos, d.Info)
	}
	envNames := s.envNamesFor(ctx, apps)
	bindingEnvs, _ := s.loadBindings(ctx, apps)
	annotatePlatformManaged(infos, apps, envNames, envID, bindingEnvs)
	return rejectPlatformManaged(infos, apps, envID, envNames, bindingEnvs)
}

// envNamesFor 批量解析接管绑定与毕业绑定所在环境名（环境已删除/查询失败时不写入，保持空）
func (s *TakeoverService) envNamesFor(ctx context.Context, apps []model.Application) map[string]string {
	out := map[string]string{}
	resolve := func(envID string) {
		if envID == "" {
			return
		}
		if _, ok := out[envID]; ok {
			return
		}
		if env, err := s.envRepo.FindByID(ctx, envID); err == nil {
			out[envID] = env.Name
		}
	}
	for _, a := range apps {
		if a.Takeover != nil && a.Takeover.Status == model.TakeoverBindingStatusRegistered {
			resolve(a.Takeover.EnvironmentID)
		}
		if a.GitOps != nil {
			resolve(a.GitOps.EnvironmentID)
		}
	}
	return out
}
