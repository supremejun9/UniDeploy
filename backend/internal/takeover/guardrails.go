package takeover

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/sync/errgroup"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// 深度护栏差异级别（独立于渲染一致性验证的 SeverityNone/Major/Minor）
const (
	GuardrailBlock = "block" // 命中即拦截接管执行
	GuardrailWarn  = "warn"  // 需人工确认影响面
	GuardrailInfo  = "info"  // 仅提示，不拦截
)

// GuardrailFinding 深度护栏发现项
type GuardrailFinding struct {
	Kind     string `json:"kind"`     // plaintext_env / hpa_conflict / extra_workload / sidecar
	Severity string `json:"severity"` // block / warn / info
	Target   string `json:"target,omitempty"`
	Message  string `json:"message"`
}

// StatefulSetLister / CronJobLister / HPALister / ServiceLister / IngressLister 抽象伴生资源列表能力
type (
	StatefulSetLister interface {
		List(ctx context.Context, opts metav1.ListOptions) (*appsv1.StatefulSetList, error)
	}
	CronJobLister interface {
		List(ctx context.Context, opts metav1.ListOptions) (*batchv1.CronJobList, error)
	}
	HPALister interface {
		List(ctx context.Context, opts metav1.ListOptions) (*autoscalingv2.HorizontalPodAutoscalerList, error)
	}
	// HPAListerV1 兼容旧版 K8s 集群（未启用 autoscaling/v2 时降级使用 autoscaling/v1）
	HPAListerV1 interface {
		List(ctx context.Context, opts metav1.ListOptions) (*autoscalingv1.HorizontalPodAutoscalerList, error)
	}
	ServiceLister interface {
		List(ctx context.Context, opts metav1.ListOptions) (*corev1.ServiceList, error)
	}
	IngressLister interface {
		List(ctx context.Context, opts metav1.ListOptions) (*networkingv1.IngressList, error)
	}
)

// CompanionListers 伴生资源列表器集合（任一项可为 nil，nil 视为该类资源不可探测、跳过）
type CompanionListers struct {
	StatefulSets StatefulSetLister
	CronJobs     CronJobLister
	HPAs         HPALister
	HPAsV1       HPAListerV1
	Services     ServiceLister
	Ingresses    IngressLister
}

// WithCompanions 注入伴生资源列表器（未注入时仅做 Deployment 内生检查）
func (s *Scanner) WithCompanions(c CompanionListers) *Scanner {
	s.companions = &c
	return s
}

// sensitiveEnvRe 明文敏感环境变量键名特征：值直接写在 env.value 而非引用 Secret/ConfigMap
var sensitiveEnvRe = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)`)

// nonSensitiveEnvSuffixRe 排除非敏感配置项（长度限制、过期时间、文件路径、Header 名、开关等），避免误报
var nonSensitiveEnvSuffixRe = regexp.MustCompile(`(?i)(_(min|max)_length|_length|_len|_expire(_seconds|_ms|_minutes|_hours|_days)?|_ttl(_seconds|_ms)?|_timeout(_seconds|_ms)?|_path|_file|_dir|_header(_name)?|_name|_type|_enabled|_disabled|_required|_mode|_format|_algorithm|_alg|_issuer|_audience|_prefix|_suffix|_count|_retries|_limit|_policy)$`)

// credentialURIRe 识别环境变量值中内嵌明文凭证的 URI（如 postgres://user:pass@host、redis://:pass@host）
var credentialURIRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`)

// inlineSecretFlagRe 识别命令行参数/JVM 参数中内嵌的明文凭证（如 -Dspring.datasource.password=xxx）
var inlineSecretFlagRe = regexp.MustCompile(`(?i)(?:^|[\s,=;])(?:-D|--)?[a-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key)\s*=\s*[^\s"'$]+`)

// PlaintextSensitiveEnvs 收集 Deployment（含 init 容器）中明文写入值的敏感环境变量键，
// 返回 "容器名/ENV_KEY" 形式列表（排序保证确定性）
func PlaintextSensitiveEnvs(d *appsv1.Deployment) []string {
	if d == nil {
		return nil
	}
	var out []string
	containers := d.Spec.Template.Spec.Containers
	for i := range containers {
		out = appendSensitive(out, containers[i].Name, containers[i].Env)
	}
	for i := range d.Spec.Template.Spec.InitContainers {
		out = appendSensitive(out, d.Spec.Template.Spec.InitContainers[i].Name, d.Spec.Template.Spec.InitContainers[i].Env)
	}
	sort.Strings(out)
	return out
}

func appendSensitive(out []string, container string, envs []corev1.EnvVar) []string {
	for _, e := range envs {
		if e.Value == "" || e.ValueFrom != nil {
			continue
		}
		keySensitive := sensitiveEnvRe.MatchString(e.Name) && !nonSensitiveEnvSuffixRe.MatchString(e.Name)
		valSensitive := credentialURIRe.MatchString(e.Value) || inlineSecretFlagRe.MatchString(e.Value)
		if keySensitive || valSensitive {
			out = append(out, container+"/"+e.Name)
		}
	}
	return out
}

// SidecarNames 返回主容器（containers[0]）之外的容器名
func SidecarNames(d *appsv1.Deployment) []string {
	if d == nil || len(d.Spec.Template.Spec.Containers) <= 1 {
		return nil
	}
	out := make([]string, 0, len(d.Spec.Template.Spec.Containers)-1)
	for _, c := range d.Spec.Template.Spec.Containers[1:] {
		out = append(out, c.Name)
	}
	return out
}

// selectorMatches 判断 workload 选择器是否命中目标标签集（全部 matchLabels 键值存在即命中）
func selectorMatches(matchLabels, labels map[string]string) bool {
	if len(matchLabels) == 0 {
		return false
	}
	for k, v := range matchLabels {
		if labels[k] != v {
			return false
		}
	}
	return true
}

type hpaTarget struct {
	Namespace string
	Kind      string
	Name      string
}

func isAutoscalingV2Unsupported(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "could not find the requested resource") || strings.Contains(msg, "no matches for kind")
}

// scanCompanions 使用 errgroup 并发列出伴生资源（尊重 ctx 超时）：
// StatefulSet/CronJob/Service/Ingress 失败降级为空集不阻塞扫描；HPA 失败记录 hpaErr（支持 autoscaling/v2 404 时
// 自动降级到 autoscaling/v1），由扫描侧暴露告警并在执行侧 fail-closed 拦截。
func (s *Scanner) scanCompanions(ctx context.Context) (sts []appsv1.StatefulSet, jobs []batchv1.CronJob, svcs []corev1.Service, ings []networkingv1.Ingress, hpas []hpaTarget, hpaErr error) {
	if s.companions == nil {
		return nil, nil, nil, nil, nil, nil
	}
	var g errgroup.Group
	if s.companions.StatefulSets != nil {
		lister := s.companions.StatefulSets
		g.Go(func() error {
			if list, err := lister.List(ctx, metav1.ListOptions{}); err == nil && list != nil {
				sts = list.Items
			}
			return nil
		})
	}
	if s.companions.CronJobs != nil {
		lister := s.companions.CronJobs
		g.Go(func() error {
			if list, err := lister.List(ctx, metav1.ListOptions{}); err == nil && list != nil {
				jobs = list.Items
			}
			return nil
		})
	}
	if s.companions.Services != nil {
		lister := s.companions.Services
		g.Go(func() error {
			if list, err := lister.List(ctx, metav1.ListOptions{}); err == nil && list != nil {
				svcs = list.Items
			}
			return nil
		})
	}
	if s.companions.Ingresses != nil {
		lister := s.companions.Ingresses
		g.Go(func() error {
			if list, err := lister.List(ctx, metav1.ListOptions{}); err == nil && list != nil {
				ings = list.Items
			}
			return nil
		})
	}
	if s.companions.HPAs != nil || s.companions.HPAsV1 != nil {
		v2Lister := s.companions.HPAs
		v1Lister := s.companions.HPAsV1
		g.Go(func() error {
			if v2Lister != nil {
				list, err := v2Lister.List(ctx, metav1.ListOptions{})
				if err == nil {
					if list != nil {
						targets := make([]hpaTarget, 0, len(list.Items))
						for _, hpa := range list.Items {
							targets = append(targets, hpaTarget{
								Namespace: hpa.Namespace,
								Kind:      hpa.Spec.ScaleTargetRef.Kind,
								Name:      hpa.Spec.ScaleTargetRef.Name,
							})
						}
						hpas = targets
					}
					return nil
				}
				if !isAutoscalingV2Unsupported(err) || v1Lister == nil {
					if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
						hpaErr = err
					}
					return nil
				}
			}
			if v1Lister != nil {
				list, err := v1Lister.List(ctx, metav1.ListOptions{})
				if err != nil {
					if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
						hpaErr = err
					}
					return nil
				}
				if list != nil {
					targets := make([]hpaTarget, 0, len(list.Items))
					for _, hpa := range list.Items {
						targets = append(targets, hpaTarget{
							Namespace: hpa.Namespace,
							Kind:      hpa.Spec.ScaleTargetRef.Kind,
							Name:      hpa.Spec.ScaleTargetRef.Name,
						})
					}
					hpas = targets
				}
			}
			return nil
		})
	}
	_ = g.Wait()
	return sts, jobs, svcs, ings, hpas, hpaErr
}

func ingressTargetsAnyService(ing *networkingv1.Ingress, svcSet map[string]bool) bool {
	if ing == nil || len(svcSet) == 0 {
		return false
	}
	if ing.Spec.DefaultBackend != nil && ing.Spec.DefaultBackend.Service != nil && svcSet[ing.Spec.DefaultBackend.Service.Name] {
		return true
	}
	for i := range ing.Spec.Rules {
		httpRule := ing.Spec.Rules[i].HTTP
		if httpRule == nil {
			continue
		}
		for j := range httpRule.Paths {
			if httpRule.Paths[j].Backend.Service != nil && svcSet[httpRule.Paths[j].Backend.Service.Name] {
				return true
			}
		}
	}
	return false
}

// annotateGuardrails 在扫描结果上标注深度护栏信息与伴生资源：
// HPA 自动标记为 hpa_managed=true 副本免管；探测失败记录 hpaWarn（执行侧 fail-closed）。
func (s *Scanner) annotateGuardrails(items []DiscoveredDeployment, sts []appsv1.StatefulSet, jobs []batchv1.CronJob, svcs []corev1.Service, ings []networkingv1.Ingress, hpas []hpaTarget, hpaErr error) {
	hpaWarn := ""
	if hpaErr != nil {
		hpaWarn = hpaErr.Error()
	}
	for i := range items {
		d := items[i].Deployment
		info := &items[i].Info
		info.Sidecars = SidecarNames(d)
		info.PlaintextSensitiveEnv = PlaintextSensitiveEnvs(d)
		info.HPAProbeWarning = hpaWarn
		for _, hpa := range hpas {
			if hpa.Namespace == d.Namespace && hpa.Kind == "Deployment" && hpa.Name == d.Name {
				info.HasHPA = true
				info.HPAManaged = true
				break
			}
		}
		selector := map[string]string{}
		if d.Spec.Selector != nil {
			selector = d.Spec.Selector.MatchLabels
		}
		podLabels := d.Spec.Template.Labels
		if len(podLabels) == 0 {
			podLabels = selector
		}

		svcSet := map[string]bool{}
		for j := range svcs {
			svc := &svcs[j]
			if svc.Namespace != d.Namespace || len(svc.Spec.Selector) == 0 {
				continue
			}
			if selectorMatches(svc.Spec.Selector, podLabels) {
				info.Services = append(info.Services, svc.Name)
				items[i].Services = append(items[i].Services, svc.DeepCopy())
				svcSet[svc.Name] = true
			}
		}
		sort.Strings(info.Services)
		info.HasService = len(info.Services) > 0

		if len(svcSet) > 0 {
			for j := range ings {
				ing := &ings[j]
				if ing.Namespace != d.Namespace {
					continue
				}
				if ingressTargetsAnyService(ing, svcSet) {
					info.Ingresses = append(info.Ingresses, ing.Name)
					items[i].Ingresses = append(items[i].Ingresses, ing.DeepCopy())
				}
			}
			sort.Strings(info.Ingresses)
			info.HasIngress = len(info.Ingresses) > 0
		}

		for _, w := range sts {
			if w.Namespace != d.Namespace {
				continue
			}
			if w.Name == d.Name || selectorMatches(selector, w.Spec.Template.Labels) {
				info.CompanionWorkloads = append(info.CompanionWorkloads, "StatefulSet/"+w.Name)
			}
		}
		for _, j := range jobs {
			if j.Namespace != d.Namespace {
				continue
			}
			if j.Name == d.Name || selectorMatches(selector, j.Spec.JobTemplate.Spec.Template.Labels) {
				info.CompanionWorkloads = append(info.CompanionWorkloads, "CronJob/"+j.Name)
			}
		}
		sort.Strings(info.CompanionWorkloads)
	}
}

// GuardrailFindings 汇总单个扫描结果条目的护栏发现项（block/warn/info）：
// v2.0 中 HPA 关联不再作为硬阻断（block），而是以 hpa_managed=true 副本免管态安全纳管；
// HPA 探测权限不足（HPAProbeWarning 非空）与明文敏感环境变量仍保持 block 阻断。
func GuardrailFindings(info ScannedDeployment) []GuardrailFinding {
	var out []GuardrailFinding
	if len(info.PlaintextSensitiveEnv) > 0 {
		shown := info.PlaintextSensitiveEnv
		if len(shown) > 5 {
			shown = shown[:5]
		}
		out = append(out, GuardrailFinding{
			Kind:     "plaintext_env",
			Severity: GuardrailBlock,
			Message: fmt.Sprintf("检测到明文敏感环境变量（%s%s）：纳管会把 env 原样写入 GitOps 仓，请先改为 Secret 引用（valueFrom.secretKeyRef）再导入",
				strings.Join(shown, "、"), pluralSuffix(len(info.PlaintextSensitiveEnv), 5)),
		})
	}
	if info.HasHPA || info.HPAManaged {
		out = append(out, GuardrailFinding{
			Kind:     "hpa_managed",
			Severity: GuardrailInfo,
			Message:  "检测到 HPA 管理副本数：将以副本免管模式（hpa_managed=true）安全纳管，自动省略 Git 清单 replicas 并向 ArgoCD 注入 /spec/replicas 免管",
		})
	}
	if info.HPAProbeWarning != "" {
		out = append(out, GuardrailFinding{
			Kind:     "hpa_probe_failed",
			Severity: GuardrailBlock,
			Message:  "HPA 探测失败，无法确认是否存在副本管理策略，已拒绝继续导入（请检查集群 autoscaling List 权限或连接状态）: " + info.HPAProbeWarning,
		})
	}
	if len(info.CompanionWorkloads) > 0 {
		out = append(out, GuardrailFinding{
			Kind:     "extra_workload",
			Severity: GuardrailWarn,
			Target:   strings.Join(info.CompanionWorkloads, "、"),
			Message:  "同名应用存在其他工作负载形态，本次导入仅覆盖 Deployment，其余工作负载仍游离在 GitOps 之外",
		})
	}
	if len(info.Sidecars) > 0 {
		out = append(out, GuardrailFinding{
			Kind:     "sidecar",
			Severity: GuardrailInfo,
			Target:   strings.Join(info.Sidecars, "、"),
			Message:  "检测到 sidecar 容器：将随 deployment.yaml 原样保留，平台镜像发布仅作用于目标主容器",
		})
	}
	return out
}

// HasBlockingGuardrail 是否存在阻断级（block）发现项
func HasBlockingGuardrail(info ScannedDeployment) bool {
	for _, f := range GuardrailFindings(info) {
		if f.Severity == GuardrailBlock {
			return true
		}
	}
	return false
}

func pluralSuffix(total, shown int) string {
	if total > shown {
		return fmt.Sprintf(" 等 %d 处", total)
	}
	return ""
}
