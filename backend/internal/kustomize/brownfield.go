package kustomize

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

// BuildBrownfieldManifests 按「首同步零差异」铁律将现网运行负载转换为原生 deployment.yaml + kustomization.yaml：
//   - 绝不注入 restartedAt，绝不注入未绑定的 imagePullSecrets
//   - HPA 托管态自动省略 replicas 字段
//   - 强制执行 krusty 试渲染 + VerifyZeroPodTemplateDiff，任何 spec.template 漂移直接报错阻断
func BuildBrownfieldManifests(in BrownfieldInput) (*BrownfieldOutput, error) {
	if in.LiveDeployment == nil {
		return nil, fmt.Errorf("live deployment is nil")
	}
	if len(in.LiveDeployment.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("deployment %s has no containers", in.LiveDeployment.Name)
	}

	targetContainer := strings.TrimSpace(in.TargetContainer)
	var matchedContainer *corev1.Container
	if targetContainer == "" {
		matchedContainer = &in.LiveDeployment.Spec.Template.Spec.Containers[0]
		targetContainer = matchedContainer.Name
	} else {
		for i := range in.LiveDeployment.Spec.Template.Spec.Containers {
			if in.LiveDeployment.Spec.Template.Spec.Containers[i].Name == targetContainer {
				matchedContainer = &in.LiveDeployment.Spec.Template.Spec.Containers[i]
				break
			}
		}
		if matchedContainer == nil {
			return nil, fmt.Errorf("target container %q not found in deployment %s", targetContainer, in.LiveDeployment.Name)
		}
	}

	header := in.Header
	if header.Namespace == "" {
		header.Namespace = in.LiveDeployment.Namespace
	}
	header.WorkloadKind = "Deployment"
	header.WorkloadName = in.LiveDeployment.Name

	_, depYAML, checksumIgnores, err := SanitizeDeployment(in.LiveDeployment, header)
	if err != nil {
		return nil, err
	}

	files := map[string]string{
		"deployment.yaml": depYAML,
	}
	resources := []string{"deployment.yaml"}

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
			if idx == 0 && svc.Name == in.LiveDeployment.Name {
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
			if idx == 0 && ing.Name == in.LiveDeployment.Name {
				fname = "ingress.yaml"
			}
		}
		files[fname] = ingYAML
		resources = append(resources, fname)
	}

	// 构造首同步零差异 patch：仅锚定目标容器当前真实镜像与当前副本数（HPA 托管时省略 replicas），
	// 不注入 restartedAt、不注入未存在的新 imagePullSecrets、不篡改已有 resources/env。
	patchMap := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name": in.LiveDeployment.Name,
		},
	}
	specMap := map[string]any{
		"template": map[string]any{
			"spec": map[string]any{
				"containers": []any{
					buildBrownfieldContainerPatch(matchedContainer),
				},
			},
		},
	}
	if !in.HPAManaged && in.LiveDeployment.Spec.Replicas != nil {
		specMap["replicas"] = *in.LiveDeployment.Spec.Replicas
	}
	patchMap["spec"] = specMap

	patchBytes, err := sigsyaml.Marshal(patchMap)
	if err != nil {
		return nil, fmt.Errorf("marshal initial patch: %w", err)
	}

	kust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
		Patches: []PatchEntry{{
			Target: &PatchTarget{
				Group:   "apps",
				Version: "v1",
				Kind:    "Deployment",
				Name:    in.LiveDeployment.Name,
			},
			Patch: strings.TrimRight(string(patchBytes), "\n"),
		}},
	}
	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return nil, fmt.Errorf("marshal kustomization.yaml: %w", err)
	}
	files["kustomization.yaml"] = RenderBanner(header) + string(kustBytes)

	rendered, err := RenderInMemory(files, true)
	if err != nil {
		return nil, err
	}
	renderedDep := rendered.PrimaryDeployment(in.LiveDeployment.Name)
	if renderedDep == nil {
		return nil, fmt.Errorf("rendered manifests missing Deployment %s", in.LiveDeployment.Name)
	}
	zeroDiff, diffText, err := VerifyZeroPodTemplateDiff(in.LiveDeployment, renderedDep)
	if err != nil {
		return nil, err
	}
	if !zeroDiff {
		return nil, fmt.Errorf("存量导入首同步零差异校验未通过（存在触发 Pod 重启风险）：\n%s", diffText)
	}

	return &BrownfieldOutput{
		Files:                  files,
		WorkloadName:           in.LiveDeployment.Name,
		TargetContainer:        targetContainer,
		CurrentImage:           matchedContainer.Image,
		ChecksumIgnorePointers: checksumIgnores,
		Rendered:               rendered,
	}, nil
}

func buildBrownfieldContainerPatch(c *corev1.Container) map[string]any {
	m := map[string]any{
		"name":  c.Name,
		"image": c.Image,
	}
	res := map[string]any{}
	if len(c.Resources.Requests) > 0 {
		reqs := map[string]any{}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			reqs["cpu"] = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			reqs["memory"] = q.String()
		}
		if len(reqs) > 0 {
			res["requests"] = reqs
		}
	}
	if len(c.Resources.Limits) > 0 {
		lims := map[string]any{}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			lims["cpu"] = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			lims["memory"] = q.String()
		}
		if len(lims) > 0 {
			res["limits"] = lims
		}
	}
	if len(res) > 0 {
		m["resources"] = res
	}
	return m
}

// CloneEnvManifests 从已有环境的清单集合克隆并生成新环境的原生清单（支持 Deployment / StatefulSet / CronJob，
// 替换 Namespace/Workload 名/横幅，剥离旧 restartedAt 与跨环境业务 secretRef）。
func CloneEnvManifests(sourceFiles map[string]string, in CloneEnvInput) (map[string]string, *RenderResult, error) {
	srcRendered, err := RenderInMemory(sourceFiles, false)
	if err != nil {
		return nil, nil, fmt.Errorf("解析源环境清单失败: %w", err)
	}
	ns := strings.TrimSpace(in.Header.Namespace)
	if ns == "" {
		return nil, nil, fmt.Errorf("target namespace is required")
	}

	var (
		workloadKind string
		oldName      string
		podTpl       *corev1.PodTemplateSpec
	)
	clonedDep := srcRendered.PrimaryDeployment("")
	clonedSts := srcRendered.PrimaryStatefulSet("")
	clonedCJ := srcRendered.PrimaryCronJob("")
	switch {
	case clonedDep != nil:
		clonedDep = clonedDep.DeepCopy()
		workloadKind = "Deployment"
		oldName = clonedDep.Name
		podTpl = &clonedDep.Spec.Template
	case clonedSts != nil:
		clonedSts = clonedSts.DeepCopy()
		workloadKind = "StatefulSet"
		oldName = clonedSts.Name
		podTpl = &clonedSts.Spec.Template
	case clonedCJ != nil:
		clonedCJ = clonedCJ.DeepCopy()
		workloadKind = "CronJob"
		oldName = clonedCJ.Name
		podTpl = &clonedCJ.Spec.JobTemplate.Spec.Template
	default:
		return nil, nil, fmt.Errorf("源环境清单未包含受支持的工作负载（Deployment/StatefulSet/CronJob）")
	}

	targetWorkload := strings.TrimSpace(in.TargetWorkloadName)
	if targetWorkload == "" {
		targetWorkload = strings.TrimSpace(in.Header.WorkloadName)
	}
	if targetWorkload == "" {
		targetWorkload = oldName
	}

	// 解析源环境 kustomization.yaml：提取 configMapGenerator、挂载方式与平台按环境注入的 secretRef。
	var srcKust KustomizationFile
	if rawKust := strings.TrimSpace(sourceFiles["kustomization.yaml"]); rawKust != "" {
		_ = sigsyaml.Unmarshal([]byte(rawKust), &srcKust)
	}
	srcMountPath, srcAsEnvFrom := extractConfigMountHints(&srcKust)
	patchedSecretRefs := extractPatchedSecretRefs(&srcKust)
	clonedGenerators, oldToNewCM, extraConfigFiles := cloneConfigMapGeneratorsForTarget(
		sourceFiles, &srcKust, oldName, targetWorkload, ns,
	)
	oldDefaultCM := defaultConfigMapName(oldName)

	// 1. 剥离已由源 kustomization 注入的托管 app-configs 卷/挂载，避免哈希 ConfigMap 名固化进基线清单。
	if srcMountPath != "" || len(oldToNewCM) > 0 {
		filteredVols := make([]corev1.Volume, 0, len(podTpl.Spec.Volumes))
		for _, v := range podTpl.Spec.Volumes {
			if srcMountPath != "" && v.Name == configVolumeName {
				continue
			}
			if v.ConfigMap != nil {
				for oldCM, newCM := range oldToNewCM {
					if matchesGeneratedConfigMapName(v.ConfigMap.Name, oldCM) {
						v.ConfigMap.Name = newCM
						break
					}
				}
			}
			filteredVols = append(filteredVols, v)
		}
		podTpl.Spec.Volumes = filteredVols
	}

	// 2. 清理各容器中的托管 app-configs volumeMount、跨环境平台 secretRef 与哈希化 configMapRef。
	cleanContainerRefs := func(containers []corev1.Container) {
		for i := range containers {
			if srcMountPath != "" && len(containers[i].VolumeMounts) > 0 {
				keptMounts := make([]corev1.VolumeMount, 0, len(containers[i].VolumeMounts))
				for _, vm := range containers[i].VolumeMounts {
					if vm.Name == configVolumeName {
						continue
					}
					keptMounts = append(keptMounts, vm)
				}
				containers[i].VolumeMounts = keptMounts
			}
			if len(containers[i].EnvFrom) > 0 {
				keptEnvFrom := make([]corev1.EnvFromSource, 0, len(containers[i].EnvFrom))
				for _, ef := range containers[i].EnvFrom {
					if ef.SecretRef != nil && patchedSecretRefs[ef.SecretRef.Name] {
						continue
					}
					if ef.ConfigMapRef != nil {
						if srcAsEnvFrom && matchesGeneratedConfigMapName(ef.ConfigMapRef.Name, oldDefaultCM) {
							continue
						}
						for oldCM, newCM := range oldToNewCM {
							if matchesGeneratedConfigMapName(ef.ConfigMapRef.Name, oldCM) {
								ef.ConfigMapRef.Name = newCM
								break
							}
						}
					}
					keptEnvFrom = append(keptEnvFrom, ef)
				}
				containers[i].EnvFrom = keptEnvFrom
			}
		}
	}
	cleanContainerRefs(podTpl.Spec.Containers)
	cleanContainerRefs(podTpl.Spec.InitContainers)

	if podTpl.Annotations != nil {
		delete(podTpl.Annotations, "kubectl.kubernetes.io/restartedAt")
		if len(podTpl.Annotations) == 0 {
			podTpl.Annotations = nil
		}
	}
	if in.PullSecretName == "" {
		podTpl.Spec.ImagePullSecrets = nil
	} else {
		podTpl.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: in.PullSecretName}}
	}

	targetContainer := strings.TrimSpace(in.TargetContainer)
	if targetContainer == "" && len(podTpl.Spec.Containers) > 0 {
		targetContainer = podTpl.Spec.Containers[0].Name
	}
	for i := range podTpl.Spec.Containers {
		if podTpl.Spec.Containers[i].Name == targetContainer && strings.TrimSpace(in.TargetImage) != "" {
			podTpl.Spec.Containers[i].Image = strings.TrimSpace(in.TargetImage)
		}
	}

	header := in.Header
	header.Namespace = ns
	header.WorkloadKind = workloadKind
	header.WorkloadName = targetWorkload

	var clonedSvcs []*corev1.Service
	for _, svc := range srcRendered.Services {
		cp := svc.DeepCopy()
		if cp.Name == oldName {
			cp.Name = targetWorkload
		}
		cp.Namespace = ns
		if oldName != targetWorkload && cp.Spec.Selector["app"] == oldName {
			cp.Spec.Selector["app"] = targetWorkload
		}
		clonedSvcs = append(clonedSvcs, cp)
	}
	var clonedIngs []*networkingv1.Ingress
	for _, ing := range srcRendered.Ingresses {
		cp := ing.DeepCopy()
		if cp.Name == oldName {
			cp.Name = targetWorkload
		}
		cp.Namespace = ns
		if oldName != targetWorkload {
			if cp.Spec.DefaultBackend != nil && cp.Spec.DefaultBackend.Service != nil && cp.Spec.DefaultBackend.Service.Name == oldName {
				cp.Spec.DefaultBackend.Service.Name = targetWorkload
			}
			for ri := range cp.Spec.Rules {
				if cp.Spec.Rules[ri].HTTP == nil {
					continue
				}
				for pi := range cp.Spec.Rules[ri].HTTP.Paths {
					sb := cp.Spec.Rules[ri].HTTP.Paths[pi].Backend.Service
					if sb != nil && sb.Name == oldName {
						sb.Name = targetWorkload
					}
				}
			}
		}
		clonedIngs = append(clonedIngs, cp)
	}

	var bfOut *BrownfieldOutput
	switch workloadKind {
	case "StatefulSet":
		clonedSts.Name = targetWorkload
		clonedSts.Namespace = ns
		if oldName != targetWorkload {
			if clonedSts.Labels != nil && clonedSts.Labels["app"] == oldName {
				clonedSts.Labels["app"] = targetWorkload
			}
			if clonedSts.Spec.Selector != nil && clonedSts.Spec.Selector.MatchLabels["app"] == oldName {
				clonedSts.Spec.Selector.MatchLabels["app"] = targetWorkload
			}
			if clonedSts.Spec.Template.Labels != nil && clonedSts.Spec.Template.Labels["app"] == oldName {
				clonedSts.Spec.Template.Labels["app"] = targetWorkload
			}
			if clonedSts.Spec.ServiceName == oldName {
				clonedSts.Spec.ServiceName = targetWorkload
			}
		}
		if in.HPAManaged {
			clonedSts.Spec.Replicas = nil
		} else if in.Replicas != nil {
			r := *in.Replicas
			clonedSts.Spec.Replicas = &r
		}
		bfOut, err = BuildBrownfieldStatefulSet(BrownfieldStatefulSetInput{
			Header:          header,
			LiveStatefulSet: clonedSts,
			Services:        clonedSvcs,
			Ingresses:       clonedIngs,
			TargetContainer: targetContainer,
			HPAManaged:      in.HPAManaged,
		})
	case "CronJob":
		clonedCJ.Name = targetWorkload
		clonedCJ.Namespace = ns
		if oldName != targetWorkload {
			if clonedCJ.Labels != nil && clonedCJ.Labels["app"] == oldName {
				clonedCJ.Labels["app"] = targetWorkload
			}
			if clonedCJ.Spec.JobTemplate.Spec.Template.Labels != nil && clonedCJ.Spec.JobTemplate.Spec.Template.Labels["app"] == oldName {
				clonedCJ.Spec.JobTemplate.Spec.Template.Labels["app"] = targetWorkload
			}
		}
		bfOut, err = BuildBrownfieldCronJob(BrownfieldCronJobInput{
			Header:          header,
			LiveCronJob:     clonedCJ,
			TargetContainer: targetContainer,
		})
	default:
		clonedDep.Name = targetWorkload
		clonedDep.Namespace = ns
		if oldName != targetWorkload {
			if clonedDep.Labels != nil && clonedDep.Labels["app"] == oldName {
				clonedDep.Labels["app"] = targetWorkload
			}
			if clonedDep.Spec.Selector != nil && clonedDep.Spec.Selector.MatchLabels["app"] == oldName {
				clonedDep.Spec.Selector.MatchLabels["app"] = targetWorkload
			}
			if clonedDep.Spec.Template.Labels != nil && clonedDep.Spec.Template.Labels["app"] == oldName {
				clonedDep.Spec.Template.Labels["app"] = targetWorkload
			}
		}
		if in.HPAManaged {
			clonedDep.Spec.Replicas = nil
		} else if in.Replicas != nil {
			r := *in.Replicas
			clonedDep.Spec.Replicas = &r
		}
		bfOut, err = BuildBrownfieldManifests(BrownfieldInput{
			Header:          header,
			LiveDeployment:  clonedDep,
			Services:        clonedSvcs,
			Ingresses:       clonedIngs,
			TargetContainer: targetContainer,
			HPAManaged:      in.HPAManaged,
		})
	}
	if err != nil {
		return nil, nil, err
	}

	group, version, kind, apiVersion := WorkloadGVK(workloadKind)
	needsRerender := false
	for relPath, content := range extraConfigFiles {
		bfOut.Files[relPath] = content
		needsRerender = true
	}
	if len(clonedGenerators) > 0 || len(srcKust.extra) > 0 {
		kust, err := parseOrInitKustomization(bfOut.Files)
		if err != nil {
			return nil, nil, err
		}
		kust.CopyExtraFrom(&srcKust)
		if len(clonedGenerators) > 0 {
			kust.ConfigMapGenerator = clonedGenerators
			if srcMountPath != "" || srcAsEnvFrom {
				if err := applyConfigMountPatch(
					&kust, group, version, kind, apiVersion,
					targetWorkload, targetContainer, defaultConfigMapName(targetWorkload),
					srcMountPath, srcAsEnvFrom, false,
				); err != nil {
					return nil, nil, err
				}
			}
		}
		newKustYAML, err := marshalKustomizationWithHeader(kust, header, kind, targetWorkload, ns)
		if err != nil {
			return nil, nil, err
		}
		bfOut.Files["kustomization.yaml"] = newKustYAML
		needsRerender = true
	}

	if ps := strings.TrimSpace(in.PullSecretName); ps != "" {
		kustYAML, rendered, _, err := ApplyPatchUpdate(bfOut.Files, PatchUpdateRequest{
			Header:          header,
			WorkloadKind:    kind,
			WorkloadName:    targetWorkload,
			TargetContainer: targetContainer,
			HPAManaged:      in.HPAManaged,
			PullSecretName:  &ps,
		})
		if err != nil {
			return nil, nil, err
		}
		bfOut.Files["kustomization.yaml"] = kustYAML
		return bfOut.Files, rendered, nil
	}
	if needsRerender {
		rendered, err := RenderInMemory(bfOut.Files, true)
		if err != nil {
			return nil, nil, fmt.Errorf("校验克隆目标环境清单渲染失败: %w", err)
		}
		return bfOut.Files, rendered, nil
	}
	return bfOut.Files, bfOut.Rendered, nil
}
