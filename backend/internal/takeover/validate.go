package takeover

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/yaml"
)

// 差异级别
const (
	SeverityNone  = "none"
	SeverityMinor = "minor"
	SeverityMajor = "major"
)

// maxDiffDetails 差异报告明细条数上限（避免大对象响应过大）
const maxDiffDetails = 20

// DiffDetail 单条差异：JSON 路径 + 两侧值
type DiffDetail struct {
	Path     string `json:"path"`
	Existing any    `json:"existing"`
	Rendered any    `json:"rendered"`
}

// ValidationResult 渲染一致性验证结果
type ValidationResult struct {
	Consistent bool         `json:"consistent"`
	Severity   string       `json:"severity"`
	Diff       string       `json:"diff"`
	Details    []DiffDetail `json:"diff_details"`
}

// RenderChart 用 Helm 引擎渲染本地 chart 目录 + 覆盖 values（确定性：同输入同输出）。
// releaseName/namespace 模拟 ArgoCD 渲染上下文（Release.Name=应用名）。
func RenderChart(chartDir string, values map[string]any, releaseName, namespace string) (map[string]string, error) {
	loaded, err := loader.Load(chartDir)
	if err != nil {
		return nil, fmt.Errorf("加载 chart 失败: %w", err)
	}
	if loaded.Metadata == nil || loaded.Metadata.APIVersion == "" {
		return nil, fmt.Errorf("chart %s 缺少 Chart.yaml 或 apiVersion", chartDir)
	}
	renderValues, err := chartutil.ToRenderValues(loaded, values, chartutil.ReleaseOptions{
		Name:      releaseName,
		Namespace: namespace,
		Revision:  1,
	}, chartutil.DefaultCapabilities)
	if err != nil {
		return nil, fmt.Errorf("构造渲染值失败: %w", err)
	}
	files, err := engine.Render(loaded, renderValues)
	if err != nil {
		return nil, fmt.Errorf("Helm 渲染失败: %w", err)
	}
	return files, nil
}

// ExtractRenderedDeployment 从渲染产物中提取 kind=Deployment 的文档（含 name 过滤）
func ExtractRenderedDeployment(files map[string]string, name string) (map[string]any, error) {
	for _, content := range files {
		if strings.TrimSpace(content) == "" {
			continue
		}
		for _, doc := range strings.Split(content, "\n---") {
			if !strings.Contains(doc, "kind: Deployment") {
				continue
			}
			var obj map[string]any
			if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
				continue
			}
			if obj["kind"] != "Deployment" {
				continue
			}
			if meta, _ := obj["metadata"].(map[string]any); meta != nil {
				if n, _ := meta["name"].(string); n == name {
					return obj, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("渲染产物中未找到 Deployment %s", name)
}

// DeploymentToMap Deployment 对象转 map（与渲染产物同构，供对比）
func DeploymentToMap(d *appsv1.Deployment) (map[string]any, error) {
	buf, err := yaml.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("序列化现有 Deployment 失败: %w", err)
	}
	var obj map[string]any
	if err := yaml.Unmarshal(buf, &obj); err != nil {
		return nil, fmt.Errorf("解析现有 Deployment 失败: %w", err)
	}
	return obj, nil
}

// NormalizeDeploymentTyped 渲染产物经 typed Deployment 往返规范化：
// API 侧量值/字段表达被标准化（如 resources 0.1 ↔ 100m），与集群读取的
// live 对象同一表达，避免字面差异被误判为工作负载变更
func NormalizeDeploymentTyped(rendered map[string]any) (map[string]any, error) {
	buf, err := json.Marshal(rendered)
	if err != nil {
		return nil, fmt.Errorf("序列化渲染产物失败: %w", err)
	}
	var dep appsv1.Deployment
	if err := json.Unmarshal(buf, &dep); err != nil {
		return nil, fmt.Errorf("解析渲染产物失败: %w", err)
	}
	return DeploymentToMap(&dep)
}

// ValidateRendering 对比现有 Deployment 与渲染产物，输出差异分级报告。
// 系统字段与 API-server 补全的默认值在两侧对称剔除后再对比。
func ValidateRendering(existing, rendered map[string]any) *ValidationResult {
	normalizedExisting := normalizeManifest(existing)
	normalizedRendered := normalizeManifest(rendered)

	var details []DiffDetail
	diffPaths := diffMaps("", normalizedExisting, normalizedRendered, &details)

	result := &ValidationResult{Details: []DiffDetail{}}
	if len(details) == 0 {
		result.Consistent = true
		result.Severity = SeverityNone
		return result
	}
	if len(details) > maxDiffDetails {
		details = details[:maxDiffDetails]
	}
	result.Details = details
	result.Severity = classifySeverity(diffPaths)
	result.Consistent = false

	var b strings.Builder
	for i, d := range details {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(fmt.Sprintf("- %s: %v\n+ %s: %v", d.Path, d.Existing, d.Path, d.Rendered))
	}
	result.Diff = b.String()
	return result
}

// classifySeverity 差异分级：仅 labels/annotations 差异 → minor（需确认）；其余 → major
func classifySeverity(paths []string) string {
	for _, p := range paths {
		if strings.Contains(p, "labels") || strings.Contains(p, "annotations") {
			continue
		}
		return SeverityMajor
	}
	return SeverityMinor
}

// normalizeManifest 对称剔除：metadata 系统字段、API-server 补全的默认值字段、status。
// nil 值键与 apiVersion/kind 对比无意义，一并剔除。
func normalizeManifest(obj map[string]any) map[string]any {
	out := removeNilKeys(deepCopyMap(obj))
	delete(out, "status")
	delete(out, "apiVersion")
	delete(out, "kind")

	meta, _ := out["metadata"].(map[string]any)
	if meta != nil {
		for _, k := range []string{"uid", "resourceVersion", "creationTimestamp", "generation", "managedFields", "selfLink"} {
			delete(meta, k)
		}
		setOrDeleteMapKey(meta, "annotations", filterSystemKeys(meta["annotations"]))
		setOrDeleteMapKey(meta, "labels", filterSystemKeys(meta["labels"]))
	}

	spec, _ := out["spec"].(map[string]any)
	if spec == nil {
		return out
	}
	// API-server 补全的 spec 默认值
	if spec["revisionHistoryLimit"] == float64(10) {
		delete(spec, "revisionHistoryLimit")
	}
	if spec["progressDeadlineSeconds"] == float64(600) {
		delete(spec, "progressDeadlineSeconds")
	}
	if spec["minReadySeconds"] == float64(0) {
		delete(spec, "minReadySeconds")
	}
	if spec["paused"] == false {
		delete(spec, "paused")
	}
	if isDefaultStrategy(spec["strategy"]) {
		delete(spec, "strategy")
	}

	tmpl, _ := spec["template"].(map[string]any)
	if tmpl == nil {
		return out
	}
	tmplMeta, _ := tmpl["metadata"].(map[string]any)
	if tmplMeta != nil {
		// namespace 与 uid/creationTimestamp 同类：API server 注入字段，
		// 模板渲染产物不含、live 对象带值，两侧对称剔除防假阳性 major
		delete(tmplMeta, "namespace")
		delete(tmplMeta, "creationTimestamp")
		setOrDeleteMapKey(tmplMeta, "annotations", filterSystemKeys(tmplMeta["annotations"]))
		setOrDeleteMapKey(tmplMeta, "labels", filterSystemKeys(tmplMeta["labels"]))
	}
	podSpec, _ := tmpl["spec"].(map[string]any)
	if podSpec != nil {
		normalizePodSpec(podSpec)
	}
	return out
}

// setOrDeleteMapKey 赋值并在值为 nil 时删除键，避免 filterSystemKeys 返回 nil 后在 map 中留下
// 值为 nil 的幽灵键（removeNilKeys 在前一步执行，幽灵键会导致两侧比对报 <nil> vs <nil> 假差异）
func setOrDeleteMapKey(m map[string]any, key string, val any) {
	if val == nil {
		delete(m, key)
		return
	}
	m[key] = val
}

// normalizePodSpec 剔除 pod spec 与容器级默认值（值等于 K8s 默认时删除，两侧对称）
func normalizePodSpec(podSpec map[string]any) {
	if podSpec["restartPolicy"] == "Always" {
		delete(podSpec, "restartPolicy")
	}
	if podSpec["dnsPolicy"] == "ClusterFirst" {
		delete(podSpec, "dnsPolicy")
	}
	if podSpec["schedulerName"] == "default-scheduler" {
		delete(podSpec, "schedulerName")
	}
	if podSpec["preemptionPolicy"] == "PreemptLowerPriority" {
		delete(podSpec, "preemptionPolicy")
	}
	// K8s API Server 会将 serviceAccountName 自动镜像到废弃字段 serviceAccount：
	// 若仅存在 serviceAccount 则先归并到 serviceAccountName，再对称删除 serviceAccount。
	if sa, _ := podSpec["serviceAccount"].(string); sa != "" {
		if cur, _ := podSpec["serviceAccountName"].(string); cur == "" {
			podSpec["serviceAccountName"] = sa
		}
	}
	delete(podSpec, "serviceAccount")
	if podSpec["serviceAccountName"] == "default" || podSpec["serviceAccountName"] == "" {
		delete(podSpec, "serviceAccountName")
	}
	if podSpec["terminationGracePeriodSeconds"] == float64(30) {
		delete(podSpec, "terminationGracePeriodSeconds")
	}
	if sc, ok := podSpec["securityContext"].(map[string]any); ok && len(sc) == 0 {
		delete(podSpec, "securityContext")
	}
	if v, ok := podSpec["securityContext"]; ok && v == nil {
		delete(podSpec, "securityContext")
	}
	// affinity 空对象与未设置语义等价（调度行为相同），对称剔除防假阳性差异
	if af, ok := podSpec["affinity"].(map[string]any); ok && len(af) == 0 {
		delete(podSpec, "affinity")
	}
	for _, key := range []string{"containers", "initContainers"} {
		containers, _ := podSpec[key].([]any)
		for _, c := range containers {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if cm["terminationMessagePath"] == "/dev/termination-log" {
				delete(cm, "terminationMessagePath")
			}
			if cm["terminationMessagePolicy"] == "File" {
				delete(cm, "terminationMessagePolicy")
			}
			if cm["stdin"] == false {
				delete(cm, "stdin")
			}
			if cm["stdinOnce"] == false {
				delete(cm, "stdinOnce")
			}
			if cm["tty"] == false {
				delete(cm, "tty")
			}
			if sc, ok := cm["securityContext"].(map[string]any); ok && len(sc) == 0 {
				delete(cm, "securityContext")
			}
			if isDefaultResizePolicy(cm["resizePolicy"]) {
				delete(cm, "resizePolicy")
			}
			normalizeResources(cm)
			normalizeContainerPorts(cm)
			normalizeContainerEnv(cm)
			for _, probeKey := range []string{"readinessProbe", "livenessProbe", "startupProbe"} {
				probe, _ := cm[probeKey].(map[string]any)
				if probe == nil {
					continue
				}
				if probe["initialDelaySeconds"] == float64(0) {
					delete(probe, "initialDelaySeconds")
				}
				if probe["timeoutSeconds"] == float64(1) {
					delete(probe, "timeoutSeconds")
				}
				if probe["periodSeconds"] == float64(10) {
					delete(probe, "periodSeconds")
				}
				if probe["successThreshold"] == float64(1) {
					delete(probe, "successThreshold")
				}
				if probe["failureThreshold"] == float64(3) {
					delete(probe, "failureThreshold")
				}
				if httpGet, _ := probe["httpGet"].(map[string]any); httpGet != nil {
					if httpGet["scheme"] == "HTTP" {
						delete(httpGet, "scheme")
					}
				}
				if grpc, _ := probe["grpc"].(map[string]any); grpc != nil {
					if grpc["service"] == "" {
						delete(grpc, "service")
					}
				}
			}
		}
	}
	normalizeVolumes(podSpec)
}

func isDefaultResizePolicy(v any) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if rp, _ := m["restartPolicy"].(string); rp != "" && rp != "NotRequired" {
			return false
		}
	}
	return true
}

func normalizeResources(cm map[string]any) {
	if res, ok := cm["resources"].(map[string]any); ok {
		for _, subKey := range []string{"limits", "requests"} {
			if m, isMap := res[subKey].(map[string]any); isMap && len(m) == 0 {
				delete(res, subKey)
			}
		}
		if claims, isSlice := res["claims"].([]any); isSlice && len(claims) == 0 {
			delete(res, "claims")
		}
	}
	if resourcesEmpty(cm["resources"]) {
		delete(cm, "resources")
	}
}

func normalizeContainerPorts(cm map[string]any) {
	ports, _ := cm["ports"].([]any)
	for _, p := range ports {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		if pm["protocol"] == "TCP" {
			delete(pm, "protocol")
		}
	}
}

func normalizeContainerEnv(cm map[string]any) {
	envs, _ := cm["env"].([]any)
	for _, e := range envs {
		em, ok := e.(map[string]any)
		if !ok {
			continue
		}
		if vf, ok := em["valueFrom"].(map[string]any); ok {
			if fr, ok := vf["fieldRef"].(map[string]any); ok && fr["apiVersion"] == "v1" {
				delete(fr, "apiVersion")
			}
		}
	}
}

func normalizeVolumes(podSpec map[string]any) {
	vols, _ := podSpec["volumes"].([]any)
	for _, v := range vols {
		vm, ok := v.(map[string]any)
		if !ok {
			continue
		}
		for _, modeOwner := range []string{"configMap", "secret", "projected", "downwardAPI"} {
			if sub, ok := vm[modeOwner].(map[string]any); ok && sub["defaultMode"] == float64(420) {
				delete(sub, "defaultMode")
			}
		}
		if hp, ok := vm["hostPath"].(map[string]any); ok && hp["type"] == "" {
			delete(hp, "type")
		}
	}
}

// resourcesEmpty typed 往返产生的 resources 是否为空结构（nil 或全空子键），
// 两侧对称剔除
func resourcesEmpty(v any) bool {
	if v == nil {
		return true
	}
	r, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, key := range []string{"limits", "requests", "claims"} {
		if s, exists := r[key]; exists && s != nil {
			if m, isMap := s.(map[string]any); !isMap || len(m) > 0 {
				return false
			}
		}
	}
	return true
}

// removeNilKeys 递归删除 nil 值键（对象 marshal 产生的 null 字段，两侧语义等价于缺失）
func removeNilKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v == nil {
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			out[k] = removeNilKeys(vm)
			continue
		}
		if vs, ok := v.([]any); ok {
			out[k] = removeNilInSlice(vs)
			continue
		}
		out[k] = v
	}
	return out
}

func removeNilInSlice(s []any) []any {
	out := make([]any, 0, len(s))
	for _, v := range s {
		if v == nil {
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			out = append(out, removeNilKeys(vm))
			continue
		}
		if vs, ok := v.([]any); ok {
			out = append(out, removeNilInSlice(vs))
			continue
		}
		out = append(out, v)
	}
	return out
}

// isDefaultStrategy 判断是否为 API-server 补全的默认滚动更新策略（含序列化产生的空对象形态）
func isDefaultStrategy(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if t, _ := m["type"].(string); t != "" && t != "RollingUpdate" {
		return false
	}
	ru, ok := m["rollingUpdate"].(map[string]any)
	if !ok {
		return true
	}
	surge, _ := ru["maxSurge"].(string)
	unavail, _ := ru["maxUnavailable"].(string)
	return (surge == "25%" || surge == "") && (unavail == "25%" || unavail == "")
}

// filterSystemKeys 从 labels/annotations 中剔除系统键（对称处理，两侧规则一致）
func filterSystemKeys(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, val := range m {
		if isSystemMetadataKey(k) {
			continue
		}
		out[k] = val
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSystemMetadataKey(key string) bool {
	switch key {
	case "pod-template-hash", "controller-revision-hash",
		"app.kubernetes.io/instance", "app.kubernetes.io/managed-by":
		return true
	}
	// argocd.argoproj.io/：ArgoCD sync 运行时注入（如 tracking-id），渲染产物天然不含
	for _, prefix := range []string{"deployment.kubernetes.io/", "kubectl.kubernetes.io/", "cattle.io/", "argocd.argoproj.io/"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// diffMaps 递归对比，收集差异到 out，返回差异路径列表。
// map 键序无关；slice 按索引对比（containers 顺序有语义）。
func diffMaps(path string, a, b any, out *[]DiffDetail) []string {
	aMap, aIsMap := a.(map[string]any)
	bMap, bIsMap := b.(map[string]any)
	if aIsMap && bIsMap {
		var paths []string
		for _, k := range sortedKeys(aMap) {
			childPath := joinPath(path, k)
			bv, ok := bMap[k]
			if !ok {
				paths = append(paths, childPath)
				*out = append(*out, DiffDetail{Path: childPath, Existing: aMap[k], Rendered: nil})
				continue
			}
			paths = append(paths, diffMaps(childPath, aMap[k], bv, out)...)
		}
		for _, k := range sortedKeys(bMap) {
			if _, ok := aMap[k]; !ok {
				childPath := joinPath(path, k)
				paths = append(paths, childPath)
				*out = append(*out, DiffDetail{Path: childPath, Existing: nil, Rendered: bMap[k]})
			}
		}
		return paths
	}
	aSlice, aIsSlice := a.([]any)
	bSlice, bIsSlice := b.([]any)
	if aIsSlice && bIsSlice {
		var paths []string
		n := len(aSlice)
		if len(bSlice) < n {
			n = len(bSlice)
		}
		for i := 0; i < n; i++ {
			paths = append(paths, diffMaps(fmt.Sprintf("%s[%d]", path, i), aSlice[i], bSlice[i], out)...)
		}
		for i := n; i < len(aSlice); i++ {
			p := fmt.Sprintf("%s[%d]", path, i)
			paths = append(paths, p)
			*out = append(*out, DiffDetail{Path: p, Existing: aSlice[i], Rendered: nil})
		}
		for i := n; i < len(bSlice); i++ {
			p := fmt.Sprintf("%s[%d]", path, i)
			paths = append(paths, p)
			*out = append(*out, DiffDetail{Path: p, Existing: nil, Rendered: bSlice[i]})
		}
		return paths
	}
	if valuesEqual(a, b) {
		return nil
	}
	*out = append(*out, DiffDetail{Path: path, Existing: a, Rendered: b})
	return []string{path}
}

func valuesEqual(a, b any) bool {
	af, aok := a.(float64)
	bf, bok := b.(float64)
	if aok && bok {
		return af == bf
	}
	return a == b
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func deepCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if vm, ok := v.(map[string]any); ok {
			out[k] = deepCopyMap(vm)
			continue
		}
		if vs, ok := v.([]any); ok {
			out[k] = deepCopySlice(vs)
			continue
		}
		out[k] = v
	}
	return out
}

func deepCopySlice(s []any) []any {
	out := make([]any, len(s))
	for i, v := range s {
		if vm, ok := v.(map[string]any); ok {
			out[i] = deepCopyMap(vm)
			continue
		}
		if vs, ok := v.([]any); ok {
			out[i] = deepCopySlice(vs)
			continue
		}
		out[i] = v
	}
	return out
}

// ValuesToMap ReversedValues 转渲染用 map（与 values.yaml 同构）
func ValuesToMap(v *ReversedValues) (map[string]any, error) {
	buf, err := yaml.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("序列化 values 失败: %w", err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(buf, &m); err != nil {
		return nil, fmt.Errorf("解析 values 失败: %w", err)
	}
	return m, nil
}

// ValidateFromFiles 便捷入口：渲染 + 提取 + 对比
func ValidateFromFiles(chartDir string, values map[string]any, existing *appsv1.Deployment) (*ValidationResult, error) {
	files, err := RenderChart(chartDir, values, existing.Name, existing.Namespace)
	if err != nil {
		return nil, err
	}
	rendered, err := ExtractRenderedDeployment(files, existing.Name)
	if err != nil {
		return nil, err
	}
	// 与 live 同一 typed 表达（Quantity 规范化等），避免等价量值字面差异误判
	rendered, err = NormalizeDeploymentTyped(rendered)
	if err != nil {
		return nil, err
	}
	existingMap, err := DeploymentToMap(existing)
	if err != nil {
		return nil, err
	}
	return ValidateRendering(existingMap, rendered), nil
}
