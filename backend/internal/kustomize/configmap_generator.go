package kustomize

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	sigsyaml "sigs.k8s.io/yaml"
)

const (
	configFilesDirPrefix = "configs/"
	configVolumeName     = "app-configs"
)

var validConfigFileNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ConfigFileItem configMapGenerator 托管的单条应用配置文件摘要。
type ConfigFileItem struct {
	Name          string `json:"name"`
	Content       string `json:"content"`
	ConfigMapName string `json:"config_map_name,omitempty"`
	MountPath     string `json:"mount_path,omitempty"`
	AsEnvFrom     bool   `json:"as_env_from,omitempty"`
}

// ConfigFileUpsertRequest 创建或更新受管配置文件（configs/<name> + configMapGenerator）请求。
type ConfigFileUpsertRequest struct {
	Header          HeaderMeta
	WorkloadKind    string
	WorkloadName    string
	TargetContainer string
	Name            string
	Content         string
	MountPath       string
	AsEnvFrom       bool
	// ClearMount 为 true 时显式清空既有 volumeMount 与 envFrom 挂载补丁；
	// 为 false 且 MountPath=="" && !AsEnvFrom 时保留既有挂载配置（纯更新内容不误删挂载）。
	ClearMount bool
}

// ConfigFileDeleteRequest 删除受管配置文件请求。
type ConfigFileDeleteRequest struct {
	Header          HeaderMeta
	WorkloadKind    string
	WorkloadName    string
	TargetContainer string
	Name            string
}

// ValidateConfigFileName 校验配置文件名合法且无路径穿越风险。
func ValidateConfigFileName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fmt.Errorf("配置文件名不能为空")
	}
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, "\\") || trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("配置文件名 %q 不允许包含路径分隔符或相对路径", name)
	}
	if !validConfigFileNameRe.MatchString(trimmed) {
		return "", fmt.Errorf("配置文件名 %q 仅允许字母、数字、点、下划线与连字符", name)
	}
	if len(trimmed) > 128 {
		return "", fmt.Errorf("配置文件名长度不得超过 128 字符")
	}
	return trimmed, nil
}

// ValidateConfigMountPath 校验配置文件挂载路径：为空表示未指定；非空时必须为干净的绝对路径，
// 禁止反斜杠、空字节、根目录 "/" 以及任何 ".." 路径穿越段。
func ValidateConfigMountPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\\\x00") {
		return "", fmt.Errorf("挂载路径 %q 包含非法字符", raw)
	}
	if !strings.HasPrefix(trimmed, "/") {
		return "", fmt.Errorf("挂载路径 %q 必须为以 / 开头的绝对路径", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("挂载路径 %q 不允许包含 .. 路径段", raw)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "/" {
		return "", fmt.Errorf("挂载路径不能为容器根目录 /")
	}
	return cleaned, nil
}

// ListConfigFiles 解析目录中的 configs/* 与 kustomization.yaml configMapGenerator 配置。
func ListConfigFiles(files map[string]string) ([]ConfigFileItem, error) {
	if len(files) == 0 {
		return []ConfigFileItem{}, nil
	}
	var kust KustomizationFile
	if kustRaw := strings.TrimSpace(files["kustomization.yaml"]); kustRaw != "" {
		if err := sigsyaml.Unmarshal([]byte(kustRaw), &kust); err != nil {
			return nil, fmt.Errorf("parse kustomization.yaml: %w", err)
		}
	}

	cmByFile := map[string]string{}
	for _, gen := range kust.ConfigMapGenerator {
		for _, f := range gen.Files {
			clean := strings.TrimLeft(path.Clean(strings.TrimSpace(f)), "/")
			if strings.HasPrefix(clean, configFilesDirPrefix) {
				cmByFile[strings.TrimPrefix(clean, configFilesDirPrefix)] = gen.Name
			}
		}
	}

	mountPath, asEnvFrom := extractConfigMountHints(&kust)

	names := make([]string, 0)
	for rel := range files {
		if !strings.HasPrefix(rel, configFilesDirPrefix) {
			continue
		}
		name := strings.TrimPrefix(rel, configFilesDirPrefix)
		if name == "" || strings.Contains(name, "/") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]ConfigFileItem, 0, len(names))
	for _, name := range names {
		out = append(out, ConfigFileItem{
			Name:          name,
			Content:       files[configFilesDirPrefix+name],
			ConfigMapName: cmByFile[name],
			MountPath:     mountPath,
			AsEnvFrom:     asEnvFrom,
		})
	}
	return out, nil
}

// UpsertConfigFile 写入/更新 configs/<name> 并同步 kustomization.yaml configMapGenerator 与可选挂载补丁，
// 强制通过 krusty 试渲染（自动生成内容哈希后缀并重写挂载引用），返回待写文件集合与最终渲染态 Diff。
func UpsertConfigFile(existingFiles map[string]string, req ConfigFileUpsertRequest) (map[string]string, *RenderResult, string, error) {
	if len(existingFiles) == 0 {
		return nil, nil, "", fmt.Errorf("existing manifest files are empty")
	}
	fileName, err := ValidateConfigFileName(req.Name)
	if err != nil {
		return nil, nil, "", err
	}
	baseInfo, err := extractBaselineWorkload(existingFiles, req.WorkloadKind)
	if err != nil {
		return nil, nil, "", err
	}
	beforeYAML := ""
	if prev, err := RenderInMemory(existingFiles, false); err == nil {
		beforeYAML = prev.YAML
	}

	workloadKind := strings.TrimSpace(req.WorkloadKind)
	if workloadKind == "" {
		workloadKind = baseInfo.Kind
	}
	group, version, kind, apiVersion := WorkloadGVK(workloadKind)
	workloadName := strings.TrimSpace(req.WorkloadName)
	if workloadName == "" {
		workloadName = baseInfo.Name
	}
	targetContainer := strings.TrimSpace(req.TargetContainer)
	if targetContainer == "" && len(baseInfo.Containers) > 0 {
		targetContainer = baseInfo.Containers[0].Name
	}

	kust, err := parseOrInitKustomization(existingFiles)
	if err != nil {
		return nil, nil, "", err
	}

	cmName := defaultConfigMapName(workloadName)
	relConfigPath := configFilesDirPrefix + fileName

	genIdx := -1
	for i := range kust.ConfigMapGenerator {
		if kust.ConfigMapGenerator[i].Name == cmName {
			genIdx = i
			break
		}
	}
	if genIdx < 0 {
		kust.ConfigMapGenerator = append(kust.ConfigMapGenerator, ConfigMapGeneratorArgs{
			Name:      cmName,
			Namespace: baseInfo.Namespace,
			Files:     []string{relConfigPath},
		})
	} else {
		if kust.ConfigMapGenerator[genIdx].Namespace == "" && baseInfo.Namespace != "" {
			kust.ConfigMapGenerator[genIdx].Namespace = baseInfo.Namespace
		}
		filesList := append([]string{}, kust.ConfigMapGenerator[genIdx].Files...)
		found := false
		for _, f := range filesList {
			if strings.TrimLeft(path.Clean(f), "/") == relConfigPath {
				found = true
				break
			}
		}
		if !found {
			filesList = append(filesList, relConfigPath)
		}
		sort.Strings(filesList)
		kust.ConfigMapGenerator[genIdx].Files = filesList
	}

	mountPath, err := ValidateConfigMountPath(req.MountPath)
	if err != nil {
		return nil, nil, "", err
	}
	if req.ClearMount && mountPath == "" && !req.AsEnvFrom {
		if err := applyConfigMountPatch(&kust, group, version, kind, apiVersion, workloadName, targetContainer, cmName, "", false, true); err != nil {
			return nil, nil, "", err
		}
	} else if mountPath != "" || req.AsEnvFrom {
		if err := applyConfigMountPatch(&kust, group, version, kind, apiVersion, workloadName, targetContainer, cmName, mountPath, req.AsEnvFrom, false); err != nil {
			return nil, nil, "", err
		}
	}

	newKustYAML, err := marshalKustomizationWithHeader(kust, req.Header, kind, workloadName, baseInfo.Namespace)
	if err != nil {
		return nil, nil, "", err
	}

	candidate := cloneFileMap(existingFiles)
	candidate[relConfigPath] = req.Content
	candidate["kustomization.yaml"] = newKustYAML

	rendered, err := RenderInMemory(candidate, true)
	if err != nil {
		return nil, nil, "", err
	}
	diff := UnifiedDiff(renderDiffLabel(req.Header), beforeYAML, renderDiffLabel(req.Header), rendered.YAML)
	return map[string]string{
		relConfigPath:        req.Content,
		"kustomization.yaml": newKustYAML,
	}, rendered, diff, nil
}

// DeleteConfigFile 从 configs/<name> 与 configMapGenerator 移除配置文件；若为最后一个文件，同时清理对应挂载补丁。
func DeleteConfigFile(existingFiles map[string]string, req ConfigFileDeleteRequest) (map[string]string, []string, *RenderResult, string, error) {
	if len(existingFiles) == 0 {
		return nil, nil, nil, "", fmt.Errorf("existing manifest files are empty")
	}
	fileName, err := ValidateConfigFileName(req.Name)
	if err != nil {
		return nil, nil, nil, "", err
	}
	baseInfo, err := extractBaselineWorkload(existingFiles, req.WorkloadKind)
	if err != nil {
		return nil, nil, nil, "", err
	}
	beforeYAML := ""
	if prev, err := RenderInMemory(existingFiles, false); err == nil {
		beforeYAML = prev.YAML
	}

	workloadKind := strings.TrimSpace(req.WorkloadKind)
	if workloadKind == "" {
		workloadKind = baseInfo.Kind
	}
	group, version, kind, apiVersion := WorkloadGVK(workloadKind)
	workloadName := strings.TrimSpace(req.WorkloadName)
	if workloadName == "" {
		workloadName = baseInfo.Name
	}
	targetContainer := strings.TrimSpace(req.TargetContainer)
	if targetContainer == "" && len(baseInfo.Containers) > 0 {
		targetContainer = baseInfo.Containers[0].Name
	}

	kust, err := parseOrInitKustomization(existingFiles)
	if err != nil {
		return nil, nil, nil, "", err
	}

	relConfigPath := configFilesDirPrefix + fileName
	cmName := defaultConfigMapName(workloadName)
	var remainingGens []ConfigMapGeneratorArgs
	removedConfigMap := false

	for _, gen := range kust.ConfigMapGenerator {
		var kept []string
		for _, f := range gen.Files {
			if strings.TrimLeft(path.Clean(f), "/") == relConfigPath {
				continue
			}
			kept = append(kept, f)
		}
		if len(kept) == 0 && len(gen.Literals) == 0 {
			if gen.Name == cmName {
				removedConfigMap = true
			}
			continue
		}
		gen.Files = kept
		remainingGens = append(remainingGens, gen)
	}
	kust.ConfigMapGenerator = remainingGens

	if removedConfigMap {
		if err := applyConfigMountPatch(&kust, group, version, kind, apiVersion, workloadName, targetContainer, cmName, "", false, true); err != nil {
			return nil, nil, nil, "", err
		}
	}

	newKustYAML, err := marshalKustomizationWithHeader(kust, req.Header, kind, workloadName, baseInfo.Namespace)
	if err != nil {
		return nil, nil, nil, "", err
	}

	candidate := cloneFileMap(existingFiles)
	delete(candidate, relConfigPath)
	candidate["kustomization.yaml"] = newKustYAML

	rendered, err := RenderInMemory(candidate, true)
	if err != nil {
		return nil, nil, nil, "", err
	}
	diff := UnifiedDiff(renderDiffLabel(req.Header), beforeYAML, renderDiffLabel(req.Header), rendered.YAML)
	return map[string]string{
		"kustomization.yaml": newKustYAML,
	}, []string{relConfigPath}, rendered, diff, nil
}

func defaultConfigMapName(workloadName string) string {
	base := strings.Trim(strings.ToLower(strings.TrimSpace(workloadName)), "-")
	if base == "" {
		base = "app"
	}
	name := base + "-config"
	if len(name) > MaxK8sNameLen {
		name = strings.TrimRight(base[:MaxK8sNameLen-len("-config")], "-") + "-config"
	}
	return name
}

func parseOrInitKustomization(existingFiles map[string]string) (KustomizationFile, error) {
	var kust KustomizationFile
	if kustRaw, exists := existingFiles["kustomization.yaml"]; exists && strings.TrimSpace(kustRaw) != "" {
		if err := ValidateKustomizationContract(kustRaw); err != nil {
			return kust, err
		}
		if err := sigsyaml.Unmarshal([]byte(kustRaw), &kust); err != nil {
			return kust, fmt.Errorf("parse kustomization.yaml: %w", err)
		}
	}
	if kust.APIVersion == "" {
		kust.APIVersion = "kustomize.config.k8s.io/v1beta1"
	}
	if kust.Kind == "" {
		kust.Kind = "Kustomization"
	}
	if len(kust.Resources) == 0 {
		kust.Resources = defaultResourceList(existingFiles)
	}
	return kust, nil
}

func marshalKustomizationWithHeader(kust KustomizationFile, header HeaderMeta, kind, workloadName, namespace string) (string, error) {
	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return "", fmt.Errorf("marshal kustomization.yaml: %w", err)
	}
	if header.WorkloadKind == "" {
		header.WorkloadKind = kind
	}
	if header.WorkloadName == "" {
		header.WorkloadName = workloadName
	}
	if header.Namespace == "" {
		header.Namespace = namespace
	}
	out := string(kustBytes)
	if strings.TrimSpace(header.EnvName) != "" || strings.TrimSpace(header.AppName) != "" {
		out = RenderBanner(header) + out
	}
	return out, nil
}

func cloneFileMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func renderDiffLabel(header HeaderMeta) string {
	if header.EnvName != "" && header.AppName != "" {
		return EnvAppDir(header.EnvName, header.AppName) + "/rendered.yaml"
	}
	return "rendered.yaml"
}

func extractPatchedSecretRefs(kust *KustomizationFile) map[string]bool {
	out := map[string]bool{}
	if kust == nil {
		return out
	}
	for _, p := range kust.Patches {
		if p.Patch == "" {
			continue
		}
		var obj map[string]any
		if err := sigsyaml.Unmarshal([]byte(p.Patch), &obj); err != nil {
			continue
		}
		spec, _ := obj["spec"].(map[string]any)
		var tpl map[string]any
		if jt, ok := spec["jobTemplate"].(map[string]any); ok {
			if js, ok := jt["spec"].(map[string]any); ok {
				tpl, _ = js["template"].(map[string]any)
			}
		} else {
			tpl, _ = spec["template"].(map[string]any)
		}
		tplSpec, _ := tpl["spec"].(map[string]any)
		containers, _ := tplSpec["containers"].([]any)
		for _, item := range containers {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if efs, ok := c["envFrom"].([]any); ok {
				for _, ef := range efs {
					if m, ok := ef.(map[string]any); ok {
						if sr, has := m["secretRef"].(map[string]any); has {
							if name := strings.TrimSpace(fmt.Sprint(sr["name"])); name != "" && name != "<nil>" {
								out[name] = true
							}
						}
					}
				}
			}
		}
	}
	return out
}

func matchesGeneratedConfigMapName(actual, base string) bool {
	if actual == "" || base == "" {
		return false
	}
	if actual == base {
		return true
	}
	return strings.HasPrefix(actual, base+"-") && len(actual) == len(base)+11
}

func cloneConfigMapGeneratorsForTarget(
	sourceFiles map[string]string,
	srcKust *KustomizationFile,
	oldWorkloadName, targetWorkloadName, targetNamespace string,
) ([]ConfigMapGeneratorArgs, map[string]string, map[string]string) {
	if srcKust == nil || len(srcKust.ConfigMapGenerator) == 0 {
		return nil, nil, nil
	}
	oldDefaultCM := defaultConfigMapName(oldWorkloadName)
	targetDefaultCM := defaultConfigMapName(targetWorkloadName)
	oldToNew := make(map[string]string, len(srcKust.ConfigMapGenerator))
	clonedGens := make([]ConfigMapGeneratorArgs, 0, len(srcKust.ConfigMapGenerator))
	extraFiles := map[string]string{}

	for _, gen := range srcKust.ConfigMapGenerator {
		oldCM := strings.TrimSpace(gen.Name)
		if oldCM == "" {
			continue
		}
		newCM := oldCM
		if oldCM == oldDefaultCM && oldWorkloadName != targetWorkloadName {
			newCM = targetDefaultCM
		}
		oldToNew[oldCM] = newCM

		cpGen := gen
		cpGen.Name = newCM
		cpGen.Namespace = targetNamespace
		if len(gen.Files) > 0 {
			cpGen.Files = append([]string(nil), gen.Files...)
			for _, f := range gen.Files {
				clean := strings.TrimLeft(path.Clean(strings.TrimSpace(f)), "/")
				if clean != "" {
					if content, ok := sourceFiles[clean]; ok {
						extraFiles[clean] = content
					}
				}
			}
		}
		if len(gen.Literals) > 0 {
			cpGen.Literals = append([]string(nil), gen.Literals...)
		}
		clonedGens = append(clonedGens, cpGen)
	}
	return clonedGens, oldToNew, extraFiles
}

func extractConfigMountHints(kust *KustomizationFile) (mountPath string, asEnvFrom bool) {
	for _, p := range kust.Patches {
		if p.Patch == "" {
			continue
		}
		var obj map[string]any
		if err := sigsyaml.Unmarshal([]byte(p.Patch), &obj); err != nil {
			continue
		}
		spec, _ := obj["spec"].(map[string]any)
		var tpl map[string]any
		if jt, ok := spec["jobTemplate"].(map[string]any); ok {
			if js, ok := jt["spec"].(map[string]any); ok {
				tpl, _ = js["template"].(map[string]any)
			}
		} else {
			tpl, _ = spec["template"].(map[string]any)
		}
		tplSpec, _ := tpl["spec"].(map[string]any)
		containers, _ := tplSpec["containers"].([]any)
		for _, item := range containers {
			c, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if vms, ok := c["volumeMounts"].([]any); ok {
				for _, vm := range vms {
					if m, ok := vm.(map[string]any); ok && fmt.Sprint(m["name"]) == configVolumeName {
						mountPath = fmt.Sprint(m["mountPath"])
					}
				}
			}
			if efs, ok := c["envFrom"].([]any); ok {
				for _, ef := range efs {
					if m, ok := ef.(map[string]any); ok {
						if _, hasCM := m["configMapRef"]; hasCM {
							asEnvFrom = true
						}
					}
				}
			}
		}
	}
	return mountPath, asEnvFrom
}

func applyConfigMountPatch(
	kust *KustomizationFile,
	group, version, kind, apiVersion, workloadName, targetContainer, cmName, mountPath string,
	asEnvFrom bool,
	removeAll bool,
) error {
	existingIdx := -1
	var patchObj map[string]any
	for i, p := range kust.Patches {
		if p.Target != nil && p.Target.Kind == kind && (p.Target.Name == workloadName || p.Target.Name == "") && p.Patch != "" {
			existingIdx = i
			_ = sigsyaml.Unmarshal([]byte(p.Patch), &patchObj)
			break
		}
	}
	if patchObj == nil {
		if removeAll {
			return nil
		}
		patchObj = map[string]any{}
	}
	patchObj["apiVersion"] = apiVersion
	patchObj["kind"] = kind
	metaMap := ensureMap(patchObj, "metadata")
	metaMap["name"] = workloadName
	specMap := ensureMap(patchObj, "spec")

	var tplMap map[string]any
	if kind == "CronJob" {
		jobTpl := ensureMap(specMap, "jobTemplate")
		jobSpec := ensureMap(jobTpl, "spec")
		tplMap = ensureMap(jobSpec, "template")
	} else {
		tplMap = ensureMap(specMap, "template")
	}
	tplSpec := ensureMap(tplMap, "spec")
	containerPatch := findOrCreateContainerPatch(tplSpec, targetContainer)

	// 1. Volume & VolumeMount
	existingVols, _ := tplSpec["volumes"].([]any)
	filteredVols := make([]any, 0, len(existingVols)+1)
	for _, v := range existingVols {
		if m, ok := v.(map[string]any); ok && fmt.Sprint(m["name"]) == configVolumeName {
			continue
		}
		filteredVols = append(filteredVols, v)
	}
	existingMounts, _ := containerPatch["volumeMounts"].([]any)
	filteredMounts := make([]any, 0, len(existingMounts)+1)
	for _, vm := range existingMounts {
		if m, ok := vm.(map[string]any); ok && fmt.Sprint(m["name"]) == configVolumeName {
			continue
		}
		filteredMounts = append(filteredMounts, vm)
	}
	if !removeAll && mountPath != "" {
		filteredVols = append(filteredVols, map[string]any{
			"name": configVolumeName,
			"configMap": map[string]any{
				"name": cmName,
			},
		})
		filteredMounts = append(filteredMounts, map[string]any{
			"name":      configVolumeName,
			"mountPath": mountPath,
		})
	}
	if len(filteredVols) == 0 {
		delete(tplSpec, "volumes")
	} else {
		tplSpec["volumes"] = filteredVols
	}
	if len(filteredMounts) == 0 {
		delete(containerPatch, "volumeMounts")
	} else {
		containerPatch["volumeMounts"] = filteredMounts
	}

	// 2. envFrom configMapRef（保留已有 secretRef）
	existingEnvFrom, _ := containerPatch["envFrom"].([]any)
	filteredEnvFrom := make([]any, 0, len(existingEnvFrom)+1)
	for _, ef := range existingEnvFrom {
		if m, ok := ef.(map[string]any); ok {
			if cmRef, has := m["configMapRef"].(map[string]any); has && fmt.Sprint(cmRef["name"]) == cmName {
				continue
			}
		}
		filteredEnvFrom = append(filteredEnvFrom, ef)
	}
	if !removeAll && asEnvFrom {
		filteredEnvFrom = append(filteredEnvFrom, map[string]any{
			"configMapRef": map[string]any{"name": cmName},
		})
	}
	if len(filteredEnvFrom) == 0 {
		delete(containerPatch, "envFrom")
	} else {
		containerPatch["envFrom"] = filteredEnvFrom
	}

	patchBytes, err := sigsyaml.Marshal(patchObj)
	if err != nil {
		return fmt.Errorf("marshal config mount patch: %w", err)
	}
	entry := PatchEntry{
		Target: &PatchTarget{
			Group:   group,
			Version: version,
			Kind:    kind,
			Name:    workloadName,
		},
		Patch: strings.TrimRight(string(patchBytes), "\n"),
	}
	if existingIdx >= 0 {
		kust.Patches[existingIdx] = entry
	} else {
		kust.Patches = append(kust.Patches, entry)
	}
	return nil
}
