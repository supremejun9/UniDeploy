package kustomize

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

var (
	topLevelRuntimeAnnotations = []string{
		"kubectl.kubernetes.io/last-applied-configuration",
		"deployment.kubernetes.io/revision",
		"argocd.argoproj.io/tracking-id",
	}
	topLevelArgoInstanceLabels = []string{
		"app.kubernetes.io/instance",
		"argocd.argoproj.io/instance",
	}
	emptyCreationTimestampRe = regexp.MustCompile(`(?m)^[ \t]*creationTimestamp:[ \t]*null\n`)
	trailingEmptyStatusRe    = regexp.MustCompile(`(?m)^status:[ \t]*\{\}\n?$`)
)

// SanitizeObjectMeta 剥离顶层 ObjectMeta 中的运行时字段与旧 ArgoCD 追踪标签/注解，
// 仅在顶层写入显式 namespace 与环境/应用标识注解（绝不触碰 Pod spec.template）。
func SanitizeObjectMeta(meta *metav1.ObjectMeta, header HeaderMeta) {
	if meta == nil {
		return
	}
	meta.UID = ""
	meta.ResourceVersion = ""
	meta.Generation = 0
	meta.CreationTimestamp = metav1.Time{}
	meta.DeletionTimestamp = nil
	meta.DeletionGracePeriodSeconds = nil
	meta.SelfLink = "" //nolint:staticcheck // strip deprecated selfLink from legacy cluster objects
	meta.ManagedFields = nil
	meta.OwnerReferences = nil
	meta.Finalizers = nil
	meta.GenerateName = ""

	if ns := strings.TrimSpace(header.Namespace); ns != "" {
		meta.Namespace = ns
	}

	if len(meta.Labels) > 0 {
		for _, k := range topLevelArgoInstanceLabels {
			delete(meta.Labels, k)
		}
		if len(meta.Labels) == 0 {
			meta.Labels = nil
		}
	}

	if len(meta.Annotations) > 0 {
		for _, k := range topLevelRuntimeAnnotations {
			delete(meta.Annotations, k)
		}
	}
	if env := strings.TrimSpace(header.EnvName); env != "" {
		if meta.Annotations == nil {
			meta.Annotations = make(map[string]string, 2)
		}
		meta.Annotations[AnnotationEnvironment] = env
	}
	if app := strings.TrimSpace(header.AppName); app != "" {
		if meta.Annotations == nil {
			meta.Annotations = make(map[string]string, 2)
		}
		meta.Annotations[AnnotationApplication] = app
	}
	if len(meta.Annotations) == 0 {
		meta.Annotations = nil
	}
}

// SanitizeDeployment 清洗现网 live Deployment 为可落入 GitLab 的原生 deployment.yaml：
//   - 显式回填 apiVersion: apps/v1 与 kind: Deployment（防 client-go 空 TypeMeta）
//   - 剥离 status、managedFields、uid、resourceVersion 等运行时元数据及顶层 ArgoCD 追踪标记
//   - 绝对不修改 spec.template（不注入 restartedAt、不改 Pod 模板标签），确保首同步 0 Pod 重启
//   - 返回提取出的 spec.template checksum/* JSON Pointer 列表供 ArgoCD ignoreDifferences 自动免管
func SanitizeDeployment(live *appsv1.Deployment, header HeaderMeta) (*appsv1.Deployment, string, []string, error) {
	if live == nil {
		return nil, "", nil, fmt.Errorf("deployment is nil")
	}
	out := live.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
	}
	if header.WorkloadKind == "" {
		header.WorkloadKind = "Deployment"
	}
	if header.WorkloadName == "" {
		header.WorkloadName = out.Name
	}
	if header.Namespace == "" {
		header.Namespace = out.Namespace
	}
	SanitizeObjectMeta(&out.ObjectMeta, header)
	out.Status = appsv1.DeploymentStatus{}

	var checksumIgnores []string
	for k := range out.Spec.Template.Annotations {
		if strings.HasPrefix(k, "checksum/") {
			escaped := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			checksumIgnores = append(checksumIgnores, "/spec/template/metadata/annotations/"+escaped)
		}
	}
	sort.Strings(checksumIgnores)

	yamlText, err := marshalCleanK8sYAML(out, header)
	if err != nil {
		return nil, "", nil, fmt.Errorf("marshal deployment yaml: %w", err)
	}
	return out, yamlText, checksumIgnores, nil
}

// SanitizeService 清洗现网伴生 Service 为原生 service.yaml（保留 Headless ClusterIP: None，剥离动态分配 IP）。
func SanitizeService(live *corev1.Service, header HeaderMeta) (*corev1.Service, string, error) {
	if live == nil {
		return nil, "", fmt.Errorf("service is nil")
	}
	out := live.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{
		APIVersion: "v1",
		Kind:       "Service",
	}
	if header.Namespace == "" {
		header.Namespace = out.Namespace
	}
	svcHeader := header
	svcHeader.WorkloadKind = "Service"
	svcHeader.WorkloadName = out.Name
	SanitizeObjectMeta(&out.ObjectMeta, svcHeader)
	out.Status = corev1.ServiceStatus{}

	if out.Spec.ClusterIP != corev1.ClusterIPNone {
		out.Spec.ClusterIP = ""
		out.Spec.ClusterIPs = nil
	}
	out.Spec.IPFamilies = nil
	out.Spec.IPFamilyPolicy = nil
	out.Spec.InternalTrafficPolicy = nil
	out.Spec.AllocateLoadBalancerNodePorts = nil
	if out.Spec.Type == "" || out.Spec.Type == corev1.ServiceTypeClusterIP {
		for i := range out.Spec.Ports {
			out.Spec.Ports[i].NodePort = 0
		}
	}

	yamlText, err := marshalCleanK8sYAML(out, svcHeader)
	if err != nil {
		return nil, "", fmt.Errorf("marshal service yaml: %w", err)
	}
	return out, yamlText, nil
}

// SanitizeIngress 清洗现网伴生 Ingress 为原生 ingress.yaml。
func SanitizeIngress(live *networkingv1.Ingress, header HeaderMeta) (*networkingv1.Ingress, string, error) {
	if live == nil {
		return nil, "", fmt.Errorf("ingress is nil")
	}
	out := live.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{
		APIVersion: "networking.k8s.io/v1",
		Kind:       "Ingress",
	}
	if header.Namespace == "" {
		header.Namespace = out.Namespace
	}
	ingHeader := header
	ingHeader.WorkloadKind = "Ingress"
	ingHeader.WorkloadName = out.Name
	SanitizeObjectMeta(&out.ObjectMeta, ingHeader)
	out.Status = networkingv1.IngressStatus{}

	yamlText, err := marshalCleanK8sYAML(out, ingHeader)
	if err != nil {
		return nil, "", fmt.Errorf("marshal ingress yaml: %w", err)
	}
	return out, yamlText, nil
}

// SanitizeStatefulSet 清洗现网 live StatefulSet 为可落入 GitLab 的原生 statefulset.yaml（保留 volumeClaimTemplates 与 spec.template）。
func SanitizeStatefulSet(live *appsv1.StatefulSet, header HeaderMeta) (*appsv1.StatefulSet, string, []string, error) {
	if live == nil {
		return nil, "", nil, fmt.Errorf("statefulset is nil")
	}
	out := live.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{
		APIVersion: "apps/v1",
		Kind:       "StatefulSet",
	}
	if header.WorkloadKind == "" {
		header.WorkloadKind = "StatefulSet"
	}
	if header.WorkloadName == "" {
		header.WorkloadName = out.Name
	}
	if header.Namespace == "" {
		header.Namespace = out.Namespace
	}
	SanitizeObjectMeta(&out.ObjectMeta, header)
	out.Status = appsv1.StatefulSetStatus{}

	var checksumIgnores []string
	for k := range out.Spec.Template.Annotations {
		if strings.HasPrefix(k, "checksum/") {
			escaped := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			checksumIgnores = append(checksumIgnores, "/spec/template/metadata/annotations/"+escaped)
		}
	}
	sort.Strings(checksumIgnores)

	yamlText, err := marshalCleanK8sYAML(out, header)
	if err != nil {
		return nil, "", nil, fmt.Errorf("marshal statefulset yaml: %w", err)
	}
	return out, yamlText, checksumIgnores, nil
}

// SanitizeCronJob 清洗现网 live batch/v1 CronJob 为原生 cronjob.yaml（绝不触碰 spec.jobTemplate.spec.template）。
func SanitizeCronJob(live *batchv1.CronJob, header HeaderMeta) (*batchv1.CronJob, string, []string, error) {
	if live == nil {
		return nil, "", nil, fmt.Errorf("cronjob is nil")
	}
	out := live.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{
		APIVersion: "batch/v1",
		Kind:       "CronJob",
	}
	if header.WorkloadKind == "" {
		header.WorkloadKind = "CronJob"
	}
	if header.WorkloadName == "" {
		header.WorkloadName = out.Name
	}
	if header.Namespace == "" {
		header.Namespace = out.Namespace
	}
	SanitizeObjectMeta(&out.ObjectMeta, header)
	out.Status = batchv1.CronJobStatus{}

	var checksumIgnores []string
	for k := range out.Spec.JobTemplate.Spec.Template.Annotations {
		if strings.HasPrefix(k, "checksum/") {
			escaped := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			checksumIgnores = append(checksumIgnores, "/spec/jobTemplate/spec/template/metadata/annotations/"+escaped)
		}
	}
	sort.Strings(checksumIgnores)

	yamlText, err := marshalCleanK8sYAML(out, header)
	if err != nil {
		return nil, "", nil, fmt.Errorf("marshal cronjob yaml: %w", err)
	}
	return out, yamlText, checksumIgnores, nil
}

func marshalCleanK8sYAML(obj any, header HeaderMeta) (string, error) {
	raw, err := sigsyaml.Marshal(obj)
	if err != nil {
		return "", err
	}
	cleaned := emptyCreationTimestampRe.ReplaceAllString(string(raw), "")
	cleaned = trailingEmptyStatusRe.ReplaceAllString(cleaned, "")
	cleaned = strings.TrimRight(cleaned, "\n") + "\n"
	if strings.TrimSpace(header.EnvName) == "" && strings.TrimSpace(header.AppName) == "" {
		return cleaned, nil
	}
	return RenderBanner(header) + cleaned, nil
}
