package kustomize

import (
	"fmt"
	"path"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	sigsyaml "sigs.k8s.io/yaml"
)

// RenderedResource 单条经 krusty 渲染后的 K8s 资源清单。
type RenderedResource struct {
	APIVersion string `json:"api_version"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	YAML       string `json:"yaml"`
}

// RenderResult krusty 内存试渲染结果。
type RenderResult struct {
	YAML         string                  `json:"yaml"`
	Resources    []RenderedResource      `json:"resources"`
	Deployments  []*appsv1.Deployment    `json:"-"`
	StatefulSets []*appsv1.StatefulSet   `json:"-"`
	CronJobs     []*batchv1.CronJob      `json:"-"`
	Services     []*corev1.Service       `json:"-"`
	Ingresses    []*networkingv1.Ingress `json:"-"`
}

// PrimaryDeployment 按指定 workloadName 查找渲染出的目标 Deployment；未传名字且仅有 1 个时直接返回。
func (r *RenderResult) PrimaryDeployment(workloadName string) *appsv1.Deployment {
	if r == nil || len(r.Deployments) == 0 {
		return nil
	}
	if name := strings.TrimSpace(workloadName); name != "" {
		for _, d := range r.Deployments {
			if d.Name == name {
				return d
			}
		}
	}
	if len(r.Deployments) == 1 {
		return r.Deployments[0]
	}
	return r.Deployments[0]
}

// PrimaryStatefulSet 按指定 workloadName 查找渲染出的目标 StatefulSet。
func (r *RenderResult) PrimaryStatefulSet(workloadName string) *appsv1.StatefulSet {
	if r == nil || len(r.StatefulSets) == 0 {
		return nil
	}
	if name := strings.TrimSpace(workloadName); name != "" {
		for _, s := range r.StatefulSets {
			if s.Name == name {
				return s
			}
		}
	}
	return r.StatefulSets[0]
}

// PrimaryCronJob 按指定 workloadName 查找渲染出的目标 CronJob。
func (r *RenderResult) PrimaryCronJob(workloadName string) *batchv1.CronJob {
	if r == nil || len(r.CronJobs) == 0 {
		return nil
	}
	if name := strings.TrimSpace(workloadName); name != "" {
		for _, cj := range r.CronJobs {
			if cj.Name == name {
				return cj
			}
		}
	}
	return r.CronJobs[0]
}

// ValidateKustomizationContract 校验平台受管 kustomization.yaml 契约（§1.3 铁律 1）：
//   - 严禁使用顶层 images:（防误改同镜像 initContainer / Sidecar）
//   - 严禁使用顶层 namespace:（由资源自身与 ArgoCD destination.namespace 控制）
func ValidateKustomizationContract(kustomizationYAML string) error {
	var raw map[string]any
	if err := sigsyaml.Unmarshal([]byte(kustomizationYAML), &raw); err != nil {
		return fmt.Errorf("kustomization.yaml YAML 语法错误: %w", err)
	}
	if len(raw) == 0 {
		return fmt.Errorf("kustomization.yaml 内容为空")
	}
	if v, exists := raw["images"]; exists && v != nil {
		return fmt.Errorf("受管 kustomization.yaml 禁止使用顶层 images:（请通过 patches 锚定目标容器覆盖 image，防止误改 initContainers/Sidecar）")
	}
	if v, exists := raw["namespace"]; exists && strings.TrimSpace(fmt.Sprint(v)) != "" {
		return fmt.Errorf("受管 kustomization.yaml 禁止使用顶层 namespace: 转换器（请使用资源顶层 metadata.namespace 与 ArgoCD destination.namespace）")
	}
	return nil
}

// RenderInMemory 使用官方 krusty 内存文件系统试渲染目录文件集合（毫秒级、零磁盘写入、零外部 CLI 依赖）。
// enforceContract 为 true 时同步拦截顶层 images: / namespace: 违规写法。
func RenderInMemory(files map[string]string, enforceContract bool) (*RenderResult, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("manifest files are empty")
	}
	fSys := filesys.MakeFsInMemory()
	const workDir = "work"
	if err := fSys.MkdirAll(workDir); err != nil {
		return nil, fmt.Errorf("init in-memory workdir: %w", err)
	}

	hasKustomization := false
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, relPath := range keys {
		content := files[relPath]
		cleaned := strings.TrimLeft(path.Clean(strings.TrimSpace(relPath)), "/")
		if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
			return nil, fmt.Errorf("非法清单相对路径: %q", relPath)
		}
		base := path.Base(cleaned)
		if cleaned == "kustomization.yaml" || cleaned == "kustomization.yml" || cleaned == "Kustomization" {
			hasKustomization = true
			if enforceContract {
				if err := ValidateKustomizationContract(content); err != nil {
					return nil, err
				}
			}
		}
		if strings.EqualFold(base, "secret.yaml") || strings.EqualFold(base, "secret.yml") {
			var probe metav1.TypeMeta
			if sigsyaml.Unmarshal([]byte(content), &probe) == nil && strings.EqualFold(probe.Kind, "Secret") {
				return nil, fmt.Errorf("安全护栏拦截：严禁将 K8s Secret 清单 (%s) 写入 GitLab 配置仓", cleaned)
			}
		}
		fullPath := path.Join(workDir, cleaned)
		if dir := path.Dir(fullPath); dir != "." && dir != workDir {
			if err := fSys.MkdirAll(dir); err != nil {
				return nil, fmt.Errorf("mkdir %s: %w", dir, err)
			}
		}
		if err := fSys.WriteFile(fullPath, []byte(content)); err != nil {
			return nil, fmt.Errorf("write in-memory file %s: %w", cleaned, err)
		}
	}

	if !hasKustomization {
		return nil, fmt.Errorf("缺少 kustomization.yaml")
	}

	// Secret Kind 全量扫描护栏（§7.3：严禁任何 Kind: Secret 进入 GitLab）
	for _, relPath := range keys {
		var tm metav1.TypeMeta
		if sigsyaml.Unmarshal([]byte(files[relPath]), &tm) == nil && tm.Kind == "Secret" {
			return nil, fmt.Errorf("安全护栏拦截：严禁将 Kind: Secret (%s) 写入 GitLab 配置仓，请通过平台加密 Secret 下发", relPath)
		}
	}

	opts := krusty.MakeDefaultOptions()
	k := krusty.MakeKustomizer(opts)
	resMap, err := k.Run(fSys, workDir)
	if err != nil {
		return nil, fmt.Errorf("kustomize 试渲染校验失败: %w", err)
	}

	fullYAML, err := resMap.AsYaml()
	if err != nil {
		return nil, fmt.Errorf("导出渲染 YAML 失败: %w", err)
	}

	resList := resMap.Resources()
	out := &RenderResult{
		YAML:      string(fullYAML),
		Resources: make([]RenderedResource, 0, len(resList)),
	}

	for _, res := range resList {
		y, err := res.AsYAML()
		if err != nil {
			return nil, fmt.Errorf("serialize rendered resource %s/%s: %w", res.GetKind(), res.GetName(), err)
		}
		if res.GetKind() == "Secret" {
			return nil, fmt.Errorf("安全护栏拦截：kustomize 渲染产物包含 Kind: Secret (%s)，禁止将 Secret 提交至 GitLab", res.GetName())
		}
		rr := RenderedResource{
			APIVersion: res.GetApiVersion(),
			Kind:       res.GetKind(),
			Namespace:  res.GetNamespace(),
			Name:       res.GetName(),
			YAML:       string(y),
		}
		out.Resources = append(out.Resources, rr)

		switch res.GetKind() {
		case "Deployment":
			var d appsv1.Deployment
			if err := sigsyaml.Unmarshal(y, &d); err != nil {
				return nil, fmt.Errorf("parse rendered Deployment %s: %w", res.GetName(), err)
			}
			out.Deployments = append(out.Deployments, &d)
		case "StatefulSet":
			var sts appsv1.StatefulSet
			if err := sigsyaml.Unmarshal(y, &sts); err != nil {
				return nil, fmt.Errorf("parse rendered StatefulSet %s: %w", res.GetName(), err)
			}
			out.StatefulSets = append(out.StatefulSets, &sts)
		case "CronJob":
			var cj batchv1.CronJob
			if err := sigsyaml.Unmarshal(y, &cj); err != nil {
				return nil, fmt.Errorf("parse rendered CronJob %s: %w", res.GetName(), err)
			}
			out.CronJobs = append(out.CronJobs, &cj)
		case "Service":
			var svc corev1.Service
			if err := sigsyaml.Unmarshal(y, &svc); err != nil {
				return nil, fmt.Errorf("parse rendered Service %s: %w", res.GetName(), err)
			}
			out.Services = append(out.Services, &svc)
		case "Ingress":
			var ing networkingv1.Ingress
			if err := sigsyaml.Unmarshal(y, &ing); err != nil {
				return nil, fmt.Errorf("parse rendered Ingress %s: %w", res.GetName(), err)
			}
			out.Ingresses = append(out.Ingresses, &ing)
		}
	}
	return out, nil
}

// VerifyZeroPodTemplateDiff 验证 krusty 渲染出的 Deployment.spec.template 与现网 live Deployment.spec.template 零差异，
// 从物理机制上确保存量导入首次同步或漂移协同回填时现网运行中的业务 Pod 0 重启。
func VerifyZeroPodTemplateDiff(live, rendered *appsv1.Deployment) (bool, string, error) {
	if live == nil || rendered == nil {
		return false, "", fmt.Errorf("live or rendered deployment is nil")
	}
	left := normalizePodTemplate(live.Spec.Template.DeepCopy())
	right := normalizePodTemplate(rendered.Spec.Template.DeepCopy())

	leftBytes, err := sigsyaml.Marshal(left)
	if err != nil {
		return false, "", fmt.Errorf("marshal live pod template: %w", err)
	}
	rightBytes, err := sigsyaml.Marshal(right)
	if err != nil {
		return false, "", fmt.Errorf("marshal rendered pod template: %w", err)
	}
	leftStr := emptyCreationTimestampRe.ReplaceAllString(string(leftBytes), "")
	rightStr := emptyCreationTimestampRe.ReplaceAllString(string(rightBytes), "")
	if leftStr == rightStr {
		return true, "", nil
	}
	return false, UnifiedDiff("live/spec.template", leftStr, "rendered/spec.template", rightStr), nil
}

// VerifyZeroPodTemplateSpecDiff 通用 PodTemplateSpec 零差异校验（供 StatefulSet/CronJob 复用）。
func VerifyZeroPodTemplateSpecDiff(liveTpl, renderedTpl *corev1.PodTemplateSpec) (bool, string, error) {
	if liveTpl == nil || renderedTpl == nil {
		return false, "", fmt.Errorf("live or rendered pod template is nil")
	}
	left := normalizePodTemplate(liveTpl.DeepCopy())
	right := normalizePodTemplate(renderedTpl.DeepCopy())

	leftBytes, err := sigsyaml.Marshal(left)
	if err != nil {
		return false, "", fmt.Errorf("marshal live pod template: %w", err)
	}
	rightBytes, err := sigsyaml.Marshal(right)
	if err != nil {
		return false, "", fmt.Errorf("marshal rendered pod template: %w", err)
	}
	leftStr := emptyCreationTimestampRe.ReplaceAllString(string(leftBytes), "")
	rightStr := emptyCreationTimestampRe.ReplaceAllString(string(rightBytes), "")
	if leftStr == rightStr {
		return true, "", nil
	}
	return false, UnifiedDiff("live/spec.template", leftStr, "rendered/spec.template", rightStr), nil
}

func normalizePodTemplate(tpl *corev1.PodTemplateSpec) *corev1.PodTemplateSpec {
	tpl.ObjectMeta.CreationTimestamp = metav1.Time{}
	if len(tpl.ObjectMeta.Labels) == 0 {
		tpl.ObjectMeta.Labels = nil
	}
	if len(tpl.ObjectMeta.Annotations) == 0 {
		tpl.ObjectMeta.Annotations = nil
	}
	normalizeContainers(tpl.Spec.InitContainers)
	normalizeContainers(tpl.Spec.Containers)
	return tpl
}

func normalizeContainers(cs []corev1.Container) {
	for i := range cs {
		if len(cs[i].Resources.Limits) == 0 {
			cs[i].Resources.Limits = nil
		}
		if len(cs[i].Resources.Requests) == 0 {
			cs[i].Resources.Requests = nil
		}
		if len(cs[i].Env) == 0 {
			cs[i].Env = nil
		}
		if len(cs[i].EnvFrom) == 0 {
			cs[i].EnvFrom = nil
		}
	}
}

// UnifiedDiff 生成带 3 行上下文的标准 Unified Diff 文本；两端内容一致时返回空串。
func UnifiedDiff(beforeName, before, afterName, after string) string {
	normBefore := strings.TrimRight(strings.ReplaceAll(before, "\r\n", "\n"), "\n")
	normAfter := strings.TrimRight(strings.ReplaceAll(after, "\r\n", "\n"), "\n")
	if normBefore == normAfter {
		return ""
	}
	var a, b []string
	if normBefore != "" {
		a = strings.Split(normBefore, "\n")
	}
	if normAfter != "" {
		b = strings.Split(normAfter, "\n")
	}

	ops := diffLines(a, b)
	const ctxLines = 3

	type edit struct {
		kind byte // ' ', '-', '+'
		text string
		aIdx int
		bIdx int
	}
	edits := make([]edit, 0, len(ops))
	ai, bi := 0, 0
	for _, op := range ops {
		switch op.kind {
		case ' ':
			edits = append(edits, edit{kind: ' ', text: op.text, aIdx: ai, bIdx: bi})
			ai++
			bi++
		case '-':
			edits = append(edits, edit{kind: '-', text: op.text, aIdx: ai, bIdx: bi})
			ai++
		case '+':
			edits = append(edits, edit{kind: '+', text: op.text, aIdx: ai, bIdx: bi})
			bi++
		}
	}

	type hunkRange struct{ start, end int }
	var ranges []hunkRange
	for i, e := range edits {
		if e.kind == ' ' {
			continue
		}
		s := i - ctxLines
		if s < 0 {
			s = 0
		}
		end := i + ctxLines + 1
		if end > len(edits) {
			end = len(edits)
		}
		if len(ranges) > 0 && s <= ranges[len(ranges)-1].end {
			if end > ranges[len(ranges)-1].end {
				ranges[len(ranges)-1].end = end
			}
		} else {
			ranges = append(ranges, hunkRange{start: s, end: end})
		}
	}

	var sb strings.Builder
	sb.WriteString("--- a/" + beforeName + "\n")
	sb.WriteString("+++ b/" + afterName + "\n")
	for _, hr := range ranges {
		slice := edits[hr.start:hr.end]
		aStart := slice[0].aIdx + 1
		bStart := slice[0].bIdx + 1
		aCount, bCount := 0, 0
		for _, e := range slice {
			if e.kind != '+' {
				aCount++
			}
			if e.kind != '-' {
				bCount++
			}
		}
		if aCount == 0 {
			aStart--
		}
		if bCount == 0 {
			bStart--
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", aStart, aCount, bStart, bCount)
		for _, e := range slice {
			sb.WriteByte(e.kind)
			sb.WriteString(e.text)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

type diffOp struct {
	kind byte
	text string
}

func diffLines(a, b []string) []diffOp {
	n, m := len(a), len(b)
	// 超大文件退化保护：避免极端 O(N*M) 内存膨胀
	if n*m > 4_000_000 {
		out := make([]diffOp, 0, n+m)
		for _, line := range a {
			out = append(out, diffOp{kind: '-', text: line})
		}
		for _, line := range b {
			out = append(out, diffOp{kind: '+', text: line})
		}
		return out
	}
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	out := make([]diffOp, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		if a[i] == b[j] {
			out = append(out, diffOp{kind: ' ', text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			out = append(out, diffOp{kind: '-', text: a[i]})
			i++
		} else {
			out = append(out, diffOp{kind: '+', text: b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, diffOp{kind: '-', text: a[i]})
	}
	for ; j < m; j++ {
		out = append(out, diffOp{kind: '+', text: b[j]})
	}
	return out
}
