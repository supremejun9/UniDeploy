package kustomize

import (
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	sigsyaml "sigs.k8s.io/yaml"
)

// ApplyPatchUpdate 在保留基线工作负载清单与 kustomization.yaml 其他配置（含未知顶层键）的前提下，
// 安全更新主工作负载 Strategic Merge Patch，并在返回前执行 krusty 试渲染校验与最终渲染态 Unified Diff 计算。
func ApplyPatchUpdate(existingFiles map[string]string, req PatchUpdateRequest) (string, *RenderResult, string, error) {
	if len(existingFiles) == 0 {
		return "", nil, "", fmt.Errorf("existing manifest files are empty")
	}
	baseInfo, err := extractBaselineWorkload(existingFiles, req.WorkloadKind)
	if err != nil {
		return "", nil, "", err
	}

	beforeYAML := ""
	if prevRendered, err := RenderInMemory(existingFiles, false); err == nil {
		beforeYAML = prevRendered.YAML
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
	if workloadName == "" {
		return "", nil, "", fmt.Errorf("workload name is empty")
	}

	targetContainer := strings.TrimSpace(req.TargetContainer)
	var baseContainer *corev1.Container
	if len(baseInfo.Containers) == 0 {
		return "", nil, "", fmt.Errorf("baseline %s has no containers", kind)
	}
	if targetContainer == "" {
		baseContainer = &baseInfo.Containers[0]
		targetContainer = baseContainer.Name
	} else {
		for i := range baseInfo.Containers {
			if baseInfo.Containers[i].Name == targetContainer {
				baseContainer = &baseInfo.Containers[i]
				break
			}
		}
		if baseContainer == nil {
			return "", nil, "", fmt.Errorf("target container %q not found in baseline %s", targetContainer, baseInfo.FileName)
		}
	}

	// 明文敏感环境变量护栏（§1.3 铁律 8）
	for _, e := range req.Envs {
		if !e.Delete {
			if err := ValidatePlaintextEnv(e.Name, e.Value); err != nil {
				return "", nil, "", err
			}
		}
	}

	var kust KustomizationFile
	if kustRaw, exists := existingFiles["kustomization.yaml"]; exists && strings.TrimSpace(kustRaw) != "" {
		if err := ValidateKustomizationContract(kustRaw); err != nil {
			return "", nil, "", err
		}
		if err := sigsyaml.Unmarshal([]byte(kustRaw), &kust); err != nil {
			return "", nil, "", fmt.Errorf("parse kustomization.yaml: %w", err)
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

	// 查找已有的主工作负载 patch（保留其他自定义资源的非主负载 patches）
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
		patchObj = map[string]any{}
	}
	patchObj["apiVersion"] = apiVersion
	patchObj["kind"] = kind
	metaMap := ensureMap(patchObj, "metadata")
	metaMap["name"] = workloadName
	specMap := ensureMap(patchObj, "spec")

	// 1. 副本数与 HPA 免管规则（§1.3 铁律 7；CronJob 无 replicas 字段）
	if kind == "CronJob" {
		delete(specMap, "replicas")
	} else if req.HPAManaged {
		delete(specMap, "replicas")
	} else if req.Replicas != nil {
		specMap["replicas"] = *req.Replicas
	}

	var tplMap map[string]any
	if kind == "CronJob" {
		jobTpl := ensureMap(specMap, "jobTemplate")
		jobSpec := ensureMap(jobTpl, "spec")
		tplMap = ensureMap(jobSpec, "template")
	} else {
		tplMap = ensureMap(specMap, "template")
	}
	if req.RestartedAt != nil {
		ts := strings.TrimSpace(*req.RestartedAt)
		tplMeta := ensureMap(tplMap, "metadata")
		ann := ensureMap(tplMeta, "annotations")
		if ts == "" {
			delete(ann, "kubectl.kubernetes.io/restartedAt")
		} else {
			ann["kubectl.kubernetes.io/restartedAt"] = ts
		}
		cleanupEmptyNestedMaps(tplMeta, "annotations")
		cleanupEmptyNestedMaps(tplMap, "metadata")
	}

	tplSpec := ensureMap(tplMap, "spec")

	// 2. imagePullSecrets（仅在显式绑定时写入）
	if req.PullSecretName != nil {
		ps := strings.TrimSpace(*req.PullSecretName)
		if ps == "" {
			delete(tplSpec, "imagePullSecrets")
		} else {
			tplSpec["imagePullSecrets"] = []any{
				map[string]any{"name": ps},
			}
		}
	}

	// 3. 定位/创建目标主容器 patch map
	containerPatch := findOrCreateContainerPatch(tplSpec, targetContainer)
	if req.Image != nil {
		containerPatch["image"] = strings.TrimSpace(*req.Image)
	} else if _, hasImg := containerPatch["image"]; !hasImg && baseContainer.Image != "" {
		containerPatch["image"] = baseContainer.Image
	}

	// 4. 成对资源 requests & limits + 置空显式输出 null（§1.3 铁律 3 & §2 P0-4）
	if req.Resources != nil {
		if err := applyResourceQuotaPatch(containerPatch, baseContainer, req.Resources); err != nil {
			return "", nil, "", err
		}
	}

	// 5. envFrom secretRef 引用列表（Git 仅存引用名，绝不存明文；保留已有 configMapRef）
	if req.SecretRefs != nil {
		refs := *req.SecretRefs
		existingEnvFrom, _ := containerPatch["envFrom"].([]any)
		preserved := make([]any, 0, len(existingEnvFrom)+len(refs))
		for _, ef := range existingEnvFrom {
			if m, ok := ef.(map[string]any); ok {
				if _, isSec := m["secretRef"]; isSec {
					continue
				}
			}
			preserved = append(preserved, ef)
		}
		for _, ref := range refs {
			if name := strings.TrimSpace(ref); name != "" {
				preserved = append(preserved, map[string]any{
					"secretRef": map[string]any{"name": name},
				})
			}
		}
		if len(preserved) == 0 {
			delete(containerPatch, "envFrom")
		} else {
			containerPatch["envFrom"] = preserved
		}
	}

	// 6. 普通环境变量增改删（自动处理 valueFrom: null 互斥清除与基线 $patch: delete）
	if req.Envs != nil || req.ReplaceAllLiteralEnvs {
		applyEnvOverrides(containerPatch, baseContainer, req.Envs, req.ReplaceAllLiteralEnvs)
	}

	// 7. ReadinessProbe（仅当 req.ReadinessProbe != nil 时修改；nil 严格保持基线探针不被误擦除）
	if req.ReadinessProbe != nil {
		if req.ReadinessProbe.Enabled {
			defaultPort := int32(8080)
			if len(baseContainer.Ports) > 0 && baseContainer.Ports[0].ContainerPort > 0 {
				defaultPort = baseContainer.Ports[0].ContainerPort
			}
			probe := buildK8sProbe(req.ReadinessProbe, defaultPort)
			var probeMap map[string]any
			rawProbe, err := sigsyaml.Marshal(probe)
			if err != nil {
				return "", nil, "", err
			}
			if err := sigsyaml.Unmarshal(rawProbe, &probeMap); err != nil {
				return "", nil, "", err
			}
			prevProbePatch, _ := containerPatch["readinessProbe"].(map[string]any)
			for _, handlerKey := range []string{"httpGet", "tcpSocket", "exec", "grpc"} {
				if _, active := probeMap[handlerKey]; active {
					continue
				}
				hadInBase := baseContainer.ReadinessProbe != nil && ((handlerKey == "httpGet" && baseContainer.ReadinessProbe.HTTPGet != nil) ||
					(handlerKey == "tcpSocket" && baseContainer.ReadinessProbe.TCPSocket != nil) ||
					(handlerKey == "exec" && baseContainer.ReadinessProbe.Exec != nil) ||
					(handlerKey == "grpc" && baseContainer.ReadinessProbe.GRPC != nil))
				_, hadInPatch := prevProbePatch[handlerKey]
				if hadInBase || hadInPatch {
					probeMap[handlerKey] = nil
				}
			}
			containerPatch["readinessProbe"] = probeMap
		} else if baseContainer.ReadinessProbe != nil {
			containerPatch["readinessProbe"] = nil
		} else {
			delete(containerPatch, "readinessProbe")
		}
	}

	patchBytes, err := sigsyaml.Marshal(patchObj)
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal workload patch: %w", err)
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

	kustBytes, err := sigsyaml.Marshal(kust)
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal kustomization.yaml: %w", err)
	}
	header := req.Header
	if header.WorkloadKind == "" {
		header.WorkloadKind = kind
	}
	if header.WorkloadName == "" {
		header.WorkloadName = workloadName
	}
	if header.Namespace == "" {
		header.Namespace = baseInfo.Namespace
	}

	newKustYAML := string(kustBytes)
	if strings.TrimSpace(header.EnvName) != "" || strings.TrimSpace(header.AppName) != "" {
		newKustYAML = RenderBanner(header) + newKustYAML
	}

	candidateFiles := make(map[string]string, len(existingFiles))
	for k, v := range existingFiles {
		candidateFiles[k] = v
	}
	candidateFiles["kustomization.yaml"] = newKustYAML

	// 写入前强制 krusty 内存试渲染门禁（§1.3 铁律 5）
	rendered, err := RenderInMemory(candidateFiles, true)
	if err != nil {
		return "", nil, "", err
	}

	label := EnvAppDir(header.EnvName, header.AppName) + "/rendered.yaml"
	if header.EnvName == "" || header.AppName == "" {
		label = "rendered.yaml"
	}
	diff := UnifiedDiff(label, beforeYAML, label, rendered.YAML)
	return newKustYAML, rendered, diff, nil
}

// InspectManifests 经 krusty 渲染目录并提取结构化运行配置摘要（供详情页、运行配置抽屉与跨环境比对直接消费）。
func InspectManifests(files map[string]string, workloadName, targetContainer string) (*ManifestSummary, error) {
	rendered, err := RenderInMemory(files, false)
	if err != nil {
		return nil, err
	}

	var (
		wKind      string
		wName      string
		wNS        string
		wTpl       corev1.PodTemplateSpec
		replicas   int32 = 1
		hpaManaged bool
		schedule   string
	)
	switch {
	case rendered.PrimaryDeployment(workloadName) != nil:
		dep := rendered.PrimaryDeployment(workloadName)
		wKind, wName, wNS, wTpl = "Deployment", dep.Name, dep.Namespace, dep.Spec.Template
		hpaManaged = dep.Spec.Replicas == nil
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
	case rendered.PrimaryStatefulSet(workloadName) != nil:
		sts := rendered.PrimaryStatefulSet(workloadName)
		wKind, wName, wNS, wTpl = "StatefulSet", sts.Name, sts.Namespace, sts.Spec.Template
		hpaManaged = sts.Spec.Replicas == nil
		if sts.Spec.Replicas != nil {
			replicas = *sts.Spec.Replicas
		}
	case rendered.PrimaryCronJob(workloadName) != nil:
		cj := rendered.PrimaryCronJob(workloadName)
		wKind, wName, wNS, wTpl = "CronJob", cj.Name, cj.Namespace, cj.Spec.JobTemplate.Spec.Template
		replicas = 0
		hpaManaged = false
		schedule = cj.Spec.Schedule
	default:
		return nil, fmt.Errorf("渲染产物未找到目标工作负载（Deployment/StatefulSet/CronJob）")
	}

	tc := strings.TrimSpace(targetContainer)
	if tc == "" && len(wTpl.Spec.Containers) > 0 {
		tc = wTpl.Spec.Containers[0].Name
	}

	var pullSecrets []string
	for _, ps := range wTpl.Spec.ImagePullSecrets {
		if ps.Name != "" {
			pullSecrets = append(pullSecrets, ps.Name)
		}
	}

	var targetImage string
	var targetProbe *ProbeSpec
	containers := make([]ContainerSummary, 0, len(wTpl.Spec.Containers))
	for _, c := range wTpl.Spec.Containers {
		cs := ContainerSummary{
			Name:     c.Name,
			Image:    c.Image,
			IsTarget: c.Name == tc,
		}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			cs.CPURequest = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			cs.MemoryRequest = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			cs.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			cs.MemoryLimit = q.String()
		}
		for _, ef := range c.EnvFrom {
			if ef.SecretRef != nil && ef.SecretRef.Name != "" {
				cs.SecretRefs = append(cs.SecretRefs, ef.SecretRef.Name)
			}
		}
		for _, e := range c.Env {
			es := EnvVarSummary{Name: e.Name, Value: e.Value}
			if e.ValueFrom != nil {
				switch {
				case e.ValueFrom.SecretKeyRef != nil:
					es.RefType = "secretKeyRef"
					es.RefName = e.ValueFrom.SecretKeyRef.Name
					es.RefKey = e.ValueFrom.SecretKeyRef.Key
				case e.ValueFrom.ConfigMapKeyRef != nil:
					es.RefType = "configMapKeyRef"
					es.RefName = e.ValueFrom.ConfigMapKeyRef.Name
					es.RefKey = e.ValueFrom.ConfigMapKeyRef.Key
				case e.ValueFrom.FieldRef != nil:
					es.RefType = "fieldRef"
					es.RefKey = e.ValueFrom.FieldRef.FieldPath
				case e.ValueFrom.ResourceFieldRef != nil:
					es.RefType = "resourceFieldRef"
					es.RefKey = e.ValueFrom.ResourceFieldRef.Resource
				}
			}
			cs.Envs = append(cs.Envs, es)
		}
		if c.Name == tc {
			targetImage = c.Image
			targetProbe = extractProbeSpec(c.ReadinessProbe)
		}
		containers = append(containers, cs)
	}

	return &ManifestSummary{
		WorkloadKind:    wKind,
		WorkloadName:    wName,
		Namespace:       wNS,
		TargetContainer: tc,
		Image:           targetImage,
		Replicas:        replicas,
		HPAManaged:      hpaManaged,
		Schedule:        schedule,
		RestartedAt:     wTpl.Annotations["kubectl.kubernetes.io/restartedAt"],
		PullSecrets:     pullSecrets,
		Containers:      containers,
		ReadinessProbe:  targetProbe,
		Services:        SummarizeServices(rendered.Services),
		Ingresses:       SummarizeIngresses(rendered.Ingresses),
		RenderedYAML:    rendered.YAML,
		PodLabels:       cloneStringMap(wTpl.Labels),
	}, nil
}

// SummarizeServices 提取 Service 端口摘要列表（供 krusty 渲染与现网 K8s 访问入口兜底共用）。
func SummarizeServices(services []*corev1.Service) []ServicePortSummary {
	var out []ServicePortSummary
	for _, svc := range services {
		if svc == nil {
			continue
		}
		t := string(svc.Spec.Type)
		if t == "" {
			t = string(corev1.ServiceTypeClusterIP)
		}
		for _, p := range svc.Spec.Ports {
			proto := string(p.Protocol)
			if proto == "" {
				proto = "TCP"
			}
			out = append(out, ServicePortSummary{
				ServiceName: svc.Name,
				Type:        t,
				Port:        p.Port,
				TargetPort:  p.TargetPort.String(),
				Protocol:    proto,
				Source:      "gitops",
			})
		}
	}
	return out
}

// SummarizeIngresses 提取 Ingress 域名路由摘要列表（供 krusty 渲染与现网 K8s 访问入口兜底共用）。
func SummarizeIngresses(ingresses []*networkingv1.Ingress) []IngressHostSummary {
	var out []IngressHostSummary
	for _, ing := range ingresses {
		if ing == nil {
			continue
		}
		tlsHosts := map[string]bool{}
		for _, t := range ing.Spec.TLS {
			for _, h := range t.Hosts {
				tlsHosts[h] = true
			}
		}
		for _, r := range ing.Spec.Rules {
			if r.HTTP == nil {
				out = append(out, IngressHostSummary{
					IngressName: ing.Name,
					Host:        r.Host,
					Path:        "/",
					TLS:         tlsHosts[r.Host],
					Source:      "gitops",
				})
				continue
			}
			for _, p := range r.HTTP.Paths {
				out = append(out, IngressHostSummary{
					IngressName: ing.Name,
					Host:        r.Host,
					Path:        p.Path,
					TLS:         tlsHosts[r.Host],
					Source:      "gitops",
				})
			}
		}
	}
	return out
}

func extractProbeSpec(p *corev1.Probe) *ProbeSpec {
	if p == nil {
		return nil
	}
	out := &ProbeSpec{
		Enabled:             true,
		InitialDelaySeconds: p.InitialDelaySeconds,
		PeriodSeconds:       p.PeriodSeconds,
	}
	if p.HTTPGet != nil {
		out.Type = "http"
		out.Path = p.HTTPGet.Path
		if p.HTTPGet.Scheme != "" {
			out.Scheme = string(p.HTTPGet.Scheme)
		}
		if p.HTTPGet.Port.Type == intstr.String && strings.TrimSpace(p.HTTPGet.Port.StrVal) != "" {
			out.PortName = strings.TrimSpace(p.HTTPGet.Port.StrVal)
		} else {
			out.Port = p.HTTPGet.Port.IntVal
		}
		return out
	}
	if p.TCPSocket != nil {
		out.Type = "tcp"
		if p.TCPSocket.Port.Type == intstr.String && strings.TrimSpace(p.TCPSocket.Port.StrVal) != "" {
			out.PortName = strings.TrimSpace(p.TCPSocket.Port.StrVal)
		} else {
			out.Port = p.TCPSocket.Port.IntVal
		}
		return out
	}
	if p.Exec != nil {
		out.Type = "exec"
		out.Command = append([]string(nil), p.Exec.Command...)
		return out
	}
	if p.GRPC != nil {
		out.Type = "grpc"
		out.Port = p.GRPC.Port
		if p.GRPC.Service != nil {
			out.Service = *p.GRPC.Service
		}
		return out
	}
	return out
}

func applyResourceQuotaPatch(containerPatch map[string]any, baseContainer *corev1.Container, rq *ResourceQuotaPatch) error {
	resMap := ensureMap(containerPatch, "resources")
	reqsMap := ensureMap(resMap, "requests")
	limsMap := ensureMap(resMap, "limits")

	_, baseHasCPUReq := baseContainer.Resources.Requests[corev1.ResourceCPU]
	_, baseHasMemReq := baseContainer.Resources.Requests[corev1.ResourceMemory]
	_, baseHasCPULim := baseContainer.Resources.Limits[corev1.ResourceCPU]
	_, baseHasMemLim := baseContainer.Resources.Limits[corev1.ResourceMemory]

	if err := applySingleQuantity(reqsMap, "cpu", rq.CPURequest, baseHasCPUReq); err != nil {
		return fmt.Errorf("invalid cpu_request: %w", err)
	}
	if err := applySingleQuantity(reqsMap, "memory", rq.MemoryRequest, baseHasMemReq); err != nil {
		return fmt.Errorf("invalid memory_request: %w", err)
	}
	if err := applySingleQuantity(limsMap, "cpu", rq.CPULimit, baseHasCPULim); err != nil {
		return fmt.Errorf("invalid cpu_limit: %w", err)
	}
	if err := applySingleQuantity(limsMap, "memory", rq.MemoryLimit, baseHasMemLim); err != nil {
		return fmt.Errorf("invalid memory_limit: %w", err)
	}

	cleanupEmptyNestedMaps(resMap, "requests")
	cleanupEmptyNestedMaps(resMap, "limits")
	cleanupEmptyNestedMaps(containerPatch, "resources")
	return nil
}

func applySingleQuantity(target map[string]any, key string, val *string, existsInBaseline bool) error {
	if val == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*val)
	if trimmed == "" {
		// 若基线中已存在该配额，必须显式输出 key: null 以通过 Strategic Merge Patch 删除基线值（§1.3 铁律 3）
		if existsInBaseline {
			target[key] = nil
		} else {
			delete(target, key)
		}
		return nil
	}
	if _, err := resource.ParseQuantity(trimmed); err != nil {
		return err
	}
	target[key] = trimmed
	return nil
}

func applyEnvOverrides(containerPatch map[string]any, baseContainer *corev1.Container, overrides []EnvOverride, replaceAllLiterals bool) {
	baseHasKey := map[string]bool{}
	baseHasValueFrom := map[string]bool{}
	baseIsLiteral := map[string]bool{}
	for _, e := range baseContainer.Env {
		baseHasKey[e.Name] = true
		if e.ValueFrom != nil {
			baseHasValueFrom[e.Name] = true
		} else {
			baseIsLiteral[e.Name] = true
		}
	}

	existingOrder := []string{}
	existingItems := map[string]map[string]any{}
	if rawList, ok := containerPatch["env"].([]any); ok {
		for _, item := range rawList {
			if m, ok := item.(map[string]any); ok {
				name := strings.TrimSpace(fmt.Sprint(m["name"]))
				if name != "" {
					existingOrder = append(existingOrder, name)
					existingItems[name] = m
				}
			}
		}
	}

	seenInInput := map[string]bool{}
	for _, ov := range overrides {
		name := strings.TrimSpace(ov.Name)
		if name == "" {
			continue
		}
		seenInInput[name] = true
		if _, existed := existingItems[name]; !existed {
			existingOrder = append(existingOrder, name)
		}
		if ov.Delete {
			if baseHasKey[name] {
				existingItems[name] = map[string]any{
					"name":   name,
					"$patch": "delete",
				}
			} else {
				delete(existingItems, name)
			}
			continue
		}
		item := map[string]any{
			"name":  name,
			"value": ov.Value,
		}
		// §1.3 铁律 3：若基线中同名变量原本使用 valueFrom，切换为字面值时必须显式输出 valueFrom: null，
		// 否则 K8s 校验报 422 may not specify more than 1 of value, valueFrom。
		if baseHasValueFrom[name] {
			item["valueFrom"] = nil
		}
		existingItems[name] = item
	}

	if replaceAllLiterals {
		for _, name := range existingOrder {
			if seenInInput[name] {
				continue
			}
			if m, ok := existingItems[name]; ok {
				if _, isDel := m["$patch"]; !isDel {
					if baseHasKey[name] {
						existingItems[name] = map[string]any{"name": name, "$patch": "delete"}
					} else {
						delete(existingItems, name)
					}
				}
			}
		}
		baseKeys := make([]string, 0, len(baseIsLiteral))
		for k := range baseIsLiteral {
			baseKeys = append(baseKeys, k)
		}
		sort.Strings(baseKeys)
		for _, k := range baseKeys {
			if seenInInput[k] {
				continue
			}
			if _, exists := existingItems[k]; !exists {
				existingOrder = append(existingOrder, k)
			}
			existingItems[k] = map[string]any{
				"name":   k,
				"$patch": "delete",
			}
		}
	}

	finalEnv := make([]any, 0, len(existingOrder))
	emitted := map[string]bool{}
	for _, name := range existingOrder {
		if emitted[name] {
			continue
		}
		if item, ok := existingItems[name]; ok {
			emitted[name] = true
			finalEnv = append(finalEnv, item)
		}
	}
	if len(finalEnv) == 0 {
		delete(containerPatch, "env")
	} else {
		containerPatch["env"] = finalEnv
	}
}

func findOrCreateContainerPatch(tplSpec map[string]any, targetContainer string) map[string]any {
	var list []any
	if raw, ok := tplSpec["containers"].([]any); ok {
		list = raw
	}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && fmt.Sprint(m["name"]) == targetContainer {
			return m
		}
	}
	created := map[string]any{"name": targetContainer}
	list = append(list, created)
	tplSpec["containers"] = list
	return created
}

func ensureMap(parent map[string]any, key string) map[string]any {
	if existing, ok := parent[key].(map[string]any); ok && existing != nil {
		return existing
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

func cleanupEmptyNestedMaps(parent map[string]any, key string) {
	if m, ok := parent[key].(map[string]any); ok && len(m) == 0 {
		delete(parent, key)
	}
}

func defaultResourceList(files map[string]string) []string {
	var res []string
	primaryFiles := []string{"deployment.yaml", "statefulset.yaml", "cronjob.yaml"}
	primarySet := map[string]bool{}
	for _, pf := range primaryFiles {
		if _, ok := files[pf]; ok {
			res = append(res, pf)
			primarySet[pf] = true
		}
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		if primarySet[k] || k == "kustomization.yaml" || k == "kustomization.yml" || k == "Kustomization" {
			continue
		}
		if strings.HasPrefix(k, "configs/") || strings.Contains(k, "/") {
			continue
		}
		if strings.HasSuffix(k, ".yaml") || strings.HasSuffix(k, ".yml") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return append(res, keys...)
}

type baselineWorkloadInfo struct {
	Kind       string
	Name       string
	Namespace  string
	FileName   string
	Containers []corev1.Container
}

func extractBaselineWorkload(files map[string]string, preferredKind string) (*baselineWorkloadInfo, error) {
	kind := strings.TrimSpace(preferredKind)
	if kind == "" {
		switch {
		case files["deployment.yaml"] != "":
			kind = "Deployment"
		case files["statefulset.yaml"] != "":
			kind = "StatefulSet"
		case files["cronjob.yaml"] != "":
			kind = "CronJob"
		default:
			kind = "Deployment"
		}
	}
	switch kind {
	case "StatefulSet":
		raw, ok := files["statefulset.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing statefulset.yaml")
		}
		var sts appsv1.StatefulSet
		if err := sigsyaml.Unmarshal([]byte(raw), &sts); err != nil {
			return nil, fmt.Errorf("parse baseline statefulset.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "StatefulSet",
			Name:       sts.Name,
			Namespace:  sts.Namespace,
			FileName:   "statefulset.yaml",
			Containers: sts.Spec.Template.Spec.Containers,
		}, nil
	case "CronJob":
		raw, ok := files["cronjob.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing cronjob.yaml")
		}
		var cj batchv1.CronJob
		if err := sigsyaml.Unmarshal([]byte(raw), &cj); err != nil {
			return nil, fmt.Errorf("parse baseline cronjob.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "CronJob",
			Name:       cj.Name,
			Namespace:  cj.Namespace,
			FileName:   "cronjob.yaml",
			Containers: cj.Spec.JobTemplate.Spec.Template.Spec.Containers,
		}, nil
	default:
		raw, ok := files["deployment.yaml"]
		if !ok {
			return nil, fmt.Errorf("missing deployment.yaml")
		}
		var dep appsv1.Deployment
		if err := sigsyaml.Unmarshal([]byte(raw), &dep); err != nil {
			return nil, fmt.Errorf("parse baseline deployment.yaml: %w", err)
		}
		return &baselineWorkloadInfo{
			Kind:       "Deployment",
			Name:       dep.Name,
			Namespace:  dep.Namespace,
			FileName:   "deployment.yaml",
			Containers: dep.Spec.Template.Spec.Containers,
		}, nil
	}
}
