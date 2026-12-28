// Package takeover 实现存量应用零重启纳管（v2.0 Kustomize）：扫描集群 Deployment、
// 深度护栏探测、生成 envs/<env>/<app>/ 清单并通过 krusty 零 spec.template 差异校验、
// 原子提交 GitOps 仓及创建 Kustomize 模式 ArgoCD Application。
package takeover

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/kustomize"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ArgoCD / Kubernetes 标准实例标签：仅检查 Deployment 顶层 metadata.labels
const (
	instanceLabel     = "app.kubernetes.io/instance"
	argoInstanceLabel = "argocd.argoproj.io/instance"
)

// ScanTimeout 单次扫描超时（防止大集群慢查询拖垮请求）
const ScanTimeout = 30 * time.Second

// DeploymentLister 抽象 Deployment 列表能力（生产为 clientset.AppsV1().Deployments(all)，测试为 fake）
type DeploymentLister interface {
	List(ctx context.Context, opts metav1.ListOptions) (*appsv1.DeploymentList, error)
}

// ArgocdApps 抽象 ArgoCD 应用名集合能力（判断 already_managed）
type ArgocdApps interface {
	ApplicationNames(ctx context.Context) (map[string]struct{}, error)
}

// ScannedDeployment 扫描结果条目（API 响应格式）
type ScannedDeployment struct {
	Name            string   `json:"name"`
	Namespace       string   `json:"namespace"`
	Image           string   `json:"image"`
	Images          []string `json:"images,omitempty"`
	Containers      []string `json:"containers,omitempty"`
	TargetContainer string   `json:"target_container,omitempty"`
	Replicas        int32    `json:"replicas"`
	Status          string   `json:"status"`
	AlreadyManaged  bool     `json:"already_managed"`
	OwnerReferenced bool     `json:"owner_referenced"`
	MatchedTemplate string   `json:"matched_template,omitempty"`
	Confidence      float64  `json:"confidence,omitempty"`
	// PlatformManaged 已被本平台管理当前扫描环境（同名应用的绑定指向本环境，禁止重复接管）
	PlatformManaged bool `json:"platform_managed"`
	// PlatformManagedEnv 占用应用的绑定所在环境名（未注册/环境缺失时为空）
	PlatformManagedEnv string `json:"platform_managed_env,omitempty"`
	// PlatformBindingStatus 占用应用的绑定状态
	PlatformBindingStatus string `json:"platform_binding_status,omitempty"`
	// PlatformCrossEnvLocked 跨环境锁定标记（v2.0 已取消毕业门禁，默认 false）
	PlatformCrossEnvLocked bool `json:"platform_cross_env_locked,omitempty"`
	// PlatformCrossEnvAvailable 同名应用已在其他环境由本平台管理，可挂载为该应用的新环境部署位置
	PlatformCrossEnvAvailable bool `json:"platform_cross_env_available,omitempty"`
	// HasHPA 存在指向本 Deployment 的 HPA（v2.0 不再阻断，自动启用 HPAManaged 副本免管模式）
	HasHPA     bool `json:"has_hpa,omitempty"`
	HPAManaged bool `json:"hpa_managed"`
	// HPAProbeWarning HPA 探测失败时的告警原因（如缺少 list 权限或 API 超时）；执行侧保持 fail-closed 拦截
	HPAProbeWarning string `json:"hpa_probe_warning,omitempty"`
	// HasService / Services 伴生 Service 列表（selector 命中本 Deployment Pod 标签）
	HasService bool     `json:"has_service"`
	Services   []string `json:"services,omitempty"`
	// HasIngress / Ingresses 伴生 Ingress 列表（backend 引用伴生 Service）
	HasIngress bool     `json:"has_ingress"`
	Ingresses  []string `json:"ingresses,omitempty"`
	// CompanionWorkloads 同应用的 StatefulSet/CronJob 形态
	CompanionWorkloads []string `json:"companion_workloads,omitempty"`
	// PlaintextSensitiveEnv 明文写入值的敏感环境变量（"容器/键名"，阻断接管）
	PlaintextSensitiveEnv []string `json:"plaintext_sensitive_env,omitempty"`
	// Sidecars 主容器之外的容器名（随 deployment.yaml 原样保留，镜像升级仅作用 target_container）
	Sidecars []string `json:"sidecars,omitempty"`
}

// DiscoveredDeployment 内部扫描结果：携带完整 Deployment 及伴生 Service/Ingress 供后续生成 Kustomize 清单
type DiscoveredDeployment struct {
	Info       ScannedDeployment       `json:"info"`
	Deployment *appsv1.Deployment      `json:"-"`
	Services   []*corev1.Service       `json:"-"`
	Ingresses  []*networkingv1.Ingress `json:"-"`
}

type Scanner struct {
	lister DeploymentLister
	// argocdApps 可为 nil（如 ArgoCD 不可达降级场景，此时仅按标签判断）
	argocdApps ArgocdApps
	// envName 平台环境名：平台自建 ArgoCD Application 命名为 <appName>-<envName>
	envName string
	// companions 可为 nil（未注入时跳过伴生资源/HPA 探测）
	companions *CompanionListers
}

func NewScanner(lister DeploymentLister, argocdApps ArgocdApps, envName string) *Scanner {
	return &Scanner{lister: lister, argocdApps: argocdApps, envName: envName}
}

// Scan 列出集群全部 Deployment 并标记接管状态。空列表返回空切片（非 null）。
func (s *Scanner) Scan(ctx context.Context) ([]DiscoveredDeployment, error) {
	ctx, cancel := context.WithTimeout(ctx, ScanTimeout)
	defer cancel()

	list, err := s.lister.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	// ArgoCD 查询失败降级：标签判断仍然有效，不阻塞扫描
	var argoNames map[string]struct{}
	if s.argocdApps != nil {
		argoNames, err = s.argocdApps.ApplicationNames(ctx)
		if err != nil {
			argoNames = nil
		}
	}
	sts, jobs, svcs, ings, hpas, hpaErr := s.scanCompanions(ctx)

	result := make([]DiscoveredDeployment, 0, len(list.Items))
	for i := range list.Items {
		d := &list.Items[i]
		// 后端权威过滤:系统 ns 的 Deployment 不进入接管扫描结果
		if isSystemNamespace(d.Namespace) {
			continue
		}
		containers, images, targetContainer := extractContainerMeta(d)
		info := ScannedDeployment{
			Name:            d.Name,
			Namespace:       d.Namespace,
			Image:           firstContainerImage(d),
			Images:          images,
			Containers:      containers,
			TargetContainer: targetContainer,
			Replicas:        desiredReplicas(d),
			Status:          deploymentStatus(d),
		}
		info.OwnerReferenced = len(d.OwnerReferences) > 0
		info.AlreadyManaged = hasInstanceLabel(d) || s.inArgoCD(argoNames, d.Name)
		result = append(result, DiscoveredDeployment{Info: info, Deployment: d})
	}
	s.annotateGuardrails(result, sts, jobs, svcs, ings, hpas, hpaErr)
	return result, nil
}

func extractContainerMeta(d *appsv1.Deployment) (containers []string, images []string, target string) {
	if d == nil {
		return nil, nil, ""
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		containers = append(containers, c.Name)
		images = append(images, c.Image)
		if c.Name == d.Name {
			target = c.Name
		}
	}
	if target == "" && len(containers) > 0 {
		target = containers[0]
	}
	return containers, images, target
}

// inArgoCD 判断是否存在对应 ArgoCD Application：
// 同名（外部创建）或 <name>-<envName> / 63 字符截断摘要命名（本平台创建的命名规则）
func (s *Scanner) inArgoCD(names map[string]struct{}, appName string) bool {
	if names == nil {
		return false
	}
	if _, ok := names[appName]; ok {
		return true
	}
	if _, ok := names[appName+"-"+s.envName]; ok {
		return true
	}
	_, ok := names[kustomize.ArgoCDApplicationName(appName, s.envName)]
	return ok
}

// systemNSRe 系统命名空间判定,规则与前端 workbench.ts systemNamespace 一致:
// kube-*/cattle-*/fleet-*/kubesphere-* 前缀,argocd、cert-manager 精确名
var systemNSRe = regexp.MustCompile(`^(kube-|cattle-|fleet-|kubesphere-|argocd$|cert-manager$)`)

func isSystemNamespace(ns string) bool { return systemNSRe.MatchString(ns) }

// hasInstanceLabel 仅检查 Deployment 顶层 metadata.labels 的实例追踪标签，
// 绝不检查 spec.template.labels（Pod 模板标签常由业务脚手架或历史 Helm 残留，不能误判为 ArgoCD 已纳管）。
func hasInstanceLabel(d *appsv1.Deployment) bool {
	if v, ok := d.Labels[instanceLabel]; ok && strings.TrimSpace(v) != "" {
		return true
	}
	if v, ok := d.Labels[argoInstanceLabel]; ok && strings.TrimSpace(v) != "" {
		return true
	}
	return false
}

func firstContainerImage(d *appsv1.Deployment) string {
	if len(d.Spec.Template.Spec.Containers) == 0 {
		return ""
	}
	return d.Spec.Template.Spec.Containers[0].Image
}

func desiredReplicas(d *appsv1.Deployment) int32 {
	if d.Spec.Replicas == nil {
		if d.Status.Replicas > 0 {
			return d.Status.Replicas
		}
		return 1
	}
	return *d.Spec.Replicas
}

// deploymentStatus 推导 Deployment 运行状态：
// failed = Progressing=False 且超过进度期限；running = 可用副本达到期望；否则 pending
func deploymentStatus(d *appsv1.Deployment) string {
	for _, cond := range d.Status.Conditions {
		if cond.Type == appsv1.DeploymentProgressing && cond.Status == "False" &&
			cond.Reason == "ProgressDeadlineExceeded" {
			return "failed"
		}
	}
	if desiredReplicas(d) == 0 || d.Status.AvailableReplicas >= desiredReplicas(d) {
		return "running"
	}
	return "pending"
}
