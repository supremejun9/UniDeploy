package takeover

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrArgoAppExists ArgoCD Application 已存在（接管冲突，不覆盖）
var ErrArgoAppExists = errors.New("ArgoCD Application 已存在")

// 接管 Application 的平台标签
const (
	LabelManagedBy        = "app.kubernetes.io/managed-by"
	LabelManagedByValue   = "unideploy"
	LabelTakeover         = "unideploy.io/takeover"
	LabelSourceDeployment = "unideploy.io/source-deployment"
)

// ArgoAppConfig 接管 Application 配置（对齐任务书 3.6 多 source 形态）
type ArgoAppConfig struct {
	// Name Application 名（平台规则 <app_name>-<env_name>，由调用方用 ArgoCDApplicationName 构造）
	Name string
	// Namespace ArgoCD Application 自身所在命名空间（通常 argocd）
	SystemNamespace string
	// DestinationNamespace 工作负载目标命名空间
	DestinationNamespace string
	RepoURL              string
	Branch               string
	TemplateName         string
	// AppName 源 Deployment 名（审计标签）
	AppName string
	// ValuesPath 应用 values 在模板仓中的路径（apps/<app>/values.yaml）
	ValuesPath string
	// AutoSync 验证通过后是否开启 automated 同步（创建时始终关闭，防止接管瞬间 patch）
	AutoSync bool
}

// RenderTakeoverApplication 渲染接管 Application manifest（确定性：同配置同输出）
func RenderTakeoverApplication(cfg ArgoAppConfig) map[string]any {
	syncPolicy := map[string]any{
		"syncOptions": []any{"CreateNamespace=true"},
	}
	if cfg.AutoSync {
		syncPolicy["automated"] = map[string]any{
			"prune":    false,
			"selfHeal": false,
		}
	}
	return map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata": map[string]any{
			"name":      cfg.Name,
			"namespace": cfg.SystemNamespace,
			"labels": map[string]any{
				LabelManagedBy:        LabelManagedByValue,
				LabelTakeover:         "true",
				LabelSourceDeployment: cfg.AppName,
			},
		},
		"spec": map[string]any{
			"project": "default",
			"sources": []any{
				map[string]any{
					"repoURL":        cfg.RepoURL,
					"targetRevision": cfg.Branch,
					"path":           "templates/" + cfg.TemplateName,
					"helm": map[string]any{
						"valueFiles": []any{"$values/" + cfg.ValuesPath},
					},
				},
				map[string]any{
					"repoURL":        cfg.RepoURL,
					"targetRevision": cfg.Branch,
					"ref":            "values",
				},
			},
			"destination": map[string]any{
				"server":    "https://kubernetes.default.svc",
				"namespace": cfg.DestinationNamespace,
			},
			"syncPolicy": syncPolicy,
		},
	}
}

// ArgoAppManager 接管所需 ArgoCD 能力抽象（argocd.Client 适配，测试用替身）
type ArgoAppManager interface {
	// Has Application 是否存在
	Has(ctx context.Context, name string) (bool, error)
	// Create 创建 Application（已存在报 ErrArgoAppExists）
	Create(ctx context.Context, manifest map[string]any) error
	// Sync 触发一次手动同步
	Sync(ctx context.Context, name string) error
	// Status 返回 health/sync 状态
	Status(ctx context.Context, name string) (health, sync string, err error)
	// EnableAutoSync 开启 automated 同步（prune/selfHeal 保持 false）
	EnableAutoSync(ctx context.Context, name string) error
	// Delete 删除 Application（不存在不报错）
	Delete(ctx context.Context, name string) error
}

// ArgoSyncResult 首次同步结果
type ArgoSyncResult struct {
	// AutoSyncEnabled 验证通过后已开启 auto-sync
	AutoSyncEnabled bool
	// Health/Sync 终态（失败时保留供审计）
	Health string
	Sync   string
}

// EnsureTakeoverApplication 创建 Application → 首次 Sync → 验证通过后开启 auto-sync。
// 失败（Degraded/超时/冲突）时保留 Application 供人工排查。
func EnsureTakeoverApplication(ctx context.Context, mgr ArgoAppManager, cfg ArgoAppConfig, timeout, pollInterval time.Duration) (*ArgoSyncResult, error) {
	if cfg.Name == "" || cfg.RepoURL == "" || cfg.TemplateName == "" {
		return nil, fmt.Errorf("Application 配置不完整")
	}
	exists, err := mgr.Has(ctx, cfg.Name)
	if err != nil {
		return nil, fmt.Errorf("查询 Application 失败: %w", err)
	}
	if exists {
		return nil, fmt.Errorf("%w: %s", ErrArgoAppExists, cfg.Name)
	}
	// 创建态强制关闭 auto-sync（无论选项如何），防止接管瞬间 patch 现有工作负载
	createCfg := cfg
	createCfg.AutoSync = false
	if err := mgr.Create(ctx, RenderTakeoverApplication(createCfg)); err != nil {
		return nil, fmt.Errorf("创建 Application 失败: %w", err)
	}
	if err := mgr.Sync(ctx, cfg.Name); err != nil {
		return nil, fmt.Errorf("触发首次同步失败: %w", err)
	}

	deadline := time.Now().Add(timeout)
	for {
		health, syncStatus, err := mgr.Status(ctx, cfg.Name)
		if err != nil {
			return nil, fmt.Errorf("查询同步状态失败: %w", err)
		}
		// 首次 Sync 应为无操作（渲染验证已保证一致）：
		// Synced+Healthy 即通过；Degraded 即失败；其余（Progressing/OutOfSync 等）继续等待
		if syncStatus == "Synced" && health == "Healthy" {
			// 验证通过后才开启 auto-sync（按选项；prune/selfHeal 保持 false）
			if cfg.AutoSync {
				if err := mgr.EnableAutoSync(ctx, cfg.Name); err != nil {
					return &ArgoSyncResult{Health: health, Sync: syncStatus},
						fmt.Errorf("验证通过但开启 auto-sync 失败: %w", err)
				}
			}
			return &ArgoSyncResult{AutoSyncEnabled: cfg.AutoSync, Health: health, Sync: syncStatus}, nil
		}
		if health == "Degraded" {
			return &ArgoSyncResult{Health: health, Sync: syncStatus},
				fmt.Errorf("首次同步后状态 Degraded，Application 已保留供排查")
		}
		if time.Now().After(deadline) {
			return &ArgoSyncResult{Health: health, Sync: syncStatus},
				fmt.Errorf("首次同步超时（%s），Application 已保留供排查", timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// RollbackTakeoverApplication 回滚单个应用的 ArgoCD Application（不存在时静默跳过）
func RollbackTakeoverApplication(ctx context.Context, mgr ArgoAppManager, appName string) error {
	exists, err := mgr.Has(ctx, appName)
	if err != nil {
		return fmt.Errorf("查询 Application 失败: %w", err)
	}
	if !exists {
		return nil
	}
	return mgr.Delete(ctx, appName)
}
