package kustomize

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

const (
	// CanaryLabelKey 轻量级 1 台金丝雀验证 Pod/Deployment 专用标签。
	CanaryLabelKey = "unideploy.io/canary"
)

// BrownfieldStatefulSetInput 存量运行 StatefulSet 导入参数（首同步零差异铁律）。
type BrownfieldStatefulSetInput struct {
	Header          HeaderMeta
	LiveStatefulSet *appsv1.StatefulSet
	Services        []*corev1.Service
	Ingresses       []*networkingv1.Ingress
	TargetContainer string
	HPAManaged      bool
}

// BrownfieldCronJobInput 存量运行 batch/v1 CronJob 导入参数（首同步零差异铁律）。
type BrownfieldCronJobInput struct {
	Header          HeaderMeta
	LiveCronJob     *batchv1.CronJob
	TargetContainer string
}

// BuildBrownfieldStatefulSet 清洗现网 live StatefulSet 生成原生 statefulset.yaml + kustomization.yaml，
// 并验证 krusty 试渲染结果与 live spec.template 零差异（确保首同步 0 Pod 重启）。
func BuildBrownfieldStatefulSet(in BrownfieldStatefulSetInput) (*BrownfieldOutput, error) {
	if in.LiveStatefulSet == nil {
		return nil, fmt.Errorf("live statefulset is nil")
	}
	if len(in.LiveStatefulSet.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("live statefulset %s has no containers", in.LiveStatefulSet.Name)
	}
	header := in.Header
	header.WorkloadKind = "StatefulSet"
	if header.WorkloadName == "" {
		header.WorkloadName = in.LiveStatefulSet.Name
	}
	if header.Namespace == "" {
		header.Namespace = in.LiveStatefulSet.Namespace
	}

	cleanedSts, stsYAML, checksumIgnores, err := SanitizeStatefulSet(in.LiveStatefulSet, header)
	if err != nil {
		return nil, err
	}

	tc := strings.TrimSpace(in.TargetContainer)
	var targetC *corev1.Container
	if tc == "" {
		targetC = &cleanedSts.Spec.Template.Spec.Containers[0]
		tc = targetC.Name
	} else {
		for i := range cleanedSts.Spec.Template.Spec.Containers {
			if cleanedSts.Spec.Template.Spec.Containers[i].Name == tc {
				targetC = &cleanedSts.Spec.Template.Spec.Containers[i]
				break
			}
		}
		if targetC == nil {
			return nil, fmt.Errorf("target container %q not found in statefulset %s", tc, cleanedSts.Name)
		}
	}

	files := map[string]string{
		"statefulset.yaml": stsYAML,
	}
	resources := []string{"statefulset.yaml"}

	for idx, svc := range in.Services {
		if svc == nil {
			continue
		}
		_, svcYAML, err := SanitizeService(svc, header)
		if err != nil {
			return nil, err
		}
		fname := "service.yaml"
		if len(in.Services) > 1 {
			fname = fmt.Sprintf("service-%s.yaml", svc.Name)
			if idx == 0 && svc.Name == cleanedSts.Name {
				fname = "service.yaml"
			}
		}
		files[fname] = svcYAML
		resources = append(resources, fname)
	}
	for idx, ing := range in.Ingresses {
		if ing == nil {
			continue
		}
		_, ingYAML, err := SanitizeIngress(ing, header)
		if err != nil {
			return nil, err
		}
		fname := "ingress.yaml"
		if len(in.Ingresses) > 1 {
			fname = fmt.Sprintf("ingress-%s.yaml", ing.Name)
			if idx == 0 && ing.Name == cleanedSts.Name {
				fname = "ingress.yaml"
			}
		}
		files[fname] = ingYAML
		resources = append(resources, fname)
	}

	patchSpec := map[string]any{
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{buildBrownfieldContainerPatch(targetC)},
			},
		},
	}
	if !in.HPAManaged && cleanedSts.Spec.Replicas != nil {
		patchSpec["replicas"] = *cleanedSts.Spec.Replicas
	}
	patchDoc := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "StatefulSet",
		"metadata":   map[string]any{"name": cleanedSts.Name},
		"spec":       patchSpec,
	}
	patchBytes, err := sigsyaml.Marshal(patchDoc)
	if err != nil {
		return nil, fmt.Errorf("marshal brownfield statefulset patch: %w", err)
	}
	kust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
		Patches: []PatchEntry{{
			Target: &PatchTarget{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: cleanedSts.Name},
			Patch:  strings.TrimRight(string(patchBytes), "\n"),
		}},
	}
	kustYAML, err := marshalKustomizationWithHeader(kust, header, "StatefulSet", cleanedSts.Name, header.Namespace)
	if err != nil {
		return nil, err
	}
	files["kustomization.yaml"] = kustYAML

	rendered, err := RenderInMemory(files, true)
	if err != nil {
		return nil, err
	}
	renderedSts := rendered.PrimaryStatefulSet(cleanedSts.Name)
	if renderedSts == nil {
		return nil, fmt.Errorf("krusty rendered output missing StatefulSet %s", cleanedSts.Name)
	}
	zeroDiff, diffText, err := VerifyZeroPodTemplateSpecDiff(&in.LiveStatefulSet.Spec.Template, &renderedSts.Spec.Template)
	if err != nil {
		return nil, err
	}
	if !zeroDiff {
		return nil, fmt.Errorf("存量 StatefulSet 导入未能保证首同步零差异:\n%s", diffText)
	}

	return &BrownfieldOutput{
		Files:                  files,
		WorkloadName:           cleanedSts.Name,
		TargetContainer:        tc,
		CurrentImage:           targetC.Image,
		ChecksumIgnorePointers: checksumIgnores,
		Rendered:               rendered,
	}, nil
}

// BuildBrownfieldCronJob 清洗现网 live CronJob 生成原生 cronjob.yaml + kustomization.yaml，
// 并验证 krusty 试渲染结果与 live spec.jobTemplate.spec.template 零差异。
func BuildBrownfieldCronJob(in BrownfieldCronJobInput) (*BrownfieldOutput, error) {
	if in.LiveCronJob == nil {
		return nil, fmt.Errorf("live cronjob is nil")
	}
	if len(in.LiveCronJob.Spec.JobTemplate.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("live cronjob %s has no containers", in.LiveCronJob.Name)
	}
	header := in.Header
	header.WorkloadKind = "CronJob"
	if header.WorkloadName == "" {
		header.WorkloadName = in.LiveCronJob.Name
	}
	if header.Namespace == "" {
		header.Namespace = in.LiveCronJob.Namespace
	}

	cleanedCJ, cjYAML, checksumIgnores, err := SanitizeCronJob(in.LiveCronJob, header)
	if err != nil {
		return nil, err
	}

	tc := strings.TrimSpace(in.TargetContainer)
	var targetC *corev1.Container
	if tc == "" {
		targetC = &cleanedCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
		tc = targetC.Name
	} else {
		for i := range cleanedCJ.Spec.JobTemplate.Spec.Template.Spec.Containers {
			if cleanedCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[i].Name == tc {
				targetC = &cleanedCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[i]
				break
			}
		}
		if targetC == nil {
			return nil, fmt.Errorf("target container %q not found in cronjob %s", tc, cleanedCJ.Name)
		}
	}

	files := map[string]string{
		"cronjob.yaml": cjYAML,
	}
	patchDoc := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata":   map[string]any{"name": cleanedCJ.Name},
		"spec": map[string]any{
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"spec": map[string]any{
							"containers": []any{buildBrownfieldContainerPatch(targetC)},
						},
					},
				},
			},
		},
	}
	patchBytes, err := sigsyaml.Marshal(patchDoc)
	if err != nil {
		return nil, fmt.Errorf("marshal brownfield cronjob patch: %w", err)
	}
	kust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  []string{"cronjob.yaml"},
		Patches: []PatchEntry{{
			Target: &PatchTarget{Group: "batch", Version: "v1", Kind: "CronJob", Name: cleanedCJ.Name},
			Patch:  strings.TrimRight(string(patchBytes), "\n"),
		}},
	}
	kustYAML, err := marshalKustomizationWithHeader(kust, header, "CronJob", cleanedCJ.Name, header.Namespace)
	if err != nil {
		return nil, err
	}
	files["kustomization.yaml"] = kustYAML

	rendered, err := RenderInMemory(files, true)
	if err != nil {
		return nil, err
	}
	renderedCJ := rendered.PrimaryCronJob(cleanedCJ.Name)
	if renderedCJ == nil {
		return nil, fmt.Errorf("krusty rendered output missing CronJob %s", cleanedCJ.Name)
	}
	zeroDiff, diffText, err := VerifyZeroPodTemplateSpecDiff(
		&in.LiveCronJob.Spec.JobTemplate.Spec.Template,
		&renderedCJ.Spec.JobTemplate.Spec.Template,
	)
	if err != nil {
		return nil, err
	}
	if !zeroDiff {
		return nil, fmt.Errorf("存量 CronJob 导入未能保证首同步零差异:\n%s", diffText)
	}

	return &BrownfieldOutput{
		Files:                  files,
		WorkloadName:           cleanedCJ.Name,
		TargetContainer:        tc,
		CurrentImage:           targetC.Image,
		ChecksumIgnorePointers: checksumIgnores,
		Rendered:               rendered,
	}, nil
}

// CanaryWorkloadName 计算轻量 1 台金丝雀 Deployment 名称（不超过 63 字符）。
func CanaryWorkloadName(workloadName string) string {
	base := strings.TrimRight(strings.TrimSpace(workloadName), "-")
	if base == "" {
		base = "app"
	}
	const suffix = "-canary"
	if len(base)+len(suffix) <= MaxK8sNameLen {
		return base + suffix
	}
	return strings.TrimRight(base[:MaxK8sNameLen-len(suffix)], "-") + suffix
}

// BuildCanaryDeployment 基于渲染后的基线 Deployment 克隆出 1 副本金丝雀 Deployment：
//   - 保留原 Pod 模板标签以便现网 Service 自动分流至该 1 台金丝雀 Pod；
//   - 在金丝雀自身的 Selector 与 Pod 标签中追加 unideploy.io/canary="true"，确保不会接管稳定副本；
//   - 仅将目标容器镜像替换为 targetImage，其余探针/配额/env/Secret 引用与基线完全一致。
func BuildCanaryDeployment(base *appsv1.Deployment, targetContainer, targetImage, canaryName string) (*appsv1.Deployment, error) {
	if base == nil {
		return nil, fmt.Errorf("base deployment is nil")
	}
	if strings.TrimSpace(targetImage) == "" {
		return nil, fmt.Errorf("target image is empty")
	}
	name := strings.TrimSpace(canaryName)
	if name == "" {
		name = CanaryWorkloadName(base.Name)
	}
	out := base.DeepCopy()
	out.TypeMeta = metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}
	out.ObjectMeta = metav1.ObjectMeta{
		Name:      name,
		Namespace: base.Namespace,
		Labels:    cloneStringMap(base.Labels),
		Annotations: map[string]string{
			"unideploy.io/canary-of": base.Name,
		},
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	out.Labels[CanaryLabelKey] = "true"
	out.Labels[LabelManagedBy] = ManagedByUniDeploy

	one := int32(1)
	out.Spec.Replicas = &one
	if out.Spec.Selector == nil {
		out.Spec.Selector = &metav1.LabelSelector{}
	}
	if out.Spec.Selector.MatchLabels == nil {
		out.Spec.Selector.MatchLabels = map[string]string{}
	}
	out.Spec.Selector.MatchLabels[CanaryLabelKey] = "true"

	if out.Spec.Template.Labels == nil {
		out.Spec.Template.Labels = map[string]string{}
	}
	for k, v := range out.Spec.Selector.MatchLabels {
		out.Spec.Template.Labels[k] = v
	}
	out.Spec.Template.Labels[CanaryLabelKey] = "true"

	tc := strings.TrimSpace(targetContainer)
	if tc == "" && len(out.Spec.Template.Spec.Containers) > 0 {
		tc = out.Spec.Template.Spec.Containers[0].Name
	}
	replaced := false
	for i := range out.Spec.Template.Spec.Containers {
		if out.Spec.Template.Spec.Containers[i].Name == tc {
			out.Spec.Template.Spec.Containers[i].Image = strings.TrimSpace(targetImage)
			replaced = true
			break
		}
	}
	if !replaced {
		return nil, fmt.Errorf("target container %q not found in base deployment", tc)
	}
	out.Status = appsv1.DeploymentStatus{}
	return out, nil
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
