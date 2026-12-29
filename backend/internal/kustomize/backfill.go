package kustomize

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

// BackfillDriftManifests 执行「deployment.yaml + kustomization.yaml 双层协同漂移回填 + krusty 终态零差异校验」（§2 P0-1）。
func BackfillDriftManifests(existingFiles map[string]string, live *appsv1.Deployment, opts DriftBackfillOptions) (map[string]string, *RenderResult, string, error) {
	if live == nil {
		return nil, nil, "", fmt.Errorf("live deployment is nil")
	}
	return BackfillDriftWorkloadManifests(existingFiles, live, opts)
}

// BackfillDriftWorkloadManifests 支持 Deployment / StatefulSet / CronJob 的双层协同漂移回填 + krusty 终态零差异校验（§2 P0-1 & P2-15）。
func BackfillDriftWorkloadManifests(existingFiles map[string]string, live any, opts DriftBackfillOptions) (map[string]string, *RenderResult, string, error) {
	if live == nil {
		return nil, nil, "", fmt.Errorf("live workload is nil")
	}
	beforeYAML := ""
	if len(existingFiles) > 0 {
		if prev, err := RenderInMemory(existingFiles, false); err == nil {
			beforeYAML = prev.YAML
		}
	}

	var (
		workloadKind string
		workloadName string
		workloadNS   string
		fileName     string
		newYAML      string
		liveTpl      *corev1.PodTemplateSpec
		liveReplicas *int32
	)
	header := opts.Header
	switch obj := live.(type) {
	case *appsv1.Deployment:
		if obj == nil {
			return nil, nil, "", fmt.Errorf("live deployment is nil")
		}
		workloadKind, workloadName, workloadNS = "Deployment", obj.Name, obj.Namespace
		fileName = "deployment.yaml"
		if header.Namespace == "" {
			header.Namespace = workloadNS
		}
		header.WorkloadKind = workloadKind
		header.WorkloadName = workloadName
		var err error
		_, newYAML, _, err = SanitizeDeployment(obj, header)
		if err != nil {
			return nil, nil, "", err
		}
		liveTpl = &obj.Spec.Template
		liveReplicas = obj.Spec.Replicas
	case *appsv1.StatefulSet:
		if obj == nil {
			return nil, nil, "", fmt.Errorf("live statefulset is nil")
		}
		workloadKind, workloadName, workloadNS = "StatefulSet", obj.Name, obj.Namespace
		fileName = "statefulset.yaml"
		if header.Namespace == "" {
			header.Namespace = workloadNS
		}
		header.WorkloadKind = workloadKind
		header.WorkloadName = workloadName
		var err error
		_, newYAML, _, err = SanitizeStatefulSet(obj, header)
		if err != nil {
			return nil, nil, "", err
		}
		liveTpl = &obj.Spec.Template
		liveReplicas = obj.Spec.Replicas
	case *batchv1.CronJob:
		if obj == nil {
			return nil, nil, "", fmt.Errorf("live cronjob is nil")
		}
		workloadKind, workloadName, workloadNS = "CronJob", obj.Name, obj.Namespace
		fileName = "cronjob.yaml"
		if header.Namespace == "" {
			header.Namespace = workloadNS
		}
		header.WorkloadKind = workloadKind
		header.WorkloadName = workloadName
		var err error
		_, newYAML, _, err = SanitizeCronJob(obj, header)
		if err != nil {
			return nil, nil, "", err
		}
		liveTpl = &obj.Spec.JobTemplate.Spec.Template
	default:
		return nil, nil, "", fmt.Errorf("unsupported live workload type %T", live)
	}

	nextFiles := make(map[string]string, len(existingFiles)+2)
	for k, v := range existingFiles {
		nextFiles[k] = v
	}
	nextFiles[fileName] = newYAML

	// 同步重建主负载 patch 与 live 完全对齐（保留 kustomization.yaml 中伴生 resources / configMapGenerator / 非主负载 patches / 未知顶层键）
	var kust KustomizationFile
	if rawKust, ok := existingFiles["kustomization.yaml"]; ok && strings.TrimSpace(rawKust) != "" {
		_ = sigsyaml.Unmarshal([]byte(rawKust), &kust)
	}
	if kust.APIVersion == "" {
		kust.APIVersion = "kustomize.config.k8s.io/v1beta1"
	}
	if kust.Kind == "" {
		kust.Kind = "Kustomization"
	}
	if len(kust.Resources) == 0 {
		kust.Resources = defaultResourceList(nextFiles)
	}

	targetContainer := strings.TrimSpace(opts.TargetContainer)
	if targetContainer == "" && len(liveTpl.Spec.Containers) > 0 {
		targetContainer = liveTpl.Spec.Containers[0].Name
	}
	var matchedContainer *corev1.Container
	for i := range liveTpl.Spec.Containers {
		if liveTpl.Spec.Containers[i].Name == targetContainer {
			matchedContainer = &liveTpl.Spec.Containers[i]
			break
		}
	}
	if matchedContainer == nil && len(liveTpl.Spec.Containers) > 0 {
		matchedContainer = &liveTpl.Spec.Containers[0]
	}
	if matchedContainer == nil {
		return nil, nil, "", fmt.Errorf("live %s %s has no containers", strings.ToLower(workloadKind), workloadName)
	}

	group, version, kind, apiVersion := WorkloadGVK(workloadKind)
	tplSpecMap := map[string]any{
		"containers": []any{buildBrownfieldContainerPatch(matchedContainer)},
	}
	if len(liveTpl.Spec.ImagePullSecrets) > 0 {
		arr := make([]any, 0, len(liveTpl.Spec.ImagePullSecrets))
		for _, ps := range liveTpl.Spec.ImagePullSecrets {
			if ps.Name != "" {
				arr = append(arr, map[string]any{"name": ps.Name})
			}
		}
		if len(arr) > 0 {
			tplSpecMap["imagePullSecrets"] = arr
		}
	}
	tplMap := map[string]any{"spec": tplSpecMap}
	if ts, ok := liveTpl.Annotations["kubectl.kubernetes.io/restartedAt"]; ok && ts != "" {
		tplMap["metadata"] = map[string]any{
			"annotations": map[string]any{"kubectl.kubernetes.io/restartedAt": ts},
		}
	}

	var specMap map[string]any
	if kind == "CronJob" {
		specMap = map[string]any{
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": tplMap,
				},
			},
		}
	} else {
		specMap = map[string]any{"template": tplMap}
		if !opts.HPAManaged && liveReplicas != nil {
			specMap["replicas"] = *liveReplicas
		}
	}
	patchMap := map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": workloadName},
		"spec":       specMap,
	}

	patchBytes, err := sigsyaml.Marshal(patchMap)
	if err != nil {
		return nil, nil, "", err
	}
	entry := PatchEntry{
		Target: &PatchTarget{Group: group, Version: version, Kind: kind, Name: workloadName},
		Patch:  strings.TrimRight(string(patchBytes), "\n"),
	}
	replaced := false
	for i, p := range kust.Patches {
		if p.Target != nil && p.Target.Kind == kind && (p.Target.Name == workloadName || p.Target.Name == "") {
			kust.Patches[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		kust.Patches = append(kust.Patches, entry)
	}

	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return nil, nil, "", err
	}
	if strings.TrimSpace(header.EnvName) != "" || strings.TrimSpace(header.AppName) != "" {
		nextFiles["kustomization.yaml"] = RenderBanner(header) + string(kustBytes)
	} else {
		nextFiles["kustomization.yaml"] = string(kustBytes)
	}

	rendered, err := RenderInMemory(nextFiles, true)
	if err != nil {
		return nil, nil, "", err
	}

	var renderedTpl *corev1.PodTemplateSpec
	switch kind {
	case "StatefulSet":
		renderedSts := rendered.PrimaryStatefulSet(workloadName)
		if renderedSts == nil {
			return nil, nil, "", fmt.Errorf("rendered manifests missing StatefulSet %s", workloadName)
		}
		renderedTpl = &renderedSts.Spec.Template
	case "CronJob":
		renderedCJ := rendered.PrimaryCronJob(workloadName)
		if renderedCJ == nil {
			return nil, nil, "", fmt.Errorf("rendered manifests missing CronJob %s", workloadName)
		}
		renderedTpl = &renderedCJ.Spec.JobTemplate.Spec.Template
	default:
		renderedDep := rendered.PrimaryDeployment(workloadName)
		if renderedDep == nil {
			return nil, nil, "", fmt.Errorf("rendered manifests missing Deployment %s", workloadName)
		}
		renderedTpl = &renderedDep.Spec.Template
	}

	zeroDiff, podDiff, err := VerifyZeroPodTemplateSpecDiff(liveTpl, renderedTpl)
	if err != nil {
		return nil, nil, "", err
	}
	if !zeroDiff {
		return nil, nil, "", fmt.Errorf("漂移双层回填终态校验未达零差异：\n%s", podDiff)
	}

	label := EnvAppDir(header.EnvName, header.AppName) + "/rendered.yaml"
	diff := UnifiedDiff(label, beforeYAML, label, rendered.YAML)
	return nextFiles, rendered, diff, nil
}
