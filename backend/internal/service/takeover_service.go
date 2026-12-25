package service

import (
	"context"
	"fmt"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1typed "k8s.io/client-go/kubernetes/typed/apps/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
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

	// gitOpsLocker GitOps 并发锁（可选装配，SetGitOpsLocker）：接管三件套写入
	// 与部署 patch 同仓库互斥；未装配时仅靠 last_commit_id 乐观锁兜底
	gitOpsLocker    gitops.Locker
	onDriftChanged  func(envID string)
	onStatusChanged func(appID, envID string)
}

// SetGitOpsLocker 装配 GitOps 并发锁（main 装配点，多副本必须 Redis 锁）
func (s *TakeoverService) SetGitOpsLocker(l gitops.Locker) { s.gitOpsLocker = l }

// SetOnDriftChanged 装配漂移缓存失效回调（接管登记或手动同步完成时立即刷新仪表盘漂移统计）
func (s *TakeoverService) SetOnDriftChanged(f func(envID string)) { s.onDriftChanged = f }

// SetOnStatusChanged 装配应用×环境状态缓存失效回调
func (s *TakeoverService) SetOnStatusChanged(f func(appID, envID string)) { s.onStatusChanged = f }

func (s *TakeoverService) notifyTakeoverChanged(appID, envID string) {
	if s.onStatusChanged != nil && appID != "" && envID != "" {
		s.onStatusChanged(appID, envID)
	}
	if s.onDriftChanged != nil && envID != "" {
		s.onDriftChanged(envID)
	}
}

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
