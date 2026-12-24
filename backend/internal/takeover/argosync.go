package takeover

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"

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
	LabelTakeoverItem     = "unideploy.io/takeover-item"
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
	ItemID     string
	// IgnoreDifferences ArgoCD 差异免管规则（如 checksum/* 注解），空值不渲染
	IgnoreDifferences []map[string]any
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
		Name:            cfg.Name,
		Project:         cfg.Project,
		SystemNamespace: cfg.SystemNamespace,
		RepoURL:         cfg.RepoURL,
		TargetRevision:  cfg.Branch,
		Path:            "templates/" + cfg.TemplateName,
		// valueFiles 相对 chart path（templates/<tpl>，两层）解析，../../ 回到仓库根，
		// 与 values 所在目录深度无关
		ValuesFiles:          []string{"../../" + cfg.ValuesPath},
		ReleaseName:          cfg.AppName,
		UseValuesReplicas:    true,
		DestinationServer:    "https://kubernetes.default.svc",
		DestinationNamespace: cfg.DestinationNamespace,
		Takeover:             true,
		IgnoreDifferences:    cfg.IgnoreDifferences,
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
	if cfg.ItemID != "" {
		labels[LabelTakeoverItem] = cfg.ItemID
	}
	return manifest, nil
}

// ChecksumIgnoreDifferences 对现网 pod 模板上的 checksum/* 注解生成 ArgoCD 差异免管：
// 反推模板无法复现原 chart 的内容哈希注解（随 ConfigMap 变化），快照渲染必漂移。
// jsonPointer 逐键精确免管（/ 转义为 ~1）；键集合取自接管时刻现网快照，
// 注册后新出现的 checksum 键不在免管范围（seed 模板本就不产生该类注解）
func ChecksumIgnoreDifferences(d *appsv1.Deployment) []map[string]any {
	if d == nil {
		return nil
	}
	var pointers []string
	for k := range d.Spec.Template.Annotations {
		if strings.HasPrefix(k, "checksum/") {
			pointers = append(pointers, "/spec/template/metadata/annotations/"+strings.ReplaceAll(k, "/", "~1"))
		}
	}
	if len(pointers) == 0 {
		return nil
	}
	sort.Strings(pointers)
	return []map[string]any{{
		"group":        "apps",
		"kind":         "Deployment",
		"jsonPointers": pointers,
	}}
}

// DefaultTakeoverUserIgnoreFields 提取现网 live Deployment 中预览校验已剥离但 ArgoCD 默认会报漂移的
// 用户可见免管指针（不含 checksum/*，供落库到 TakeoverBinding.IgnoreFields 与 ArgoCD 对齐）：
//   - Rancher 2.x 写入的 spec.template.metadata.namespace 与 cattle.io/* 注解
//   - kubectl rollout restart 写入的 kubectl.kubernetes.io/restartedAt 注解
func DefaultTakeoverUserIgnoreFields(d *appsv1.Deployment) []string {
	if d == nil {
		return nil
	}
	seen := map[string]struct{}{}
	add := func(ptr string) {
		seen[ptr] = struct{}{}
	}
	if strings.TrimSpace(d.Spec.Template.Namespace) != "" {
		add("/spec/template/metadata/namespace")
	}
	for k := range d.Spec.Template.Annotations {
		if strings.HasPrefix(k, "cattle.io/") || k == "kubectl.kubernetes.io/restartedAt" {
			add("/spec/template/metadata/annotations/" + strings.ReplaceAll(k, "/", "~1"))
		}
	}
	for k := range d.Annotations {
		if strings.HasPrefix(k, "cattle.io/") || k == "kubectl.kubernetes.io/restartedAt" {
			add("/metadata/annotations/" + strings.ReplaceAll(k, "/", "~1"))
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for ptr := range seen {
		out = append(out, ptr)
	}
	sort.Strings(out)
	return out
}

// DefaultTakeoverIgnoreDifferences 合并 checksum/* 与 Rancher/kubectl live-only 元数据免管规则：
// 对齐预览校验器（validate.go）与 ArgoCD 的漂移口径，确保「预览渲染一致 = 接管进 ArgoCD 后零假漂移」。
func DefaultTakeoverIgnoreDifferences(d *appsv1.Deployment) []map[string]any {
	if d == nil {
		return nil
	}
	seen := map[string]struct{}{}
	for k := range d.Spec.Template.Annotations {
		if strings.HasPrefix(k, "checksum/") {
			seen["/spec/template/metadata/annotations/"+strings.ReplaceAll(k, "/", "~1")] = struct{}{}
		}
	}
	for _, ptr := range DefaultTakeoverUserIgnoreFields(d) {
		seen[ptr] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	pointers := make([]string, 0, len(seen))
	for ptr := range seen {
		pointers = append(pointers, ptr)
	}
	sort.Strings(pointers)
	return []map[string]any{{
		"group":        "apps",
		"kind":         "Deployment",
		"jsonPointers": pointers,
	}}
}

// ArgoAppManager 接管所需 ArgoCD 能力抽象（argocd.Client 适配，测试用替身）
type ArgoAppManager interface {
	// Has Application 是否存在（project 用于 ArgoCD 项目级存在性判定）
	Has(ctx context.Context, name string, project string) (bool, error)
	Create(ctx context.Context, manifest map[string]any) error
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
