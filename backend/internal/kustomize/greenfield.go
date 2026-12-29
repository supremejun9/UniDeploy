package kustomize

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	sigsyaml "sigs.k8s.io/yaml"
)

// BuildGreenfieldManifests 为新建应用或无存量环境生成标准原生 K8s YAML + kustomization.yaml，并通过 krusty 试渲染门禁。
func BuildGreenfieldManifests(in GreenfieldInput) (map[string]string, *RenderResult, error) {
	workload := strings.TrimSpace(in.WorkloadName)
	if workload == "" {
		workload = strings.TrimSpace(in.Header.WorkloadName)
	}
	if workload == "" {
		workload = strings.TrimSpace(in.Header.AppName)
	}
	if workload == "" {
		return nil, nil, fmt.Errorf("workload name is required")
	}
	ns := strings.TrimSpace(in.Header.Namespace)
	if ns == "" {
		return nil, nil, fmt.Errorf("namespace is required")
	}
	targetContainer := strings.TrimSpace(in.TargetContainer)
	if targetContainer == "" {
		targetContainer = strings.TrimSpace(in.Header.AppName)
	}
	if targetContainer == "" {
		targetContainer = workload
	}
	img := strings.TrimSpace(in.InitialImage)
	if img == "" {
		img = "nginx:alpine"
	}
	replicas := in.Replicas
	if replicas <= 0 {
		replicas = 1
	}

	for _, e := range in.Envs {
		if !e.Delete {
			if err := ValidatePlaintextEnv(e.Name, e.Value); err != nil {
				return nil, nil, err
			}
		}
	}

	header := in.Header
	header.Namespace = ns
	header.WorkloadKind = "Deployment"
	header.WorkloadName = workload

	resReq := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{},
		Limits:   corev1.ResourceList{},
	}
	if err := setQuantity(resReq.Requests, corev1.ResourceCPU, in.CPURequest); err != nil {
		return nil, nil, fmt.Errorf("invalid cpu_request: %w", err)
	}
	if err := setQuantity(resReq.Requests, corev1.ResourceMemory, in.MemoryRequest); err != nil {
		return nil, nil, fmt.Errorf("invalid memory_request: %w", err)
	}
	if err := setQuantity(resReq.Limits, corev1.ResourceCPU, in.CPULimit); err != nil {
		return nil, nil, fmt.Errorf("invalid cpu_limit: %w", err)
	}
	if err := setQuantity(resReq.Limits, corev1.ResourceMemory, in.MemoryLimit); err != nil {
		return nil, nil, fmt.Errorf("invalid memory_limit: %w", err)
	}
	if len(resReq.Requests) == 0 {
		resReq.Requests = nil
	}
	if len(resReq.Limits) == 0 {
		resReq.Limits = nil
	}

	container := corev1.Container{
		Name:      targetContainer,
		Image:     img,
		Resources: resReq,
	}
	if in.ServicePort > 0 {
		container.Ports = []corev1.ContainerPort{{
			Name:          "http",
			ContainerPort: in.ServicePort,
			Protocol:      corev1.ProtocolTCP,
		}}
	}
	if in.ReadinessProbe != nil && in.ReadinessProbe.Enabled {
		container.ReadinessProbe = buildK8sProbe(in.ReadinessProbe, in.ServicePort)
	}

	labels := map[string]string{"app": workload}
	dep := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      workload,
			Namespace: ns,
			Labels:    map[string]string{"app": workload},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": workload}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{container},
				},
			},
		},
	}
	if !in.HPAManaged {
		r := replicas
		dep.Spec.Replicas = &r
	}

	_, depYAML, _, err := SanitizeDeployment(dep, header)
	if err != nil {
		return nil, nil, err
	}

	files := map[string]string{
		"deployment.yaml": depYAML,
	}
	resources := []string{"deployment.yaml"}

	host := strings.TrimSpace(in.IngressHost)
	if (in.CreateService || host != "") && in.ServicePort > 0 {
		svc := &corev1.Service{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      workload,
				Namespace: ns,
				Labels:    map[string]string{"app": workload},
			},
			Spec: corev1.ServiceSpec{
				Type:     corev1.ServiceTypeClusterIP,
				Selector: map[string]string{"app": workload},
				Ports: []corev1.ServicePort{{
					Name:       "http",
					Port:       in.ServicePort,
					TargetPort: intstr.FromInt32(in.ServicePort),
					Protocol:   corev1.ProtocolTCP,
				}},
			},
		}
		_, svcYAML, err := SanitizeService(svc, header)
		if err != nil {
			return nil, nil, err
		}
		files["service.yaml"] = svcYAML
		resources = append(resources, "service.yaml")
	}

	if host != "" && in.ServicePort > 0 {
		pathType := networkingv1.PathTypePrefix
		ing := &networkingv1.Ingress{
			TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      workload,
				Namespace: ns,
				Labels:    map[string]string{"app": workload},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{
					Host: host,
					IngressRuleValue: networkingv1.IngressRuleValue{
						HTTP: &networkingv1.HTTPIngressRuleValue{
							Paths: []networkingv1.HTTPIngressPath{{
								Path:     "/",
								PathType: &pathType,
								Backend: networkingv1.IngressBackend{
									Service: &networkingv1.IngressServiceBackend{
										Name: workload,
										Port: networkingv1.ServiceBackendPort{Number: in.ServicePort},
									},
								},
							}},
						},
					},
				}},
			},
		}
		if cls := strings.TrimSpace(in.IngressClass); cls != "" {
			ing.Spec.IngressClassName = &cls
		}
		_, ingYAML, err := SanitizeIngress(ing, header)
		if err != nil {
			return nil, nil, err
		}
		files["ingress.yaml"] = ingYAML
		resources = append(resources, "ingress.yaml")
	}

	// 初始化种子 kustomization.yaml 并走统一 Patch 构建器
	seedKust := KustomizationFile{
		APIVersion: "kustomize.config.k8s.io/v1beta1",
		Kind:       "Kustomization",
		Resources:  resources,
	}
	seedBytes, err := sigsyaml.Marshal(seedKust)
	if err != nil {
		return nil, nil, err
	}
	files["kustomization.yaml"] = RenderBanner(header) + string(seedBytes)

	patchReq := PatchUpdateRequest{
		Header:          header,
		WorkloadKind:    "Deployment",
		WorkloadName:    workload,
		TargetContainer: targetContainer,
		HPAManaged:      in.HPAManaged,
		Image:           &img,
		Envs:            in.Envs,
	}
	if !in.HPAManaged {
		r := replicas
		patchReq.Replicas = &r
	}
	if ps := strings.TrimSpace(in.PullSecretName); ps != "" {
		patchReq.PullSecretName = &ps
	}
	if in.CPURequest != "" || in.MemoryRequest != "" || in.CPULimit != "" || in.MemoryLimit != "" {
		rq := &ResourceQuotaPatch{}
		if in.CPURequest != "" {
			v := in.CPURequest
			rq.CPURequest = &v
		}
		if in.MemoryRequest != "" {
			v := in.MemoryRequest
			rq.MemoryRequest = &v
		}
		if in.CPULimit != "" {
			v := in.CPULimit
			rq.CPULimit = &v
		}
		if in.MemoryLimit != "" {
			v := in.MemoryLimit
			rq.MemoryLimit = &v
		}
		patchReq.Resources = rq
	}

	kustYAML, rendered, _, err := ApplyPatchUpdate(files, patchReq)
	if err != nil {
		return nil, nil, err
	}
	files["kustomization.yaml"] = kustYAML
	return files, rendered, nil
}

func setQuantity(rl corev1.ResourceList, name corev1.ResourceName, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	q, err := resource.ParseQuantity(trimmed)
	if err != nil {
		return err
	}
	rl[name] = q
	return nil
}

func buildK8sProbe(spec *ProbeSpec, fallbackPort int32) *corev1.Probe {
	delay := spec.InitialDelaySeconds
	if delay <= 0 {
		delay = 10
	}
	period := spec.PeriodSeconds
	if period <= 0 {
		period = 10
	}
	p := &corev1.Probe{
		InitialDelaySeconds: delay,
		PeriodSeconds:       period,
	}

	switch strings.ToLower(strings.TrimSpace(spec.Type)) {
	case "exec":
		p.ProbeHandler = corev1.ProbeHandler{
			Exec: &corev1.ExecAction{Command: append([]string(nil), spec.Command...)},
		}
		return p
	case "grpc":
		port := spec.Port
		if port <= 0 {
			port = fallbackPort
		}
		if port <= 0 {
			port = 8080
		}
		var svc *string
		if s := strings.TrimSpace(spec.Service); s != "" {
			svc = &s
		}
		p.ProbeHandler = corev1.ProbeHandler{
			GRPC: &corev1.GRPCAction{Port: port, Service: svc},
		}
		return p
	case "tcp":
		var portVal intstr.IntOrString
		if pn := strings.TrimSpace(spec.PortName); pn != "" {
			portVal = intstr.FromString(pn)
		} else {
			port := spec.Port
			if port <= 0 {
				port = fallbackPort
			}
			if port <= 0 {
				port = 8080
			}
			portVal = intstr.FromInt32(port)
		}
		p.ProbeHandler = corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Port: portVal},
		}
		return p
	default:
		httpPath := strings.TrimSpace(spec.Path)
		if httpPath == "" {
			httpPath = "/healthz"
		}
		var portVal intstr.IntOrString
		if pn := strings.TrimSpace(spec.PortName); pn != "" {
			portVal = intstr.FromString(pn)
		} else {
			port := spec.Port
			if port <= 0 {
				port = fallbackPort
			}
			if port <= 0 {
				port = 8080
			}
			portVal = intstr.FromInt32(port)
		}
		action := &corev1.HTTPGetAction{
			Path: httpPath,
			Port: portVal,
		}
		if strings.EqualFold(strings.TrimSpace(spec.Scheme), "HTTPS") {
			action.Scheme = corev1.URISchemeHTTPS
		}
		p.ProbeHandler = corev1.ProbeHandler{HTTPGet: action}
		return p
	}
}
