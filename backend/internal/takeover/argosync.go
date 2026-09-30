package takeover

import (
	"context"
	"errors"
	"fmt"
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
	// AutoSync 仅供独立 manifest 渲染使用；接管创建流程始终强制关闭。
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
			"project": "zh",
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
	// Create 创建 Application（并发竞态下已存在时由底层报冲突，Ensure 侧按续管处理）
	Create(ctx context.Context, manifest map[string]any) error
	// Delete 删除 Application（不存在不报错）
	Delete(ctx context.Context, name string) error
}

// EnsureTakeoverApplication 只创建 Application，不触发 Sync，也不开启 automated。
// ArgoCD 会自行比较 Git 与集群资源；比较结果不代表执行过同步。
func EnsureTakeoverApplication(ctx context.Context, mgr ArgoAppManager, cfg ArgoAppConfig) error {
	if cfg.Name == "" || cfg.RepoURL == "" || cfg.TemplateName == "" {
		return fmt.Errorf("Application 配置不完整")
	}
	exists, err := mgr.Has(ctx, cfg.Name)
	if err != nil {
		return fmt.Errorf("查询 Application 失败: %w", err)
	}
	if exists {
		return fmt.Errorf("%w: %s", ErrArgoAppExists, cfg.Name)
	}
	// 创建态强制关闭 auto-sync（无论选项如何），防止接管瞬间 patch 现有工作负载
	createCfg := cfg
	createCfg.AutoSync = false
	if err := mgr.Create(ctx, RenderTakeoverApplication(createCfg)); err != nil {
		return fmt.Errorf("创建 Application 失败: %w", err)
	}
	return nil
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
