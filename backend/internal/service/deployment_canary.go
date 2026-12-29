package service

import (
	"context"
	"errors"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/safego"
)

// CanaryPromoteResult 金丝雀转全量发布响应。
type CanaryPromoteResult struct {
	CanaryRecord      *model.DeploymentRecord `json:"canary_record"`
	RolloutDeployment *model.DeploymentRecord `json:"rollout_deployment"`
}

// CanaryAbortResult 金丝雀中止清理响应。
type CanaryAbortResult struct {
	CanaryRecord *model.DeploymentRecord `json:"canary_record"`
}

// SetApplyCanaryFn 注入 1-Pod 金丝雀 Deployment 下发钩子（Phase 3.3 装配 Track C1）。
func (s *DeploymentService) SetApplyCanaryFn(fn func(ctx context.Context, kubeconfig []byte, canary *appsv1.Deployment) error) {
	s.ApplyCanaryFn = fn
}

// SetDeleteCanaryFn 注入 1-Pod 金丝雀 Deployment 清理钩子（Phase 3.3 装配 Track C1）。
func (s *DeploymentService) SetDeleteCanaryFn(fn func(ctx context.Context, kubeconfig []byte, namespace, canaryName string) error) {
	s.DeleteCanaryFn = fn
}

// createCanaryDeployment 执行轻量 1-Pod 金丝雀部署：
// 基于当前环境 Kustomize 渲染基线构造 1 副本金丝雀 Deployment，下发至集群后落库
// change_type="canary"、canary_enabled=true、canary_status="verifying"、status="success"（不阻塞后续正常发布/转全量）。
func (s *DeploymentService) createCanaryDeployment(
	ctx context.Context,
	app *model.Application,
	env *model.Environment,
	binding *model.GitOpsBinding,
	target model.DeploymentTarget,
	imageTag string,
	imageDigest string,
	in CreateDeploymentInput,
	user middleware.CurrentUser,
) (*model.DeploymentRecord, error) {
	workloadKind := model.WorkloadKindDeployment
	if binding != nil && strings.TrimSpace(binding.WorkloadKind) != "" {
		workloadKind = binding.WorkloadKind
	} else if strings.TrimSpace(target.WorkloadKind) != "" {
		workloadKind = target.WorkloadKind
	}
	if workloadKind != model.WorkloadKindDeployment {
		return nil, errx.Validation("轻量 1-Pod 金丝雀仅支持 Deployment 类型的工作负载（当前为 " + workloadKind + "）")
	}
	if s.applicationSvc == nil {
		return nil, errx.ServiceUnavailable("应用服务未装配，无法渲染金丝雀基线清单")
	}

	t, err := s.applicationSvc.resolveEnvAppTarget(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	rendered, err := kustomize.RenderInMemory(snap.files, false)
	if err != nil {
		return nil, errx.Validation("Kustomize 基线清单渲染失败: " + err.Error())
	}
	workloadName := effectiveWorkloadName(binding, app.Name)
	baseDep := rendered.PrimaryDeployment(workloadName)
	if baseDep == nil {
		return nil, errx.Validation("渲染清单中未找到目标 Deployment: " + workloadName)
	}

	targetContainer := strings.TrimSpace(target.TargetContainer)
	if targetContainer == "" && len(baseDep.Spec.Template.Spec.Containers) > 0 {
		targetContainer = baseDep.Spec.Template.Spec.Containers[0].Name
	}
	baseImage := ""
	for _, c := range baseDep.Spec.Template.Spec.Containers {
		if c.Name == targetContainer {
			baseImage = c.Image
			break
		}
	}
	targetImage := replaceImageTag(baseImage, imageTag)
	if targetImage == "" {
		return nil, errx.Validation("无法解析金丝雀目标容器镜像地址")
	}

	canaryName := kustomize.CanaryWorkloadName(baseDep.Name)
	canaryDep, err := kustomize.BuildCanaryDeployment(baseDep, targetContainer, targetImage, canaryName)
	if err != nil {
		return nil, errx.Validation("构造金丝雀 Deployment 失败: " + err.Error())
	}
	if strings.TrimSpace(canaryDep.Namespace) == "" {
		canaryDep.Namespace = target.Namespace
	}

	applyFn := s.ApplyCanaryFn
	if applyFn == nil {
		applyFn = defaultApplyCanary
	}
	if s.ApplyCanaryFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		return nil, errx.Validation("目标环境未配置 kubeconfig，无法下发金丝雀工作负载")
	}
	applyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = applyFn(applyCtx, []byte(env.K8sKubeconfig), canaryDep)
	cancel()
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("下发金丝雀 Deployment 失败: ", err)
	}

	now := time.Now()
	zero := 0
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = "轻量 1-Pod 金丝雀验证: " + imageTag
	}
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		GitOpsImage:           targetImage,
		ImageTag:              imageTag,
		ImageDigest:           imageDigest,
		ChangeType:            model.DeploymentChangeTypeCanary,
		TriggerSource:         model.DeploymentTriggerManual,
		Status:                model.DeploymentStatusSuccess,
		Description:           desc,
		CanaryEnabled:         true,
		CanaryStatus:          model.CanaryStatusVerifying,
		CanaryWorkloadName:    canaryDep.Name,
		Operator:              user.Username,
		StartedAt:             &now,
		FinishedAt:            &now,
		AppliedAt:             &now,
		DurationSeconds:       &zero,
		ArgoCDApplicationName: target.Name,
		Namespace:             canaryDep.Namespace,
		TargetRevision:        &target.Revision,
		Path:                  &target.Path,
		Target:                &target,
		Force:                 in.Force,
	}
	if err := s.deploys.Create(ctx, record); err != nil {
		return nil, err
	}
	snapRec := *record
	snapRec.Application = app
	snapRec.Environment = env
	safego.Go("deployment.canary.snapshot", func() {
		capCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		s.captureTerminalSnapshot(capCtx, &snapRec, now, nil)
	})
	return record, nil
}

// PromoteCanary 将验证中的 1-Pod 金丝雀转为全量发布：
// 1. 先以相同 ImageTag/ImageRepository 发起正常全量发布（Canary=false）；
// 2. 全量发布受理成功后再删除临时金丝雀 Deployment；3. 标记原记录 canary_status="promoted"。
func (s *DeploymentService) PromoteCanary(ctx context.Context, deploymentID string, user middleware.CurrentUser) (*CanaryPromoteResult, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if !record.CanaryEnabled || record.CanaryStatus != model.CanaryStatusVerifying {
		return nil, errx.Conflict("仅处于验证中（verifying）的金丝雀部署可执行转全量操作")
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	if err := EnforceAppEnvPermission(ctx, s.members, s.perms, user, app, env, EnvActionDeploy); err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}
	if strings.TrimSpace(record.CanaryWorkloadName) != "" && s.DeleteCanaryFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		return nil, errx.Validation("目标环境未配置 kubeconfig，无法清理金丝雀工作负载")
	}

	imageRepo := ""
	if record.Target != nil {
		imageRepo = record.Target.ImageRepository
	}
	rollout, err := s.CreateDeployment(ctx, CreateDeploymentInput{
		ApplicationID:   record.ApplicationID,
		EnvironmentID:   record.EnvironmentID,
		ImageTag:        record.ImageTag,
		ImageDigest:     record.ImageDigest,
		ImageRepository: imageRepo,
		Description:     "金丝雀验证通过转全量发布: " + record.ImageTag,
		Canary:          false,
	}, user)
	if err != nil {
		return nil, err
	}

	ns := deploymentNamespace(record, app)
	if err := s.deleteCanaryWorkload(ctx, env, ns, record.CanaryWorkloadName); err != nil {
		return nil, errx.ServiceUnavailableDetail("全量发布已受理，但清理金丝雀工作负载失败: ", err)
	}
	if err := s.deploys.UpdateCanaryStatus(ctx, record.ID, model.CanaryStatusPromoted); err != nil {
		return nil, err
	}
	record.CanaryStatus = model.CanaryStatusPromoted
	return &CanaryPromoteResult{
		CanaryRecord:      record,
		RolloutDeployment: rollout,
	}, nil
}

// AbortCanary 中止并清理验证中的 1-Pod 金丝雀工作负载，标记 canary_status="aborted"。
func (s *DeploymentService) AbortCanary(ctx context.Context, deploymentID string, user middleware.CurrentUser) (*CanaryAbortResult, error) {
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if !record.CanaryEnabled || record.CanaryStatus != model.CanaryStatusVerifying {
		return nil, errx.Conflict("仅处于验证中（verifying）的金丝雀部署可执行中止清理操作")
	}
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	env, err := s.envs.FindByID(ctx, record.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("环境不存在")
		}
		return nil, err
	}
	if err := EnforceAppEnvPermission(ctx, s.members, s.perms, user, app, env, EnvActionDeploy); err != nil {
		return nil, err
	}
	if err := s.authorize(ctx, env, user); err != nil {
		return nil, err
	}

	ns := deploymentNamespace(record, app)
	if err := s.deleteCanaryWorkload(ctx, env, ns, record.CanaryWorkloadName); err != nil {
		return nil, errx.ServiceUnavailableDetail("清理金丝雀工作负载失败: ", err)
	}
	if err := s.deploys.UpdateCanaryStatus(ctx, record.ID, model.CanaryStatusAborted); err != nil {
		return nil, err
	}
	record.CanaryStatus = model.CanaryStatusAborted
	return &CanaryAbortResult{CanaryRecord: record}, nil
}

func (s *DeploymentService) deleteCanaryWorkload(ctx context.Context, env *model.Environment, namespace, canaryName string) error {
	if strings.TrimSpace(canaryName) == "" {
		return nil
	}
	deleteFn := s.DeleteCanaryFn
	if deleteFn == nil {
		deleteFn = defaultDeleteCanary
	}
	if s.DeleteCanaryFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		return errors.New("目标环境未配置 kubeconfig")
	}
	delCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return deleteFn(delCtx, []byte(env.K8sKubeconfig), namespace, canaryName)
}

func replaceImageTag(baseImage, imageTag string) string {
	imageTag = strings.TrimSpace(imageTag)
	if imageTag == "" {
		return ""
	}
	if strings.Contains(imageTag, "/") {
		return imageTag
	}
	repo := strings.TrimSpace(baseImage)
	if repo == "" {
		return imageTag
	}
	if at := strings.Index(repo, "@"); at > 0 {
		repo = repo[:at]
	}
	if colon := strings.LastIndex(repo, ":"); colon > strings.LastIndex(repo, "/") {
		repo = repo[:colon]
	}
	if strings.HasPrefix(imageTag, "@") {
		return repo + imageTag
	}
	return repo + ":" + imageTag
}

func defaultApplyCanary(ctx context.Context, kubeconfig []byte, canary *appsv1.Deployment) error {
	restCfg, err := k8s.RESTConfigFromCleanKubeconfig(kubeconfig)
	if err != nil {
		return err
	}
	restCfg.Timeout = 15 * time.Second
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	deps := client.AppsV1().Deployments(canary.Namespace)
	existing, err := deps.Get(ctx, canary.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			_, cerr := deps.Create(ctx, canary, metav1.CreateOptions{})
			return cerr
		}
		return err
	}
	updated := canary.DeepCopy()
	updated.ResourceVersion = existing.ResourceVersion
	_, uerr := deps.Update(ctx, updated, metav1.UpdateOptions{})
	return uerr
}

func defaultDeleteCanary(ctx context.Context, kubeconfig []byte, namespace, canaryName string) error {
	restCfg, err := k8s.RESTConfigFromCleanKubeconfig(kubeconfig)
	if err != nil {
		return err
	}
	restCfg.Timeout = 15 * time.Second
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	err = client.AppsV1().Deployments(namespace).Delete(ctx, canaryName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
