package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

const (
	DiagnosisCategoryOOM        = "oom"
	DiagnosisCategoryCrash      = "crash"
	DiagnosisCategoryImagePull  = "image_pull"
	DiagnosisCategoryScheduling = "scheduling"
	DiagnosisCategoryProbe      = "probe"
	DiagnosisCategoryTimeout    = "timeout"
	DiagnosisCategoryUnknown    = "unknown"
)

// SetDiagnoseFailureFn 注入集群侧实时失败根因诊断钩子（Phase 3.3 装配 Track C1 k8s 诊断函数）。
func (s *DeploymentService) SetDiagnoseFailureFn(fn func(ctx context.Context, kubeconfig []byte, namespace, workloadKind, workloadName, targetContainer string) (*model.DeploymentDiagnosis, error)) {
	s.DiagnoseFailureFn = fn
}

// GetDeploymentDiagnosis 获取部署记录的一句话失败根因诊断：
// 优先返回已持久化诊断结果；否则从 TerminalSnapshot / ErrorMessage / 可选 DiagnoseFailureFn 计算并落库返回。
func (s *DeploymentService) GetDeploymentDiagnosis(ctx context.Context, deploymentID string) (*model.DeploymentDiagnosis, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if record.Diagnosis != nil && strings.TrimSpace(record.Diagnosis.Category) != "" {
		return record.Diagnosis, nil
	}
	diag := s.computeFailureDiagnosis(ctx, record)
	if diag != nil && record.Status == model.DeploymentStatusFailed {
		if serr := s.deploys.SaveDiagnosis(ctx, record.ID, diag); serr != nil {
			logger.WithCtx(ctx).Warn("保存部署失败根因诊断失败", zap.String("deployment", record.ID), zap.Error(serr))
		}
		record.Diagnosis = diag
	}
	return diag, nil
}

// computeAndPersistFailureDiagnosis 部署收敛为 failed 时自动计算并落库一句话诊断（非阻断）。
func (s *DeploymentService) computeAndPersistFailureDiagnosis(ctx context.Context, record *model.DeploymentRecord) {
	if record == nil || record.Status != model.DeploymentStatusFailed {
		return
	}
	if record.Diagnosis != nil && strings.TrimSpace(record.Diagnosis.Category) != "" {
		return
	}
	diag := s.computeFailureDiagnosis(ctx, record)
	if diag == nil {
		return
	}
	if err := s.deploys.SaveDiagnosis(ctx, record.ID, diag); err != nil {
		logger.WithCtx(ctx).Warn("落库部署失败根因诊断失败", zap.String("deployment", record.ID), zap.Error(err))
		return
	}
	record.Diagnosis = diag
}

func (s *DeploymentService) computeFailureDiagnosis(ctx context.Context, record *model.DeploymentRecord) *model.DeploymentDiagnosis {
	if record == nil {
		return nil
	}
	// 1) 优先从已采集的不可变 TerminalSnapshot 精确分析（零额外网络开销）
	diag := DiagnoseDeploymentFromSnapshot(record)
	if diag != nil && diag.Category != DiagnosisCategoryUnknown {
		return diag
	}
	// 2) 若配置了外部实时诊断钩子（Track C1）且环境具备 kubeconfig，则调用实时诊断补充证据
	if s.DiagnoseFailureFn != nil {
		env := record.Environment
		if env == nil && s.envs != nil {
			env, _ = s.envs.FindByID(ctx, record.EnvironmentID)
		}
		app := record.Application
		if app == nil && s.apps != nil {
			app, _ = s.apps.FindByID(ctx, record.ApplicationID)
		}
		if env != nil && strings.TrimSpace(env.K8sKubeconfig) != "" && app != nil {
			binding, _ := s.envBinding(ctx, app, env.ID)
			ns := deploymentNamespace(record, app)
			workloadKind := model.WorkloadKindDeployment
			if binding != nil && strings.TrimSpace(binding.WorkloadKind) != "" {
				workloadKind = binding.WorkloadKind
			} else if record.Target != nil && strings.TrimSpace(record.Target.WorkloadKind) != "" {
				workloadKind = record.Target.WorkloadKind
			}
			workloadName := recordEffectiveWorkloadName(record, binding, app.Name)
			targetContainer := ""
			if binding != nil && strings.TrimSpace(binding.TargetContainer) != "" {
				targetContainer = binding.TargetContainer
			} else if record.Target != nil {
				targetContainer = record.Target.TargetContainer
			}
			diagCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			liveDiag, err := s.DiagnoseFailureFn(diagCtx, []byte(env.K8sKubeconfig), ns, workloadKind, workloadName, targetContainer)
			cancel()
			if err == nil && liveDiag != nil && strings.TrimSpace(liveDiag.Category) != "" {
				if liveDiag.DiagnosedAt.IsZero() {
					liveDiag.DiagnosedAt = time.Now().UTC()
				}
				return liveDiag
			}
		}
	}
	return diag
}

// DiagnoseDeploymentFromSnapshot 基于部署终态快照（Pods / Events / PodLogs）与 ErrorMessage 进行确定性一句话根因归类。
func DiagnoseDeploymentFromSnapshot(record *model.DeploymentRecord) *model.DeploymentDiagnosis {
	now := time.Now().UTC()
	if record == nil {
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryUnknown,
			Summary:     "暂无部署失败诊断信息",
			DiagnosedAt: now,
		}
	}

	var corpus []string
	if msg := strings.TrimSpace(record.ErrorMessage); msg != "" {
		corpus = append(corpus, msg)
	}

	if snap := record.TerminalSnapshot; snap != nil {
		// 1. 容器状态直检（最高优先级：OOMKilled / ImagePullBackOff / CrashLoopBackOff）
		for _, pod := range snap.Pods {
			for _, c := range pod.Containers {
				reason := strings.TrimSpace(c.StateReason)
				lowerReason := strings.ToLower(reason)
				switch {
				case strings.Contains(lowerReason, "oomkilled"):
					return &model.DeploymentDiagnosis{
						Category:    DiagnosisCategoryOOM,
						Summary:     fmt.Sprintf("容器 %s 因内存超出上限被系统 OOMKilled（Pod: %s）", c.Name, pod.Name),
						Evidence:    truncateDiagnosisText(fmt.Sprintf("pod=%s container=%s state=%s reason=%s restarts=%d", pod.Name, c.Name, c.State, reason, c.Restarts)),
						Suggestion:  "建议在部署配置中调大容器 memory limit，并核查应用堆内存参数或内存泄漏",
						DiagnosedAt: now,
					}
				case strings.Contains(lowerReason, "imagepullbackoff") || strings.Contains(lowerReason, "errimagepull") || strings.Contains(lowerReason, "invalidimagename"):
					return &model.DeploymentDiagnosis{
						Category:    DiagnosisCategoryImagePull,
						Summary:     fmt.Sprintf("容器 %s 镜像拉取失败（%s，镜像: %s）", c.Name, reason, c.Image),
						Evidence:    truncateDiagnosisText(fmt.Sprintf("pod=%s container=%s image=%s reason=%s", pod.Name, c.Name, c.Image, reason)),
						Suggestion:  "请确认目标镜像 Tag 已推送到仓库、仓库地址正确，且镜像拉取凭证未过期",
						DiagnosedAt: now,
					}
				}
			}
		}

		// 2. K8s Events 检出（调度失败 / 探针失败 / 镜像拉取 / OOM / 崩溃）
		for _, ev := range snap.Events {
			text := strings.TrimSpace(ev.Reason + ": " + ev.Message)
			if text != ":" {
				corpus = append(corpus, text)
			}
			lower := strings.ToLower(text)
			switch {
			case strings.Contains(lower, "oomkilled") || strings.Contains(lower, "out of memory"):
				return &model.DeploymentDiagnosis{
					Category:    DiagnosisCategoryOOM,
					Summary:     "容器内存超限触发 OOMKilled，进程被内核终止",
					Evidence:    truncateDiagnosisText(text),
					Suggestion:  "建议在部署配置中调大 memory limit，并检查应用内存占用峰值",
					DiagnosedAt: now,
				}
			case strings.Contains(lower, "imagepullbackoff") || strings.Contains(lower, "errimagepull") ||
				strings.Contains(lower, "manifest unknown") || strings.Contains(lower, "pull access denied") ||
				strings.Contains(lower, "failed to pull image"):
				return &model.DeploymentDiagnosis{
					Category:    DiagnosisCategoryImagePull,
					Summary:     "镜像拉取失败（ImagePullBackOff / ErrImagePull）",
					Evidence:    truncateDiagnosisText(text),
					Suggestion:  "请核对镜像名称/Tag 是否存在，以及目标命名空间内的镜像拉取凭证权限",
					DiagnosedAt: now,
				}
			case strings.Contains(lower, "failedscheduling") || strings.Contains(lower, "unschedulable") ||
				strings.Contains(lower, "insufficient cpu") || strings.Contains(lower, "insufficient memory") ||
				strings.Contains(lower, "node(s) didn't match") || strings.Contains(lower, "untolerated taint"):
				return &model.DeploymentDiagnosis{
					Category:    DiagnosisCategoryScheduling,
					Summary:     "集群节点资源不足或调度约束不满足，Pod 无法调度",
					Evidence:    truncateDiagnosisText(text),
					Suggestion:  "建议降低容器 CPU/内存 request、扩容集群节点或检查节点亲和性与污点配置",
					DiagnosedAt: now,
				}
			case strings.Contains(lower, "readiness probe failed") || strings.Contains(lower, "liveness probe failed") ||
				strings.Contains(lower, "startup probe failed") || (strings.EqualFold(ev.Reason, "Unhealthy") && strings.Contains(lower, "probe")):
				return &model.DeploymentDiagnosis{
					Category:    DiagnosisCategoryProbe,
					Summary:     "容器健康检查探针失败（Readiness/Liveness Probe Failed）",
					Evidence:    truncateDiagnosisText(text),
					Suggestion:  "请确认探针路径/端口与服务实际监听端口一致，并检查应用启动耗时是否超过探针阈值",
					DiagnosedAt: now,
				}
			}
		}

		// 3. 容器 CrashLoopBackOff / 异常退出 / 重启检出
		for _, pod := range snap.Pods {
			for _, c := range pod.Containers {
				reason := strings.TrimSpace(c.StateReason)
				lowerReason := strings.ToLower(reason)
				if strings.Contains(lowerReason, "crashloopbackoff") ||
					strings.Contains(lowerReason, "runcontainererror") ||
					strings.Contains(lowerReason, "createcontainerconfigerror") ||
					strings.EqualFold(reason, "error") ||
					c.Restarts > 0 {
					evidence := fmt.Sprintf("pod=%s container=%s state=%s reason=%s restarts=%d", pod.Name, c.Name, c.State, reason, c.Restarts)
					for _, logEntry := range snap.PodLogs {
						if logEntry.Pod == pod.Name && strings.TrimSpace(logEntry.Log) != "" {
							evidence = evidence + " | " + lastNonEmptyLine(logEntry.Log)
							break
						}
					}
					return &model.DeploymentDiagnosis{
						Category:    DiagnosisCategoryCrash,
						Summary:     fmt.Sprintf("容器 %s 启动后持续崩溃重启（%s，已重启 %d 次）", c.Name, nonEmptyOr(reason, "CrashLoopBackOff"), c.Restarts),
						Evidence:    truncateDiagnosisText(evidence),
						Suggestion:  "请查看崩溃前容器日志（--previous），排查启动报错、环境变量/配置缺失或下游依赖连接异常",
						DiagnosedAt: now,
					}
				}
			}
		}

		for _, logEntry := range snap.PodLogs {
			if strings.TrimSpace(logEntry.Log) != "" {
				corpus = append(corpus, logEntry.Log)
			}
		}
	}

	// 4. 综合语料 + ErrorMessage 兜底分类（支持无快照/无集群直连场景）
	joined := strings.Join(corpus, "\n")
	lowerJoined := strings.ToLower(joined)
	evidence := truncateDiagnosisText(nonEmptyOr(strings.TrimSpace(record.ErrorMessage), lastNonEmptyLine(joined)))

	switch {
	case strings.Contains(lowerJoined, "oomkilled") || strings.Contains(lowerJoined, "out of memory") || strings.Contains(lowerJoined, "exit code 137"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryOOM,
			Summary:     "容器因内存超限被系统 OOMKilled（退出码 137）",
			Evidence:    evidence,
			Suggestion:  "建议在部署配置中调大容器 memory limit，并排查应用内存泄漏",
			DiagnosedAt: now,
		}
	case strings.Contains(lowerJoined, "imagepullbackoff") || strings.Contains(lowerJoined, "errimagepull") ||
		strings.Contains(lowerJoined, "manifest unknown") || strings.Contains(lowerJoined, "pull access denied"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryImagePull,
			Summary:     "镜像拉取失败（ImagePullBackOff / ErrImagePull）",
			Evidence:    evidence,
			Suggestion:  "请确认目标镜像已成功推送、Tag 拼写正确且拉取凭证有效",
			DiagnosedAt: now,
		}
	case strings.Contains(lowerJoined, "insufficient cpu") || strings.Contains(lowerJoined, "insufficient memory") ||
		strings.Contains(lowerJoined, "unschedulable") || strings.Contains(lowerJoined, "failedscheduling"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryScheduling,
			Summary:     "集群节点资源不足或无法满足调度条件（Unschedulable）",
			Evidence:    evidence,
			Suggestion:  "建议调小 CPU/内存 request、扩容集群节点或检查节点调度标签与污点",
			DiagnosedAt: now,
		}
	case strings.Contains(lowerJoined, "readiness probe failed") || strings.Contains(lowerJoined, "liveness probe failed") ||
		strings.Contains(lowerJoined, "startup probe failed"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryProbe,
			Summary:     "容器健康检查探针未通过（Readiness/Liveness Probe Failed）",
			Evidence:    evidence,
			Suggestion:  "请核对探针路径、端口及超时参数，并排查应用健康接口响应异常",
			DiagnosedAt: now,
		}
	case strings.Contains(lowerJoined, "crashloopbackoff") || strings.Contains(lowerJoined, "back-off restarting failed container"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryCrash,
			Summary:     "应用容器启动后持续崩溃重启（CrashLoopBackOff）",
			Evidence:    evidence,
			Suggestion:  "请查看崩溃前容器日志（--previous），排查应用启动异常或缺失依赖配置",
			DiagnosedAt: now,
		}
	case strings.Contains(lowerJoined, "超时") || strings.Contains(lowerJoined, "timeout") ||
		strings.Contains(lowerJoined, "deadline exceeded") || strings.Contains(lowerJoined, "progressdeadlineexceeded"):
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryTimeout,
			Summary:     "部署在观察窗口内未能收敛（超时）",
			Evidence:    evidence,
			Suggestion:  "请结合 K8s 事件与容器日志排查卡住原因（如镜像拉取缓慢、探针未就绪或外部依赖阻塞）",
			DiagnosedAt: now,
		}
	default:
		summary := "部署未能收敛，请结合事件与容器日志进一步排查"
		if strings.TrimSpace(record.ErrorMessage) != "" {
			summary = truncateDiagnosisText(strings.TrimSpace(record.ErrorMessage))
		}
		return &model.DeploymentDiagnosis{
			Category:    DiagnosisCategoryUnknown,
			Summary:     summary,
			Evidence:    evidence,
			Suggestion:  "请查看部署详情页的事件列表与 Pod 日志定位具体原因",
			DiagnosedAt: now,
		}
	}
}

func truncateDiagnosisText(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 500 {
		return s
	}
	return s[:497] + "..."
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

func nonEmptyOr(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}
