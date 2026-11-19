package takeover

import (
	"context"
	"errors"
	"fmt"

	"github.com/unideploy/unideploy/internal/argocd"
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

// ArgoAppConfig 接管 Application 配置（单 source 形态，与平台 GitOps 应用一致）
type ArgoAppConfig struct {
	// Name Application 名（平台规则 <app_name>-<env_name>，由调用方用 ArgoCDApplicationName 构造）
	// Project ArgoCD AppProject 名：平台与接管应用统一按环境名派生（环境 dev → project dev）
	Name    string
	Project string
	// Namespace ArgoCD Application 自身所在命名空间（通常 argocd）
	SystemNamespace string
	// DestinationNamespace 工作负载目标命名空间
	DestinationNamespace string
	RepoURL              string
	Branch               string
	TemplateName         string
	// AppName 源 Deployment 名（审计标签 + helm releaseName）
	AppName string
	// ValuesPath 应用 values 在模板仓中的路径（apps/<env>/<app>/values.yaml）
	ValuesPath string
}

// RenderTakeoverApplication 渲染接管 Application manifest（确定性：同配置同输出）。
// 复用平台模板 argocd.RenderApplicationMap：单 source + 相对路径 valueFiles，
// 与平台 GitOps 应用仅差两点（接管瞬间不得突变工作负载）——syncPolicy.automated
// 关闭、不带 image.tag 参数；接管标签在渲染结果上追加
func RenderTakeoverApplication(cfg ArgoAppConfig) (map[string]any, error) {
	if cfg.Project == "" {
		return nil, fmt.Errorf("Application 的 project 不能为空（按环境名派生）")
	}
	manifest, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
		Name:                 cfg.Name,
		Project:              cfg.Project,
		SystemNamespace:      cfg.SystemNamespace,
		RepoURL:              cfg.RepoURL,
		TargetRevision:       cfg.Branch,
		Path:                 "templates/" + cfg.TemplateName,
		// valueFiles 相对 chart path（templates/<tpl>，两层）解析，../../ 回到仓库根，
		// 与 values 所在目录深度无关
		ValuesFiles:          []string{"../../" + cfg.ValuesPath},
		ReleaseName:          cfg.AppName,
		UseValuesReplicas:    true,
		DestinationServer:    "https://kubernetes.default.svc",
		DestinationNamespace: cfg.DestinationNamespace,
		Takeover:             true,
	})
	if err != nil {
		return nil, err
	}
	meta, _ := manifest["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		meta["labels"] = labels
	}
	labels[LabelManagedBy] = LabelManagedByValue
	labels[LabelTakeover] = "true"
	labels[LabelSourceDeployment] = cfg.AppName
	return manifest, nil
}

// ArgoAppManager 接管所需 ArgoCD 能力抽象（argocd.Client 适配，测试用替身）
type ArgoAppManager interface {
	// Has Application 是否存在（project 用于 ArgoCD 项目级存在性判定）
	Has(ctx context.Context, name string, project string) (bool, error)
	// Create 创建 Application（并发竞态下已存在时由底层报冲突，Ensure 侧按续管处理）
	Create(ctx context.Context, manifest map[string]any) error
	// Delete 删除 Application（不存在不报错）
	Delete(ctx context.Context, name string) error
}

// EnsureTakeoverApplication 只创建 Application，不触发 Sync，也不开启 automated。
// ArgoCD 会自行比较 Git 与集群资源；比较结果不代表执行过同步。
func EnsureTakeoverApplication(ctx context.Context, mgr ArgoAppManager, cfg ArgoAppConfig) error {
	if cfg.Name == "" || cfg.Project == "" || cfg.RepoURL == "" || cfg.TemplateName == "" {
		return fmt.Errorf("Application 配置不完整")
	}
	exists, err := mgr.Has(ctx, cfg.Name, cfg.Project)
	if err != nil {
		return fmt.Errorf("查询 Application 失败: %w", err)
	}
	if exists {
		return fmt.Errorf("%w: %s", ErrArgoAppExists, cfg.Name)
	}
	// 接管形态渲染恒定关闭 auto-sync、不注入 image.tag（Takeover 开关）
	manifest, err := RenderTakeoverApplication(cfg)
	if err != nil {
		return err
	}
	if err := mgr.Create(ctx, manifest); err != nil {
		return fmt.Errorf("创建 Application 失败: %w", err)
	}
	return nil
}

// RollbackTakeoverApplication 回滚单个应用的 ArgoCD Application。
// 不经 project 过滤的存在性预检：存量应用可能挂在旧项目（zh）下，按环境名查询
// 会误判不存在造成残留；Delete 对不存在的应用幂等（适配层 404 → nil），直接删除
func RollbackTakeoverApplication(ctx context.Context, mgr ArgoAppManager, appName string) error {
	return mgr.Delete(ctx, appName)
}
