package kustomize

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// LintRenderedManifests 对 krusty 渲染后的 K8s 资源集合执行语义门禁校验，阻断高危线上故障：
//  1. 同目录存在带 spec.selector 的 Service，但选择器无法匹配目录内任何 Deployment/StatefulSet 的 Pod 模板标签（防静默 503 空转）；
//  2. 单容器内声明了重复的 containerPort + protocol；
//  3. HTTP/TCP 探针（readinessProbe / livenessProbe / startupProbe）引用了未在 container.ports 中声明的命名端口。
func LintRenderedManifests(rendered *RenderResult) error {
	if rendered == nil {
		return nil
	}

	type workloadPodTarget struct {
		kind   string
		name   string
		labels map[string]string
		spec   *corev1.PodSpec
	}

	var podTargets []workloadPodTarget
	var selectorTargets []workloadPodTarget

	for _, d := range rendered.Deployments {
		if d == nil {
			continue
		}
		t := workloadPodTarget{
			kind:   "Deployment",
			name:   d.Name,
			labels: d.Spec.Template.Labels,
			spec:   &d.Spec.Template.Spec,
		}
		podTargets = append(podTargets, t)
		selectorTargets = append(selectorTargets, t)
	}
	for _, s := range rendered.StatefulSets {
		if s == nil {
			continue
		}
		t := workloadPodTarget{
			kind:   "StatefulSet",
			name:   s.Name,
			labels: s.Spec.Template.Labels,
			spec:   &s.Spec.Template.Spec,
		}
		podTargets = append(podTargets, t)
		selectorTargets = append(selectorTargets, t)
	}
	for _, cj := range rendered.CronJobs {
		if cj == nil {
			continue
		}
		podTargets = append(podTargets, workloadPodTarget{
			kind:   "CronJob",
			name:   cj.Name,
			labels: cj.Spec.JobTemplate.Spec.Template.Labels,
			spec:   &cj.Spec.JobTemplate.Spec.Template.Spec,
		})
	}

	// (a) Service.spec.selector 必须能命中同目录至少一个 Deployment / StatefulSet 的 Pod 模板标签
	if len(selectorTargets) > 0 {
		for _, svc := range rendered.Services {
			if svc == nil || len(svc.Spec.Selector) == 0 {
				continue
			}
			matched := false
			for _, wt := range selectorTargets {
				if selectorMatchesLabels(svc.Spec.Selector, wt.labels) {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf(
					"Service %q 的 spec.selector (%s) 与目录内工作负载 Pod 模板标签不匹配，上线后将导致流量 503 空转",
					svc.Name, formatLabelMap(svc.Spec.Selector),
				)
			}
		}
	}

	// (b) & (c) 容器端口冲突与探针命名端口存在性校验
	for _, wt := range podTargets {
		if wt.spec == nil {
			continue
		}
		for _, c := range wt.spec.InitContainers {
			if err := lintContainerPortsAndProbes(wt.kind, wt.name, c); err != nil {
				return err
			}
		}
		for _, c := range wt.spec.Containers {
			if err := lintContainerPortsAndProbes(wt.kind, wt.name, c); err != nil {
				return err
			}
		}
	}

	return nil
}

func lintContainerPortsAndProbes(workloadKind, workloadName string, c corev1.Container) error {
	seenPortProto := make(map[string]bool, len(c.Ports))
	declaredPortNames := make(map[string]bool, len(c.Ports))

	for _, p := range c.Ports {
		if name := strings.TrimSpace(p.Name); name != "" {
			declaredPortNames[name] = true
		}
		if p.ContainerPort <= 0 {
			continue
		}
		proto := strings.ToUpper(strings.TrimSpace(string(p.Protocol)))
		if proto == "" {
			proto = string(corev1.ProtocolTCP)
		}
		key := fmt.Sprintf("%d/%s", p.ContainerPort, proto)
		if seenPortProto[key] {
			return fmt.Errorf(
				"%s %q 容器 %q 存在重复的 containerPort 声明 (%s)",
				workloadKind, workloadName, c.Name, key,
			)
		}
		seenPortProto[key] = true
	}

	probes := []struct {
		label string
		probe *corev1.Probe
	}{
		{"readinessProbe", c.ReadinessProbe},
		{"livenessProbe", c.LivenessProbe},
		{"startupProbe", c.StartupProbe},
	}
	for _, item := range probes {
		if item.probe == nil {
			continue
		}
		if item.probe.HTTPGet != nil {
			if err := checkProbePortRef(workloadKind, workloadName, c.Name, item.label, item.probe.HTTPGet.Port, declaredPortNames); err != nil {
				return err
			}
		}
		if item.probe.TCPSocket != nil {
			if err := checkProbePortRef(workloadKind, workloadName, c.Name, item.label, item.probe.TCPSocket.Port, declaredPortNames); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkProbePortRef(workloadKind, workloadName, containerName, probeName string, port intstr.IntOrString, declared map[string]bool) error {
	if port.Type != intstr.String {
		return nil
	}
	name := strings.TrimSpace(port.StrVal)
	if name == "" {
		return nil
	}
	if !declared[name] {
		return fmt.Errorf(
			"%s %q 容器 %q 的 %s 引用了未在 container.ports 中声明的命名端口 %q",
			workloadKind, workloadName, containerName, probeName, name,
		)
	}
	return nil
}

func selectorMatchesLabels(selector, podLabels map[string]string) bool {
	if len(selector) == 0 {
		return true
	}
	if len(podLabels) == 0 {
		return false
	}
	for k, v := range selector {
		if podLabels[k] != v {
			return false
		}
	}
	return true
}

func formatLabelMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}
