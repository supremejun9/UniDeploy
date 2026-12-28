package service

import (
	"context"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

func ArgoCDApplicationName(appName string, envName string) string {
	return kustomize.ArgoCDApplicationName(appName, envName)
}

// recreatedEnvHistoryExists 同集群同名环境软删重建后，新旧记录 argoName/path 相同，
// 仅告警不阻断（ArgoCD 同名应用本就是同一对象，阻断会破坏合法重建流程）
func (s *DeploymentService) recreatedEnvHistoryExists(ctx context.Context, env *model.Environment, argoName string) (bool, error) {
	count, err := s.deploys.CountRecreatedEnvHistory(ctx, env.Name, env.K8sClusterURL, argoName, env.ID)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// LoadWorkloadTree 加载部署应用的 K8s 工作负载树（Deployment → Pod → Container）。
// 只返回本应用绑定的 EffectiveWorkloadName 工作负载：同 namespace 可能共存多个应用，整 namespace 返回会越权串显
func (s *DeploymentService) LoadWorkloadTree(ctx context.Context, deploymentID string) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(_ *model.Environment, kubeconfig []byte, namespace, workloadName string, _ *model.Application) (any, error) {
		tree, err := k8s.WorkloadTree(ctx, kubeconfig, namespace)
		if err != nil {
			return nil, err
		}
		out := make([]k8s.WorkloadDeployment, 0, 1)
		for _, node := range tree {
			if node.Name == workloadName {
				out = append(out, node)
			}
		}
		return out, nil
	})
}

// guardProdPodAccess 生产环境部署单 Pod 日志/事件读取门禁（与 PodHandler/PodService 同口径）：
//   - env.IsProduction == false 不限制；
//   - prodOpsEnabled == false 全局禁用返回 403；
//   - 生产环境要求 PermPodsLogs（admin 有效角色绕过，其余用户经 PermissionService fail-closed 判定）
func (s *DeploymentService) guardProdPodAccess(ctx context.Context, env *model.Environment, user middleware.CurrentUser, actionLabel string) error {
	if env == nil || !env.IsProduction {
		return nil
	}
	if !s.prodOpsEnabled {
		return errx.Forbidden("生产环境 " + actionLabel + " 已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）")
	}
	if user.IsAdmin() {
		return nil
	}
	if !s.hasPermFailClosed(ctx, user, model.PermPodsLogs) {
		return errx.Forbidden("生产环境 " + actionLabel + " 需要 pods:logs 权限")
	}
	return nil
}

// LoadPodEvents 加载部署应用的 Pod 事件（可按 Pod 过滤），只保留本应用工作负载的事件；
// 生产环境受 POD_PROD_OPERATIONS_ENABLED 与 pods:logs 双重门禁保护
func (s *DeploymentService) LoadPodEvents(ctx context.Context, deploymentID string, podName string, user middleware.CurrentUser) (any, error) {
	return s.withEnvKubeconfig(ctx, deploymentID, func(env *model.Environment, kubeconfig []byte, namespace, workloadName string, _ *model.Application) (any, error) {
		if err := s.guardProdPodAccess(ctx, env, user, "Pod 诊断"); err != nil {
			return nil, err
		}
		owned, err := deploymentPodNames(ctx, kubeconfig, namespace, workloadName)
		if err != nil {
			return nil, err
		}
		if podName != "" {
			if _, ok := owned[podName]; !ok {
				return nil, errx.NotFound("Pod 不属于该应用的 Deployment")
			}
		}
		events, err := k8s.ListPodEvents(ctx, kubeconfig, namespace, podName)
		if err != nil {
			return nil, err
		}
		out := make([]k8s.PodEvent, 0, len(events))
		for _, e := range events {
			// Deployment 自身事件（如扩缩容）与本应用 Pod 事件保留，其余对象不返回
			if _, ok := owned[e.ObjectName]; ok || e.ObjectName == workloadName {
				out = append(out, e)
			}
		}
		return out, nil
	})
}

// LoadPodLog 读取指定 Pod 容器日志（tailLines 行），Pod 须归属本应用工作负载；
// previous=true 读崩溃前的上一次容器实例日志；生产环境受 POD_PROD_OPERATIONS_ENABLED 与 pods:logs 双重门禁保护
func (s *DeploymentService) LoadPodLog(ctx context.Context, deploymentID string, podName string, container string, tailLines int64, previous bool, user middleware.CurrentUser) (string, error) {
	result, err := s.withEnvKubeconfig(ctx, deploymentID, func(env *model.Environment, kubeconfig []byte, namespace, workloadName string, _ *model.Application) (any, error) {
		if err := s.guardProdPodAccess(ctx, env, user, "Pod 日志"); err != nil {
			return nil, err
		}
		owned, err := deploymentPodNames(ctx, kubeconfig, namespace, workloadName)
		if err != nil {
			return nil, err
		}
		if _, ok := owned[podName]; !ok {
			return nil, errx.NotFound("Pod 不属于该应用的 Deployment")
		}
		log, err := k8s.GetPodLog(ctx, kubeconfig, namespace, podName, container, tailLines, previous)
		if err != nil {
			if k8s.IsPodLogInvalid(err) {
				return nil, errx.Validation("Pod 日志读取失败：容器不存在或请求无效，请确认容器名（" + strings.TrimSpace(strings.TrimPrefix(err.Error(), "读取 Pod 日志失败: ")) + "）")
			}
			return nil, err
		}
		return log, nil
	})
	if err != nil {
		return "", err
	}
	text, _ := result.(string)
	return text, nil
}

// deploymentPodNames 应用 Deployment 名下的 Pod 名集合（归属校验用）
func deploymentPodNames(ctx context.Context, kubeconfig []byte, namespace, workloadName string) (map[string]struct{}, error) {
	pods, err := k8s.ListDeploymentPods(ctx, kubeconfig, namespace, workloadName)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]struct{}, len(pods))
	for _, p := range pods {
		owned[p.Name] = struct{}{}
	}
	return owned, nil
}

// withEnvKubeconfig 加载部署记录与其环境的解密 kubeconfig，namespace 读记录落库值（旧记录回退应用名），workloadName 取 binding.EffectiveWorkloadName(app.Name)
func (s *DeploymentService) withEnvKubeconfig(ctx context.Context, deploymentID string, fn func(env *model.Environment, kubeconfig []byte, namespace, workloadName string, app *model.Application) (any, error)) (any, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.ServiceUnavailable("环境已删除，无法查询运行时状态")
		}
		return nil, err
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.ServiceUnavailable("应用已删除，无法查询运行时状态")
		}
		return nil, err
	}
	binding, berr := s.envBinding(ctx, app, env.ID)
	if berr != nil {
		return nil, berr
	}
	if app.Takeover != nil && app.Takeover.EnvironmentID != env.ID {
		if binding == nil || (binding.EnvironmentID != "" && binding.EnvironmentID != env.ID) {
			return nil, errx.Conflict("部署环境与当前应用绑定不一致")
		}
	}
	workloadName := recordEffectiveWorkloadName(record, binding, app.Name)
	return fn(env, []byte(env.K8sKubeconfig), deploymentNamespace(record, app), workloadName, app)
}

// commitPureGitOpsImageTag 纯 GitOps 强一致写入：在触碰 ArgoCD 之前校验镜像存在性并将目标镜像
// （或按历史 Commit 还原的目录快照）提交到 Git envs/<env>/<app>/kustomization.yaml；
// 非生产同名 Tag 重发或 Force == true 时自动写入新 restartedAt。
func (s *DeploymentService) commitPureGitOpsImageTag(ctx context.Context, app *model.Application, env *model.Environment, target model.DeploymentTarget, record *model.DeploymentRecord) (bool, error) {
	if target.ValuesPath == "" || record.ImageTag == "" {
		return false, nil
	}
	if s.applicationSvc == nil {
		return false, errx.ServiceUnavailable("GitOps 配置服务未装配，无法写入 Kustomize 配置")
	}
	if record.RollbackFrom == nil && env != nil {
		if digest, merr := s.applicationSvc.VerifyDeployImageManifestForRepo(ctx, app, env.ID, target.ImageRepository, record.ImageTag); merr != nil {
			return false, merr
		} else if record.ImageDigest == "" && digest != "" {
			record.ImageDigest = digest
		}
	}
	var (
		committed bool
		commitSHA string
		err       error
	)
	if target.RestoreValuesCommitSHA != "" {
		committed, commitSHA, err = s.applicationSvc.CommitValuesFromCommit(
			ctx, app.ID, target, target.RestoreValuesCommitSHA, record.ImageTag, record.Operator, record.ID,
		)
	} else {
		restartOnSameTag := env != nil && !env.IsProduction
		committed, commitSHA, err = s.applicationSvc.CommitImageTagForDeploy(
			ctx, app.ID, target, record.ImageTag, record.Operator, record.ID, restartOnSameTag, record.Force,
		)
	}
	if err != nil {
		logger.WithCtx(ctx).Warn("纯 GitOps 写入 Kustomize 清单失败，已中止部署",
			zap.String("deployment", record.ID), zap.String("app", app.Name),
			zap.String("image_tag", record.ImageTag), zap.Error(err))
		return false, err
	}
	if commitSHA != "" {
		record.GitCommitSHA = commitSHA
		if uerr := s.deploys.UpdateGitCommitSHA(ctx, record.ID, commitSHA); uerr != nil {
			logger.WithCtx(ctx).Warn("记录 GitOps Commit SHA 失败（不影响部署执行）",
				zap.String("deployment", record.ID), zap.String("commit_sha", commitSHA), zap.Error(uerr))
		}
	}
	if committed {
		logger.WithCtx(ctx).Info("纯 GitOps 已提交镜像版本至 Git Kustomize 目录",
			zap.String("deployment", record.ID), zap.String("app", app.Name),
			zap.String("image_tag", record.ImageTag), zap.String("commit_sha", commitSHA))
	}
	return committed, nil
}

// commitImageTagGit 镜像变更 Git 双写（仅保留给旧版在途回执确认兼容）
func (s *DeploymentService) commitImageTagGit(ctx context.Context, app *model.Application, target model.DeploymentTarget, record *model.DeploymentRecord, beforeCommit func(context.Context) error) {
	if s.applicationSvc == nil || target.ValuesPath == "" || record.ImageTag == "" {
		return
	}
	recordID, imageTag := record.ID, record.ImageTag
	committed, err := s.applicationSvc.CommitImageTag(ctx, app.ID, target, imageTag, record.Operator, recordID, beforeCommit)
	switch {
	case err != nil:
		logger.L.Warn("镜像变更 Git 双写失败（ArgoCD 参数已生效，values 文件仍为旧 tag）",
			zap.String("deployment", recordID), zap.String("app", app.Name),
			zap.String("image_tag", imageTag), zap.Error(err))
	case committed:
		logger.L.Info("镜像变更已双写 Git values",
			zap.String("deployment", recordID), zap.String("app", app.Name),
			zap.String("image_tag", imageTag))
	}
}

// authorize 生产部署发起授权（B9）：
//   - 非生产环境不额外限制（行为不变）；
//   - admin/ops 放行（现状不变）；
//   - developer 保持审批开关语义（RequireApproval 开 → 允许发起，由审批人把关）；
//   - 其他角色（自定义角色）默认拒绝（fail-closed）：仅当显式持有 deployments:create
//     且环境开启 RequireApproval 时允许发起——有权限只意味着「可发起申请」，
//     生产执行仍走审批链。PermissionService 未装配或权限查询失败一律拒绝并告警，
//     避免漏装配静默放行
