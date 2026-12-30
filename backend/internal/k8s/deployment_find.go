package k8s

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// argoInstanceLabel ArgoCD 默认追踪标签：值为其应用名
const argoInstanceLabel = "argocd.argoproj.io/instance"

// stdInstanceLabel Kubernetes 标准实例标签（与 takeover/scan.go 口径一致）
const stdInstanceLabel = "app.kubernetes.io/instance"

// systemNSRe 系统命名空间判定，与 takeover/scan.go 保持同源口径
var systemNSRe = regexp.MustCompile(`^(kube-|cattle-|fleet-|kubesphere-|argocd$|cert-manager$)`)

// ExistingDeployment 集群中存量同名 Deployment 摘要（环境接入预检与首次部署防覆盖）
type ExistingDeployment struct {
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	Image          string `json:"image"`
	Replicas       int32  `json:"replicas"`
	ReadyReplicas  int32  `json:"ready_replicas"`
	AlreadyManaged bool   `json:"already_managed"`
}

// FindDeploymentByInstance 定位 ArgoCD 应用对应的 Deployment：
// 应用名直查优先，未命中回退 ArgoCD 追踪标签（工作负载名与应用名不一致的接管形态）
func FindDeploymentByInstance(ctx context.Context, kubeconfig []byte, namespace, appName string) (*appsv1.Deployment, error) {
	live, err := GetDeployment(ctx, kubeconfig, namespace, appName)
	if err == nil {
		return live, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, err
	}
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: argoInstanceLabel + "=" + appName,
	})
	if err != nil {
		return nil, err
	}
	if len(list.Items) == 0 {
		return nil, apierrors.NewNotFound(appsv1.Resource("deployments"), appName)
	}
	return &list.Items[0], nil
}

// CheckDeploymentExists 探测目标命名空间是否已存在未删除的同名 Deployment。
// 不存在（或正在删除）返回 (false, nil)；K8s 连接/鉴权失败透传错误由调用方 fail-closed 处置。
func CheckDeploymentExists(ctx context.Context, kubeconfig []byte, namespace, name string) (bool, error) {
	live, err := GetDeployment(ctx, kubeconfig, namespace, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if live == nil || live.DeletionTimestamp != nil {
		return false, nil
	}
	return true, nil
}

// FindDeploymentsByName 跨全业务命名空间查找与指定名称一致的存量 Deployment。
// 使用 metadata.name FieldSelector 减少传输，并在客户端侧二次按名称与非系统命名空间过滤。
func FindDeploymentsByName(ctx context.Context, kubeconfig []byte, name string) ([]ExistingDeployment, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	return FindDeploymentsByNameWithClient(ctx, client, name)
}

// FindDeploymentsByNameWithClient 复用已缓存的 kubernetes.Interface 探测同名存量 Deployment。
func FindDeploymentsByNameWithClient(ctx context.Context, client kubernetes.Interface, name string) ([]ExistingDeployment, error) {
	list, err := client.AppsV1().Deployments(corev1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "metadata.name=" + name,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ExistingDeployment, 0)
	for i := range list.Items {
		d := &list.Items[i]
		if d.Name != name || d.DeletionTimestamp != nil || systemNSRe.MatchString(d.Namespace) {
			continue
		}
		replicas := int32(1)
		if d.Spec.Replicas != nil {
			replicas = *d.Spec.Replicas
		}
		image := ""
		if len(d.Spec.Template.Spec.Containers) > 0 {
			image = d.Spec.Template.Spec.Containers[0].Image
		}
		out = append(out, ExistingDeployment{
			Name:           d.Name,
			Namespace:      d.Namespace,
			Image:          image,
			Replicas:       replicas,
			ReadyReplicas:  d.Status.ReadyReplicas,
			AlreadyManaged: hasManagedLabel(d),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Namespace < out[j].Namespace })
	return out, nil
}

// hasManagedLabel 仅检查 Deployment 顶层 metadata.labels 的实例追踪标签，
// 绝不检查 spec.template.labels（Helm/Kustomize/脚手架常在 Pod 模板打 app.kubernetes.io/instance，不能误判为已纳管）。
func hasManagedLabel(d *appsv1.Deployment) bool {
	if d == nil {
		return false
	}
	return HasManagedObjectLabel(d.Labels)
}

// HasManagedObjectLabel 检查任意 K8s 工作负载顶层 metadata.labels 是否携带平台/ArgoCD 实例追踪标签。
func HasManagedObjectLabel(labels map[string]string) bool {
	for _, key := range []string{stdInstanceLabel, argoInstanceLabel} {
		if v, ok := labels[key]; ok && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// ExistingWorkloadCandidate 环境接入预检与原地收编候选负载（跨全部业务命名空间）
type ExistingWorkloadCandidate struct {
	Name                  string   `json:"name"`
	Namespace             string   `json:"namespace"`
	Kind                  string   `json:"kind"`
	Images                []string `json:"images"`
	Containers            []string `json:"containers"`
	Replicas              int32    `json:"replicas"`
	ReadyReplicas         int32    `json:"ready_replicas"`
	HPAManaged            bool     `json:"hpa_managed"`
	HasService            bool     `json:"has_service"`
	Services              []string `json:"services,omitempty"`
	HasIngress            bool     `json:"has_ingress"`
	Ingresses             []string `json:"ingresses,omitempty"`
	PlaintextSensitiveEnv []string `json:"plaintext_sensitive_env,omitempty"`
	Managed               bool     `json:"managed"`
}

// AdoptInspection 原地收编单个 Deployment 时的集群实时快照（含伴生 Service/Ingress 与 HPA 状态）
type AdoptInspection struct {
	Deployment     *appsv1.Deployment
	Services       []*corev1.Service
	Ingresses      []*networkingv1.Ingress
	HPAManaged     bool
	HPAProbeError  error
	ManagedByLabel bool
}

var (
	k8sSensitiveEnvRe       = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)`)
	k8sNonSensitiveSuffixRe = regexp.MustCompile(`(?i)(_(min|max)_length|_length|_len|_expire(_seconds|_ms|_minutes|_hours|_days)?|_ttl(_seconds|_ms)?|_timeout(_seconds|_ms)?|_path|_file|_dir|_header(_name)?|_name|_type|_enabled|_disabled|_required|_mode|_format|_algorithm|_alg|_issuer|_audience|_prefix|_suffix|_count|_retries|_limit|_policy)$`)
	k8sCredentialURIRe      = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`)
	k8sInlineSecretFlagRe   = regexp.MustCompile(`(?i)(?:^|[\s,=;])(?:-D|--)?[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key)\s*=\s*[^\s"'$]+`)
)

func detectDeploymentPlaintextSensitiveEnvs(d *appsv1.Deployment) []string {
	if d == nil {
		return nil
	}
	return DetectPlaintextSensitiveEnvs(d.Spec.Template.Spec.Containers, d.Spec.Template.Spec.InitContainers)
}

// DetectPlaintextSensitiveEnvs 检测工作负载容器/初始化容器中直接以明文 value 注入的敏感环境变量。
func DetectPlaintextSensitiveEnvs(containers, initContainers []corev1.Container) []string {
	var out []string
	check := func(container string, envs []corev1.EnvVar) {
		for _, e := range envs {
			if e.Value == "" || e.ValueFrom != nil {
				continue
			}
			keySens := k8sSensitiveEnvRe.MatchString(e.Name) && !k8sNonSensitiveSuffixRe.MatchString(e.Name)
			valSens := k8sCredentialURIRe.MatchString(e.Value) || k8sInlineSecretFlagRe.MatchString(e.Value)
			if keySens || valSens {
				out = append(out, container+"/"+e.Name)
			}
		}
	}
	for i := range containers {
		c := &containers[i]
		check(c.Name, c.Env)
	}
	for i := range initContainers {
		c := &initContainers[i]
		check(c.Name, c.Env)
	}
	sort.Strings(out)
	return out
}

func isAutoscalingMissing(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "could not find the requested resource") || strings.Contains(msg, "no matches for kind")
}

func listHPADeploymentTargets(ctx context.Context, client kubernetes.Interface, namespace string) (map[string]bool, error) {
	targets := map[string]bool{}
	v2List, err := client.AutoscalingV2().HorizontalPodAutoscalers(namespace).List(ctx, metav1.ListOptions{})
	if err == nil {
		for i := range v2List.Items {
			ref := v2List.Items[i].Spec.ScaleTargetRef
			if ref.Kind == "Deployment" && ref.Name != "" {
				targets[v2List.Items[i].Namespace+"/"+ref.Name] = true
			}
		}
		return targets, nil
	}
	if !isAutoscalingMissing(err) {
		return nil, err
	}
	v1List, v1Err := client.AutoscalingV1().HorizontalPodAutoscalers(namespace).List(ctx, metav1.ListOptions{})
	if v1Err == nil {
		for i := range v1List.Items {
			ref := v1List.Items[i].Spec.ScaleTargetRef
			if ref.Kind == "Deployment" && ref.Name != "" {
				targets[v1List.Items[i].Namespace+"/"+ref.Name] = true
			}
		}
		return targets, nil
	}
	if isAutoscalingMissing(v1Err) {
		return targets, nil
	}
	return nil, v1Err
}

func serviceMatchesDeployment(svc *corev1.Service, d *appsv1.Deployment) bool {
	if svc == nil || d == nil || svc.Namespace != d.Namespace || len(svc.Spec.Selector) == 0 {
		return false
	}
	podLabels := d.Spec.Template.Labels
	if len(podLabels) == 0 && d.Spec.Selector != nil {
		podLabels = d.Spec.Selector.MatchLabels
	}
	if len(podLabels) == 0 {
		return false
	}
	for k, v := range svc.Spec.Selector {
		if podLabels[k] != v {
			return false
		}
	}
	return true
}

func ingressReferencesServices(ing *networkingv1.Ingress, ns string, svcSet map[string]bool) bool {
	if ing == nil || ing.Namespace != ns || len(svcSet) == 0 {
		return false
	}
	if ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil {
		if svcSet[ing.Spec.DefaultBackend.Service.Name] {
			return true
		}
	}
	for i := range ing.Spec.Rules {
		httpRule := ing.Spec.Rules[i].HTTP
		if httpRule == nil {
			continue
		}
		for j := range httpRule.Paths {
			if httpRule.Paths[j].Backend.Service != nil && svcSet[httpRule.Paths[j].Backend.Service.Name] {
				return true
			}
		}
	}
	return false
}

// IngressExclusiveToServices 校验 Ingress 是否独占指向当前应用的 Service 集合：
// 若 Ingress 的 defaultBackend 或任意 rule path 引用了 svcSet 之外的其他后端 Service，
// 判定为共享网关 Ingress（返回 exclusive=false 与关联的其他服务名），禁止被单个应用接管。
func IngressExclusiveToServices(ing *networkingv1.Ingress, svcSet map[string]bool) (bool, []string) {
	if ing == nil || len(svcSet) == 0 {
		return false, nil
	}
	matchedOwn := false
	otherSet := map[string]struct{}{}
	check := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if svcSet[name] {
			matchedOwn = true
		} else {
			otherSet[name] = struct{}{}
		}
	}
	if ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil {
		check(ing.Spec.DefaultBackend.Service.Name)
	}
	for i := range ing.Spec.Rules {
		httpRule := ing.Spec.Rules[i].HTTP
		if httpRule == nil {
			continue
		}
		for j := range httpRule.Paths {
			if httpRule.Paths[j].Backend.Service != nil {
				check(httpRule.Paths[j].Backend.Service.Name)
			}
		}
	}
	if len(otherSet) > 0 {
		others := make([]string, 0, len(otherSet))
		for name := range otherSet {
			others = append(others, name)
		}
		sort.Strings(others)
		return false, others
	}
	return matchedOwn, nil
}

// ExternalManagementConflict 检查现网 K8s 对象是否已被其他 ArgoCD 应用托管。
// 命中时返回冲突说明（应拦截导入，避免双 ArgoCD 应用抢占 tracking-id 引发永久漂移或误 Prune）。
func ExternalManagementConflict(meta metav1.ObjectMeta, expectedArgoApp string) string {
	if len(meta.Annotations) == 0 {
		return ""
	}
	trackingID := strings.TrimSpace(meta.Annotations["argocd.argoproj.io/tracking-id"])
	if trackingID == "" {
		return ""
	}
	ownerApp := trackingID
	if idx := strings.Index(trackingID, ":"); idx > 0 {
		ownerApp = strings.TrimSpace(trackingID[:idx])
	}
	expected := strings.TrimSpace(expectedArgoApp)
	if ownerApp != "" && ownerApp != expected {
		return fmt.Sprintf("该资源已被其他 ArgoCD 应用 %q 托管，禁止跨应用重复纳管", ownerApp)
	}
	return ""
}

// ListClusterWorkloadCandidates 扫描目标集群全部业务命名空间 Deployment 及伴生 HPA/Service/Ingress，
// 供详情页「+ 接入环境」预检返回可原地收编的存量工作负载列表。
func ListClusterWorkloadCandidates(ctx context.Context, kubeconfig []byte) ([]ExistingWorkloadCandidate, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	depList, err := client.AppsV1().Deployments(corev1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	hpaTargets, _ := listHPADeploymentTargets(ctx, client, corev1.NamespaceAll)
	var svcs []corev1.Service
	if svcList, sErr := client.CoreV1().Services(corev1.NamespaceAll).List(ctx, metav1.ListOptions{}); sErr == nil && svcList != nil {
		svcs = svcList.Items
	}
	var ings []networkingv1.Ingress
	if ingList, iErr := client.NetworkingV1().Ingresses(corev1.NamespaceAll).List(ctx, metav1.ListOptions{}); iErr == nil && ingList != nil {
		ings = ingList.Items
	}

	out := make([]ExistingWorkloadCandidate, 0, len(depList.Items))
	for i := range depList.Items {
		d := &depList.Items[i]
		if d.DeletionTimestamp != nil || systemNSRe.MatchString(d.Namespace) {
			continue
		}
		replicas := int32(1)
		if d.Spec.Replicas != nil {
			replicas = *d.Spec.Replicas
		}
		images := make([]string, 0, len(d.Spec.Template.Spec.Containers))
		containers := make([]string, 0, len(d.Spec.Template.Spec.Containers))
		for _, c := range d.Spec.Template.Spec.Containers {
			containers = append(containers, c.Name)
			images = append(images, c.Image)
		}
		matchedSvcs := make([]string, 0)
		svcSet := map[string]bool{}
		for j := range svcs {
			if serviceMatchesDeployment(&svcs[j], d) {
				matchedSvcs = append(matchedSvcs, svcs[j].Name)
				svcSet[svcs[j].Name] = true
			}
		}
		sort.Strings(matchedSvcs)
		matchedIngs := make([]string, 0)
		for j := range ings {
			if ingressReferencesServices(&ings[j], d.Namespace, svcSet) {
				matchedIngs = append(matchedIngs, ings[j].Name)
			}
		}
		sort.Strings(matchedIngs)

		out = append(out, ExistingWorkloadCandidate{
			Name:                  d.Name,
			Namespace:             d.Namespace,
			Kind:                  "Deployment",
			Images:                images,
			Containers:            containers,
			Replicas:              replicas,
			ReadyReplicas:         d.Status.ReadyReplicas,
			HPAManaged:            hpaTargets[d.Namespace+"/"+d.Name],
			HasService:            len(matchedSvcs) > 0,
			Services:              matchedSvcs,
			HasIngress:            len(matchedIngs) > 0,
			Ingresses:             matchedIngs,
			PlaintextSensitiveEnv: detectDeploymentPlaintextSensitiveEnvs(d),
			Managed:               hasManagedLabel(d),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// InspectDeploymentForAdopt 读取目标命名空间单个存量 Deployment 及其伴生 HPA/Service/Ingress（供 mode="adopt" 原地收编使用）。
func InspectDeploymentForAdopt(ctx context.Context, kubeconfig []byte, namespace, workloadName string) (*AdoptInspection, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	d, err := client.AppsV1().Deployments(namespace).Get(ctx, workloadName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	hpaTargets, hpaErr := listHPADeploymentTargets(ctx, client, namespace)
	res := &AdoptInspection{
		Deployment:     d,
		HPAManaged:     hpaTargets[namespace+"/"+workloadName],
		HPAProbeError:  hpaErr,
		ManagedByLabel: hasManagedLabel(d),
	}
	svcSet := map[string]bool{}
	if svcList, sErr := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{}); sErr == nil && svcList != nil {
		for i := range svcList.Items {
			svc := &svcList.Items[i]
			if serviceMatchesDeployment(svc, d) {
				cp := svc.DeepCopy()
				res.Services = append(res.Services, cp)
				svcSet[svc.Name] = true
			}
		}
	}
	if len(svcSet) > 0 {
		if ingList, iErr := client.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{}); iErr == nil && ingList != nil {
			for i := range ingList.Items {
				ing := &ingList.Items[i]
				if ingressReferencesServices(ing, namespace, svcSet) {
					res.Ingresses = append(res.Ingresses, ing.DeepCopy())
				}
			}
		}
	}
	return res, nil
}

// ProbeWorkloadHPAManaged 检测指定命名空间工作负载（Deployment / StatefulSet）是否已被 HPA 接管副本数。
func ProbeWorkloadHPAManaged(ctx context.Context, kubeconfig []byte, namespace, kind, workloadName string) (bool, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return false, err
	}
	v2List, err := client.AutoscalingV2().HorizontalPodAutoscalers(namespace).List(ctx, metav1.ListOptions{})
	if err == nil {
		for i := range v2List.Items {
			ref := v2List.Items[i].Spec.ScaleTargetRef
			if strings.EqualFold(ref.Kind, kind) && ref.Name == workloadName {
				return true, nil
			}
		}
		return false, nil
	}
	if !isAutoscalingMissing(err) {
		return false, err
	}
	v1List, v1Err := client.AutoscalingV1().HorizontalPodAutoscalers(namespace).List(ctx, metav1.ListOptions{})
	if v1Err == nil {
		for i := range v1List.Items {
			ref := v1List.Items[i].Spec.ScaleTargetRef
			if strings.EqualFold(ref.Kind, kind) && ref.Name == workloadName {
				return true, nil
			}
		}
		return false, nil
	}
	if isAutoscalingMissing(v1Err) {
		return false, nil
	}
	return false, v1Err
}

// ListServices 列出指定命名空间的全部 Service。
func ListServices(ctx context.Context, kubeconfig []byte, namespace string) ([]corev1.Service, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// ListIngresses 列出指定命名空间的全部 Ingress。
func ListIngresses(ctx context.Context, kubeconfig []byte, namespace string) ([]networkingv1.Ingress, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	list, err := client.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// DiscoverWorkloadAccessEntries 从实时 K8s 命名空间发现与目标工作负载匹配（selector 匹配 podLabels 或同名）的伴生 Service 与 Ingress。
func DiscoverWorkloadAccessEntries(
	ctx context.Context,
	client kubernetes.Interface,
	namespace, workloadName string,
	podLabels map[string]string,
) ([]*corev1.Service, []*networkingv1.Ingress) {
	if client == nil || strings.TrimSpace(namespace) == "" {
		return nil, nil
	}
	var matchedSvcs []*corev1.Service
	svcSet := map[string]bool{}
	if svcList, err := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{}); err == nil && svcList != nil {
		for i := range svcList.Items {
			svc := &svcList.Items[i]
			matched := false
			if len(svc.Spec.Selector) > 0 && len(podLabels) > 0 {
				matched = true
				for k, v := range svc.Spec.Selector {
					if podLabels[k] != v {
						matched = false
						break
					}
				}
			} else if len(podLabels) == 0 && workloadName != "" && (svc.Name == workloadName || svc.Spec.Selector["app"] == workloadName || svc.Spec.Selector["app.kubernetes.io/name"] == workloadName) {
				matched = true
			}
			if matched {
				matchedSvcs = append(matchedSvcs, svc.DeepCopy())
				svcSet[svc.Name] = true
			}
		}
	}
	if workloadName != "" && len(svcSet) == 0 {
		// 即使未导入 Service 但存在直接指向同名后端 Service 的 Ingress，也尝试按 workloadName 匹配
		svcSet[workloadName] = true
	}
	var matchedIngs []*networkingv1.Ingress
	if len(svcSet) > 0 {
		if ingList, err := client.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{}); err == nil && ingList != nil {
			for i := range ingList.Items {
				ing := &ingList.Items[i]
				if ingressReferencesServices(ing, namespace, svcSet) {
					matchedIngs = append(matchedIngs, ing.DeepCopy())
				}
			}
		}
	}
	return matchedSvcs, matchedIngs
}
