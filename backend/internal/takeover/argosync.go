package takeover

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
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

// ArgoAppConfig 存量导入 Application 配置（v2.0 Kustomize 目录形态）
type ArgoAppConfig struct {
	// Name Application 名（平台规则 <app_name>-<env_name>，由调用方用 kustomize.ArgoCDApplicationName 构造）
	Name    string
	Project string
	// SystemNamespace ArgoCD Application 自身所在命名空间（默认 argocd）
	SystemNamespace string
	// DestinationServer 目标 K8s API 地址（取 env.EffectiveArgoCDDestinationServer()，空默认 in-cluster）
	DestinationServer string
	// DestinationNamespace 工作负载目标命名空间
	DestinationNamespace string
	RepoURL              string
	Branch               string
	// KustomizePath 应用在 GitOps 仓中的目录路径（envs/<env>/<app>）
	KustomizePath string
	// AppName 平台应用名 / 源 Deployment 名
	AppName         string
	WorkloadName    string
	ApplicationID   string
	EnvironmentID   string
	EnvironmentName string
	ItemID          string
	// AutoSync / SelfHeal 默认 false（接管创建阶段保持观察态，或由原地收编显式传入）
	AutoSync             bool
	SelfHeal             bool
	AllowCreateNamespace *bool
	HPAManaged           bool
	// IgnoreDifferences ArgoCD 差异免管规则（如 checksum/* 注解、HPA /spec/replicas），空值不渲染
	IgnoreDifferences []map[string]any
}

// RenderTakeoverApplication 渲染存量导入 Kustomize Application manifest（确定性：同配置同输出）。
// 输出 spec.source: { repoURL, targetRevision, path: "envs/<env>/<app>" }（不输出 helm 块、不挂载级联删除 finalizer）。
func RenderTakeoverApplication(cfg ArgoAppConfig) (map[string]any, error) {
	if cfg.Project == "" {
		return nil, fmt.Errorf("argocd Application 的 project 不能为空")
	}
	kustPath := strings.TrimSpace(cfg.KustomizePath)
	if kustPath == "" && cfg.EnvironmentName != "" && cfg.AppName != "" {
		kustPath = kustomize.EnvAppDir(cfg.EnvironmentName, cfg.AppName)
	}
	if kustPath == "" {
		return nil, fmt.Errorf("argocd Application 的 kustomize_path 不能为空")
	}
	destServer := strings.TrimSpace(cfg.DestinationServer)
	if destServer == "" {
		destServer = "https://kubernetes.default.svc"
	}
	sourceWorkload := strings.TrimSpace(cfg.WorkloadName)
	if sourceWorkload == "" {
		sourceWorkload = cfg.AppName
	}
	extraLabels := map[string]string{
		LabelManagedBy:        LabelManagedByValue,
		LabelTakeover:         "true",
		LabelSourceDeployment: sourceWorkload,
	}
	if cfg.ItemID != "" {
		extraLabels[LabelTakeoverItem] = cfg.ItemID
	}
	autoSync := cfg.AutoSync
	selfHeal := cfg.SelfHeal
	return argocd.RenderApplicationMap(argocd.ApplicationSpec{
		Kustomize:            true,
		CascadeFinalizer:     false,
		Name:                 cfg.Name,
		Project:              cfg.Project,
		SystemNamespace:      cfg.SystemNamespace,
		RepoURL:              cfg.RepoURL,
		TargetRevision:       cfg.Branch,
		Path:                 kustPath,
		DestinationServer:    destServer,
		DestinationNamespace: cfg.DestinationNamespace,
		AutoSync:             &autoSync,
		SelfHeal:             &selfHeal,
		AllowCreateNamespace: cfg.AllowCreateNamespace,
		HPAManaged:           cfg.HPAManaged,
		ApplicationID:        cfg.ApplicationID,
		EnvironmentID:        cfg.EnvironmentID,
		EnvironmentName:      cfg.EnvironmentName,
		Labels:               extraLabels,
		IgnoreDifferences:    cfg.IgnoreDifferences,
	})
}

// ChecksumIgnoreDifferences 对现网 pod 模板上的 checksum/* 注解生成 ArgoCD 差异免管：
// 反推模板无法复现原 chart 的内容哈希注解（随 ConfigMap 变化），快照渲染必漂移。
// jsonPointer 逐键精确免管（/ 转义为 ~1）；键集合取自接管时刻现网快照，
// 注册后新出现的 checksum 键不在免管范围（seed 模板本就不产生该类注解）
func ChecksumIgnoreDifferences(d *appsv1.Deployment) []map[string]any {
	if d == nil {
		return nil
	}
	return ChecksumIgnoreDifferencesForKind(d.Spec.Template.Annotations, "Deployment")
}

// ChecksumIgnoreDifferencesForKind 对任意 apps/* 工作负载（Deployment / StatefulSet）Pod 模板上的 checksum/* 注解生成免管规则。
func ChecksumIgnoreDifferencesForKind(podAnnotations map[string]string, kind string) []map[string]any {
	if len(podAnnotations) == 0 {
		return nil
	}
	if strings.TrimSpace(kind) == "" {
		kind = "Deployment"
	}
	var pointers []string
	for k := range podAnnotations {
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
		"kind":         kind,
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

// DefaultTakeoverIgnoreDifferences 合并 checksum/*、Rancher/kubectl live-only 元数据免管规则，
// 并在 HPA 托管副本（hpaManaged=true）时自动加入 /spec/replicas 免管。
func DefaultTakeoverIgnoreDifferences(d *appsv1.Deployment, hpaManaged ...bool) []map[string]any {
	isHPA := len(hpaManaged) > 0 && hpaManaged[0]
	if d == nil && !isHPA {
		return nil
	}
	seen := map[string]struct{}{}
	if isHPA {
		seen["/spec/replicas"] = struct{}{}
	}
	if d != nil {
		for k := range d.Spec.Template.Annotations {
			if strings.HasPrefix(k, "checksum/") {
				seen["/spec/template/metadata/annotations/"+strings.ReplaceAll(k, "/", "~1")] = struct{}{}
			}
		}
		for _, ptr := range DefaultTakeoverUserIgnoreFields(d) {
			seen[ptr] = struct{}{}
		}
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

// EnsureTakeoverApplication 创建 Application；全局导入默认保持 AutoSync=false 观察态，原地收编可按需配置。
func EnsureTakeoverApplication(ctx context.Context, mgr ArgoAppManager, cfg ArgoAppConfig) error {
	kustPath := strings.TrimSpace(cfg.KustomizePath)
	if kustPath == "" && cfg.EnvironmentName != "" && cfg.AppName != "" {
		kustPath = kustomize.EnvAppDir(cfg.EnvironmentName, cfg.AppName)
	}
	if cfg.Name == "" || cfg.Project == "" || cfg.RepoURL == "" || kustPath == "" {
		return fmt.Errorf("Application 配置不完整")
	}
	cfg.KustomizePath = kustPath
	exists, err := mgr.Has(ctx, cfg.Name, cfg.Project)
	if err != nil {
		return fmt.Errorf("查询 Application 失败: %w", err)
	}
	if exists {
		return fmt.Errorf("%w: %s", ErrArgoAppExists, cfg.Name)
	}
	manifest, err := RenderTakeoverApplication(cfg)
	if err != nil {
		return err
	}
	if err := mgr.Create(ctx, manifest); err != nil {
		return fmt.Errorf("创建 Application 失败: %w", err)
	}
	return nil
}
