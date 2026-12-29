package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

var dns1123LabelRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// ApplicationConfigSecretService 管理应用级 configMapGenerator 配置文件、加密业务 Secret（零入仓）以及 CronJob 手动触发。
type ApplicationConfigSecretService struct {
	appSvc          *ApplicationService
	secrets         *repository.ApplicationSecretRepository
	apps            *repository.ApplicationRepository
	envs            *repository.EnvironmentRepository
	gitopsBindings  *repository.ApplicationGitOpsBindingRepository
	deploySubmitter ConfigChangeSubmitter

	// ApplySecretFn 可注入的 Secret SSA 同步钩子（默认回退 k8s.ApplySecretWithOptions，供单测注入）。
	ApplySecretFn func(ctx context.Context, kubeconfig []byte, namespace, name string, secretType corev1.SecretType, data map[string][]byte, ownerID string, opts k8s.SecretApplyOptions) error
	// TriggerCronJobFn 可注入的 CronJob 手动触发钩子（默认回退 k8s.TriggerCronJobOnce，供单测注入）。
	TriggerCronJobFn func(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (jobName string, err error)
}

func NewApplicationConfigSecretService(
	appSvc *ApplicationService,
	secrets *repository.ApplicationSecretRepository,
	apps *repository.ApplicationRepository,
	envs *repository.EnvironmentRepository,
	gitopsBindings *repository.ApplicationGitOpsBindingRepository,
) *ApplicationConfigSecretService {
	if appSvc != nil && secrets != nil {
		appSvc.SetSecretRepository(secrets)
	}
	return &ApplicationConfigSecretService{
		appSvc:         appSvc,
		secrets:        secrets,
		apps:           apps,
		envs:           envs,
		gitopsBindings: gitopsBindings,
	}
}

// SetConfigChangeSubmitter 装配审批环境的配置变更单受理器（未显式装配时自动回退 appSvc.configChanges）。
func (s *ApplicationConfigSecretService) SetConfigChangeSubmitter(c ConfigChangeSubmitter) {
	s.deploySubmitter = c
}

func (s *ApplicationConfigSecretService) SetTriggerCronJobFn(fn func(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (string, error)) {
	s.TriggerCronJobFn = fn
}

// ---- 1. Config Files (configMapGenerator) ----

type ConfigFilesListResult struct {
	Items     []kustomize.ConfigFileItem `json:"items"`
	CommitSHA string                     `json:"commit_sha"`
}

type UpsertConfigFileInput struct {
	EnvironmentID string `json:"environment_id" binding:"required"`
	Name          string `json:"name" binding:"required"`
	Content       string `json:"content"`
	MountPath     string `json:"mount_path"`
	AsEnvFrom     bool   `json:"as_env_from"`
	BaseCommitSHA string `json:"base_commit_sha"`
	Description   string `json:"description"`
}

type DeleteConfigFileInput struct {
	EnvironmentID string `json:"environment_id"`
	Name          string `json:"name"`
	BaseCommitSHA string `json:"base_commit_sha"`
	Description   string `json:"description"`
}

type ConfigFileMutationResult struct {
	Committed        bool                    `json:"committed,omitempty"`
	CommitSHA        string                  `json:"commit_sha,omitempty"`
	ApprovalRequired bool                    `json:"approval_required,omitempty"`
	Deployment       *model.DeploymentRecord `json:"deployment,omitempty"`
	RenderedDiff     string                  `json:"rendered_diff,omitempty"`
}

func (s *ApplicationConfigSecretService) ListConfigFiles(ctx context.Context, appID, envID string) (*ConfigFilesListResult, error) {
	if s.appSvc == nil {
		return nil, errx.ServiceUnavailable("应用服务未装配")
	}
	t, err := s.appSvc.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	items, err := kustomize.ListConfigFiles(snap.files)
	if err != nil {
		return nil, errx.Validation("解析配置文件失败: " + err.Error())
	}
	if items == nil {
		items = []kustomize.ConfigFileItem{}
	}
	return &ConfigFilesListResult{
		Items:     items,
		CommitSHA: snap.token,
	}, nil
}

func (s *ApplicationConfigSecretService) UpsertConfigFile(ctx context.Context, appID string, in UpsertConfigFileInput, operator string) (*ConfigFileMutationResult, error) {
	if s.appSvc == nil {
		return nil, errx.ServiceUnavailable("应用服务未装配")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	t, err := s.appSvc.resolveEnvAppTarget(ctx, appID, in.EnvironmentID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	baseToken := strings.TrimSpace(in.BaseCommitSHA)
	if baseToken != "" && snap.token != baseToken {
		return nil, errx.Conflict("GitOps 配置已被他人更新，请重新加载后再提交")
	}
	updatedFiles, _, diff, err := kustomize.UpsertConfigFile(snap.files, kustomize.ConfigFileUpsertRequest{
		Header:          t.header(),
		WorkloadKind:    t.binding.EffectiveWorkloadKind(),
		WorkloadName:    t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: t.binding.TargetContainer,
		Name:            in.Name,
		Content:         in.Content,
		MountPath:       in.MountPath,
		AsEnvFrom:       in.AsEnvFrom,
	})
	if err != nil {
		return nil, errx.Validation("生成配置文件补丁失败: " + err.Error())
	}
	next := make(map[string]string, len(snap.files)+len(updatedFiles))
	for k, v := range snap.files {
		next[k] = v
	}
	for k, v := range updatedFiles {
		next[k] = v
	}
	summary := strings.TrimSpace(in.Description)
	if summary == "" {
		summary = "upsert config file " + strings.TrimSpace(in.Name)
	}
	res, err := s.appSvc.submitConfigChange(ctx, t, snap, next, baseToken, model.DeploymentChangeTypeConfig, summary, operator)
	if err != nil {
		return nil, err
	}
	if res.PendingApproval {
		return &ConfigFileMutationResult{
			ApprovalRequired: true,
			Deployment:       res.Record,
			RenderedDiff:     diff,
		}, nil
	}
	sha := res.CommitSHA
	if sha == "" {
		sha = res.CommitID
	}
	return &ConfigFileMutationResult{
		Committed:    true,
		CommitSHA:    sha,
		RenderedDiff: diff,
	}, nil
}

func (s *ApplicationConfigSecretService) DeleteConfigFile(ctx context.Context, appID string, in DeleteConfigFileInput, operator string) (*ConfigFileMutationResult, error) {
	if s.appSvc == nil {
		return nil, errx.ServiceUnavailable("应用服务未装配")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	t, err := s.appSvc.resolveEnvAppTarget(ctx, appID, in.EnvironmentID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	baseToken := strings.TrimSpace(in.BaseCommitSHA)
	if baseToken != "" && snap.token != baseToken {
		return nil, errx.Conflict("GitOps 配置已被他人更新，请重新加载后再提交")
	}
	updatedFiles, deletedPaths, _, diff, err := kustomize.DeleteConfigFile(snap.files, kustomize.ConfigFileDeleteRequest{
		Header:          t.header(),
		WorkloadKind:    t.binding.EffectiveWorkloadKind(),
		WorkloadName:    t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: t.binding.TargetContainer,
		Name:            in.Name,
	})
	if err != nil {
		return nil, errx.Validation("删除配置文件失败: " + err.Error())
	}
	next := make(map[string]string, len(snap.files))
	for k, v := range snap.files {
		next[k] = v
	}
	for _, del := range deletedPaths {
		delete(next, del)
	}
	for k, v := range updatedFiles {
		next[k] = v
	}
	summary := strings.TrimSpace(in.Description)
	if summary == "" {
		summary = "delete config file " + strings.TrimSpace(in.Name)
	}
	res, err := s.appSvc.submitConfigChange(ctx, t, snap, next, baseToken, model.DeploymentChangeTypeConfig, summary, operator)
	if err != nil {
		return nil, err
	}
	if res.PendingApproval {
		return &ConfigFileMutationResult{
			ApprovalRequired: true,
			Deployment:       res.Record,
			RenderedDiff:     diff,
		}, nil
	}
	sha := res.CommitSHA
	if sha == "" {
		sha = res.CommitID
	}
	return &ConfigFileMutationResult{
		Committed:    true,
		CommitSHA:    sha,
		RenderedDiff: diff,
	}, nil
}

// ---- 2. Encrypted Business Secrets (Zero-Git, Write-Only) ----

type CreateApplicationSecretInput struct {
	EnvironmentID string            `json:"environment_id" binding:"required"`
	SecretName    string            `json:"secret_name" binding:"required"`
	Description   string            `json:"description"`
	Data          map[string]string `json:"data" binding:"required"`
	AttachEnvFrom *bool             `json:"attach_env_from"`
	SyncNow       *bool             `json:"sync_now"`
}

type UpdateApplicationSecretInput struct {
	Description   *string           `json:"description"`
	Data          map[string]string `json:"data"`
	AttachEnvFrom *bool             `json:"attach_env_from"`
	SyncNow       *bool             `json:"sync_now"`
}

func validateBusinessSecretName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", errx.Validation("secret_name 不能为空")
	}
	if strings.HasPrefix(trimmed, k8s.PullSecretManagedPrefix) {
		return "", errx.Validation("secret_name 禁止以系统保留前缀 " + k8s.PullSecretManagedPrefix + " 开头")
	}
	if !dns1123LabelRe.MatchString(trimmed) {
		return "", errx.Validation("secret_name 必须符合 DNS-1123 标签规范（小写字母、数字和中划线，长度 1-63）")
	}
	return trimmed, nil
}

func (s *ApplicationConfigSecretService) ListSecrets(ctx context.Context, appID, envID string) ([]model.ApplicationSecret, error) {
	if s.secrets == nil {
		return nil, errx.ServiceUnavailable("密钥仓储未装配")
	}
	return s.secrets.ListByAppAndEnv(ctx, appID, strings.TrimSpace(envID))
}

// GetSecret 查询属于指定应用的业务 Secret 元数据（供写路径前置解析 EnvironmentID 校验环境权限）。
func (s *ApplicationConfigSecretService) GetSecret(ctx context.Context, appID, secretID string) (*model.ApplicationSecret, error) {
	if s.secrets == nil {
		return nil, errx.ServiceUnavailable("密钥仓储未装配")
	}
	secret, err := s.secrets.FindByID(ctx, secretID)
	if err != nil {
		return nil, err
	}
	if secret == nil || secret.ApplicationID != appID {
		return nil, errx.NotFound("业务 Secret 不存在")
	}
	return secret, nil
}

// ApplicationSecretResult 加密业务 Secret 写响应：保留 ApplicationSecret 原有顶层 JSON 字段，
// 当生产/审批环境开启 attach_env_from 且需补充 envFrom 清单变更时附带 pending_approval 与审批单信息。
type ApplicationSecretResult struct {
	*model.ApplicationSecret
	PendingApproval    bool                    `json:"pending_approval,omitempty"`
	ConfigDeploymentID string                  `json:"config_deployment_id,omitempty"`
	Deployment         *model.DeploymentRecord `json:"deployment,omitempty"`
	RenderedDiff       string                  `json:"rendered_diff,omitempty"`
}

func mapSecretClusterSyncError(syncErr error) error {
	if errors.Is(syncErr, k8s.ErrPullSecretOwnedByOther) {
		return errx.Conflict("集群内已存在归属其他应用的同名 Secret，已拒绝覆盖（Force: false）")
	}
	if apierrors.IsForbidden(syncErr) {
		return errx.Forbidden("目标集群拒绝写入业务 Secret（RBAC 权限不足）: " + syncErr.Error())
	}
	return errx.ServiceUnavailableDetail("同步业务 Secret 到目标集群失败: ", syncErr)
}

func (s *ApplicationConfigSecretService) CreateSecret(ctx context.Context, appID string, in CreateApplicationSecretInput, operator string) (*model.ApplicationSecret, error) {
	res, err := s.CreateSecretWithResult(ctx, appID, in, operator)
	if err != nil {
		return nil, err
	}
	return res.ApplicationSecret, nil
}

func (s *ApplicationConfigSecretService) CreateSecretWithResult(ctx context.Context, appID string, in CreateApplicationSecretInput, operator string) (*ApplicationSecretResult, error) {
	if s.secrets == nil {
		return nil, errx.ServiceUnavailable("密钥仓储未装配")
	}
	if !crypto.Enabled() {
		return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法加密存储业务 Secret")
	}
	secretName, err := validateBusinessSecretName(in.SecretName)
	if err != nil {
		return nil, err
	}
	envID := strings.TrimSpace(in.EnvironmentID)
	if envID == "" {
		return nil, errx.Validation("environment_id 不能为空")
	}
	if len(in.Data) == 0 {
		return nil, errx.Validation("Secret 键值 data 不能为空")
	}
	app, env, err := s.loadAppAndEnv(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	if existing, err := s.secrets.FindByAppEnvAndName(ctx, app.ID, env.ID, secretName); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, errx.Conflict("该环境已存在同名业务 Secret: " + secretName)
	}

	attachEnvFrom := true
	if in.AttachEnvFrom != nil {
		attachEnvFrom = *in.AttachEnvFrom
	}
	syncNow := true
	if in.SyncNow != nil {
		syncNow = *in.SyncNow
	}

	secret := &model.ApplicationSecret{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		SecretName:    secretName,
		Description:   strings.TrimSpace(in.Description),
		AttachEnvFrom: attachEnvFrom,
		CreatedBy:     operator,
		UpdatedBy:     operator,
	}
	if err := secret.SetPlainData(in.Data); err != nil {
		return nil, errx.Validation("Secret 键值序列化失败: " + err.Error())
	}
	if len(secret.Keys) == 0 {
		return nil, errx.Validation("Secret 至少包含一个非空键名")
	}
	if err := s.secrets.Create(ctx, secret); err != nil {
		return nil, err
	}

	if syncNow {
		if syncErr := s.syncSecretToCluster(ctx, secret, app, env); syncErr != nil {
			return nil, mapSecretClusterSyncError(syncErr)
		}
	}
	var cfgRes *ConfigChangeResult
	if attachEnvFrom {
		cfgRes = s.syncSecretEnvFrom(ctx, app.ID, env, secret.SecretName, true, operator)
	}
	if refreshed, err := s.secrets.FindByID(ctx, secret.ID); err == nil && refreshed != nil {
		secret = refreshed
	}
	return buildApplicationSecretResult(secret, cfgRes), nil
}

func (s *ApplicationConfigSecretService) UpdateSecret(ctx context.Context, appID, secretID string, in UpdateApplicationSecretInput, operator string) (*model.ApplicationSecret, error) {
	res, err := s.UpdateSecretWithResult(ctx, appID, secretID, in, operator)
	if err != nil {
		return nil, err
	}
	return res.ApplicationSecret, nil
}

func (s *ApplicationConfigSecretService) UpdateSecretWithResult(ctx context.Context, appID, secretID string, in UpdateApplicationSecretInput, operator string) (*ApplicationSecretResult, error) {
	if s.secrets == nil {
		return nil, errx.ServiceUnavailable("密钥仓储未装配")
	}
	secret, err := s.secrets.FindByID(ctx, secretID)
	if err != nil {
		return nil, err
	}
	if secret == nil || secret.ApplicationID != appID {
		return nil, errx.NotFound("业务 Secret 不存在")
	}
	app, env, err := s.loadAppAndEnv(ctx, appID, secret.EnvironmentID)
	if err != nil {
		return nil, err
	}

	if in.Description != nil {
		secret.Description = strings.TrimSpace(*in.Description)
	}
	attachChanged := false
	if in.AttachEnvFrom != nil && *in.AttachEnvFrom != secret.AttachEnvFrom {
		secret.AttachEnvFrom = *in.AttachEnvFrom
		attachChanged = true
	}
	if len(in.Data) > 0 {
		if !crypto.Enabled() {
			return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法加密存储业务 Secret")
		}
		if err := secret.SetPlainData(in.Data); err != nil {
			return nil, errx.Validation("Secret 键值序列化失败: " + err.Error())
		}
		if len(secret.Keys) == 0 {
			return nil, errx.Validation("Secret 至少包含一个非空键名")
		}
	}
	secret.UpdatedBy = operator
	if err := s.secrets.Update(ctx, secret); err != nil {
		return nil, err
	}

	syncNow := true
	if in.SyncNow != nil {
		syncNow = *in.SyncNow
	}
	if syncNow {
		if syncErr := s.syncSecretToCluster(ctx, secret, app, env); syncErr != nil {
			return nil, mapSecretClusterSyncError(syncErr)
		}
	}
	var cfgRes *ConfigChangeResult
	if attachChanged || secret.AttachEnvFrom {
		cfgRes = s.syncSecretEnvFrom(ctx, app.ID, env, secret.SecretName, secret.AttachEnvFrom, operator)
	}
	if refreshed, err := s.secrets.FindByID(ctx, secret.ID); err == nil && refreshed != nil {
		secret = refreshed
	}
	return buildApplicationSecretResult(secret, cfgRes), nil
}

func buildApplicationSecretResult(secret *model.ApplicationSecret, cfgRes *ConfigChangeResult) *ApplicationSecretResult {
	out := &ApplicationSecretResult{ApplicationSecret: secret}
	if cfgRes != nil {
		out.PendingApproval = cfgRes.PendingApproval
		out.ConfigDeploymentID = cfgRes.DeploymentID
		out.Deployment = cfgRes.Record
		out.RenderedDiff = cfgRes.RenderedDiff
	}
	return out
}

func (s *ApplicationConfigSecretService) DeleteSecret(ctx context.Context, appID, secretID, operator string) error {
	if s.secrets == nil {
		return errx.ServiceUnavailable("密钥仓储未装配")
	}
	secret, err := s.secrets.FindByID(ctx, secretID)
	if err != nil {
		return err
	}
	if secret == nil || secret.ApplicationID != appID {
		return errx.NotFound("业务 Secret 不存在")
	}
	if err := s.secrets.Delete(ctx, secret.ID); err != nil {
		return err
	}
	if secret.AttachEnvFrom && s.envs != nil {
		if env, eerr := s.envs.FindByID(ctx, secret.EnvironmentID); eerr == nil && env != nil {
			_ = s.syncSecretEnvFrom(ctx, appID, env, secret.SecretName, false, operator)
		}
	}
	return nil
}

func (s *ApplicationConfigSecretService) SyncSecret(ctx context.Context, appID, secretID string) (*model.ApplicationSecret, error) {
	if s.secrets == nil {
		return nil, errx.ServiceUnavailable("密钥仓储未装配")
	}
	secret, err := s.secrets.FindByID(ctx, secretID)
	if err != nil {
		return nil, err
	}
	if secret == nil || secret.ApplicationID != appID {
		return nil, errx.NotFound("业务 Secret 不存在")
	}
	app, env, err := s.loadAppAndEnv(ctx, appID, secret.EnvironmentID)
	if err != nil {
		return nil, err
	}
	syncErr := s.syncSecretToCluster(ctx, secret, app, env)
	refreshed, _ := s.secrets.FindByID(ctx, secret.ID)
	if syncErr != nil {
		return refreshed, mapSecretClusterSyncError(syncErr)
	}
	if refreshed != nil {
		return refreshed, nil
	}
	return secret, nil
}

func (s *ApplicationConfigSecretService) syncSecretToCluster(ctx context.Context, secret *model.ApplicationSecret, app *model.Application, env *model.Environment) error {
	plain, err := secret.GetPlainData()
	if err != nil {
		_ = s.secrets.UpdateSyncStatus(ctx, secret.ID, nil, "解密业务 Secret 失败: "+err.Error())
		return err
	}
	byteMap := make(map[string][]byte, len(plain))
	for k, v := range plain {
		byteMap[k] = []byte(v)
	}
	ns := s.resolveSecretNamespace(ctx, app, env)
	applyFn := s.ApplySecretFn
	if applyFn == nil {
		applyFn = k8s.ApplySecretWithOptions
	}
	if s.ApplySecretFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		err := errors.New("目标环境未配置 kubeconfig")
		_ = s.secrets.UpdateSyncStatus(ctx, secret.ID, nil, err.Error())
		return err
	}
	applyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = applyFn(
		applyCtx,
		[]byte(env.K8sKubeconfig),
		ns,
		secret.SecretName,
		corev1.SecretTypeOpaque,
		byteMap,
		app.ID,
		k8s.SecretApplyOptions{AllowCreateNamespace: env.AllowCreateNamespace},
	)
	if err != nil {
		_ = s.secrets.UpdateSyncStatus(ctx, secret.ID, nil, err.Error())
		secret.LastSyncError = err.Error()
		return err
	}
	now := time.Now().UTC()
	_ = s.secrets.UpdateSyncStatus(ctx, secret.ID, &now, "")
	secret.LastSyncedAt = &now
	secret.LastSyncError = ""
	return nil
}

func (s *ApplicationConfigSecretService) resolveSecretNamespace(ctx context.Context, app *model.Application, env *model.Environment) string {
	if s.gitopsBindings != nil {
		if row, err := s.gitopsBindings.Find(ctx, app.ID, env.ID); err == nil && row != nil && strings.TrimSpace(row.Namespace) != "" {
			return strings.TrimSpace(row.Namespace)
		}
	}
	if app.GitOps != nil && app.GitOps.EnvironmentID == env.ID && strings.TrimSpace(app.GitOps.Namespace) != "" {
		return strings.TrimSpace(app.GitOps.Namespace)
	}
	if strings.TrimSpace(env.DefaultNamespace) != "" {
		return strings.TrimSpace(env.DefaultNamespace)
	}
	return app.DeploymentNamespace()
}

// syncSecretEnvFrom 同步 kustomization.yaml 的 SecretRefs（envFrom）：
//   - 免审批环境：若当前缺少（或需解绑）secretRef，直接提交 GitOps 补丁并触发 ArgoCD 硬刷新；
//   - 生产/需审批环境（env.IsProduction || env.RequireApproval）：不再静默跳过，
//     若当前 kustomization.yaml 尚未挂载该 secretRef，自动提交 pending_approval 配置变更单（或返回明确待审批状态），确保审批通过后 Pod 挂载生效。
func (s *ApplicationConfigSecretService) syncSecretEnvFrom(ctx context.Context, appID string, env *model.Environment, secretName string, attach bool, operator string) *ConfigChangeResult {
	if s.appSvc == nil || env == nil || env.IsHost() {
		return nil
	}
	t, err := s.appSvc.resolveEnvAppTarget(ctx, appID, env.ID)
	if err != nil {
		return nil
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil
	}
	var currentRefs []string
	if tc := targetContainerSummary(sum); tc != nil {
		currentRefs = append(currentRefs, tc.SecretRefs...)
	}
	refSet := make(map[string]struct{}, len(currentRefs)+1)
	for _, r := range currentRefs {
		if strings.TrimSpace(r) != "" {
			refSet[strings.TrimSpace(r)] = struct{}{}
		}
	}
	if attach {
		refSet[secretName] = struct{}{}
	} else {
		delete(refSet, secretName)
	}
	nextRefs := make([]string, 0, len(refSet))
	for r := range refSet {
		nextRefs = append(nextRefs, r)
	}
	sort.Strings(nextRefs)
	sort.Strings(currentRefs)
	if strings.Join(nextRefs, ",") == strings.Join(currentRefs, ",") {
		return nil
	}
	kust, _, _, err := kustomize.ApplyPatchUpdate(snap.files, kustomize.PatchUpdateRequest{
		Header:          t.header(),
		WorkloadKind:    t.binding.EffectiveWorkloadKind(),
		WorkloadName:    t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: sum.TargetContainer,
		HPAManaged:      t.binding.HPAManaged,
		SecretRefs:      &nextRefs,
	})
	if err != nil {
		logger.L.Warn("同步 Secret envFrom 补丁失败（已忽略，不影响业务 Secret 下发）",
			zap.String("app_id", appID), zap.String("env_id", env.ID), zap.String("secret", secretName), zap.Error(err))
		return nil
	}
	next := make(map[string]string, len(snap.files))
	for k, v := range snap.files {
		next[k] = v
	}
	next["kustomization.yaml"] = kust

	actionVerb := "attach"
	if !attach {
		actionVerb = "detach"
	}
	summary := fmt.Sprintf("%s secretRef %s", actionVerb, secretName)

	if env.IsProduction || env.RequireApproval {
		diff := renderedDiff(t.dir+"/rendered.yaml", snap.files, next)
		submitter := s.deploySubmitter
		if submitter == nil && s.appSvc != nil {
			submitter = s.appSvc.configChanges
		}
		if submitter == nil {
			return &ConfigChangeResult{
				PendingApproval: true,
				RenderedDiff:    diff,
			}
		}
		if s.deploySubmitter != nil && s.appSvc.configChanges == nil {
			rec, serr := submitter.SubmitConfigChange(ctx, ConfigChangeRequest{
				ApplicationID: t.app.ID,
				EnvironmentID: t.env.ID,
				ChangeType:    model.DeploymentChangeTypeConfig,
				PendingFiles:  pendingFilesFor(t.dir, snap.files, next),
				BaseCommitSHA: snap.token,
				RenderedDiff:  diff,
				Description:   summary,
				Operator:      operator,
			})
			if serr != nil {
				logger.L.Warn("提交审批环境 Secret envFrom 配置变更单失败",
					zap.String("app_id", appID), zap.String("env_id", env.ID), zap.String("secret", secretName), zap.Error(serr))
				return &ConfigChangeResult{PendingApproval: true, RenderedDiff: diff}
			}
			return &ConfigChangeResult{
				PendingApproval: rec.Status == model.DeploymentStatusPendingApproval,
				DeploymentID:    rec.ID,
				Record:          rec,
				RenderedDiff:    diff,
			}
		}
		res, serr := s.appSvc.submitConfigChange(ctx, t, snap, next, snap.token, model.DeploymentChangeTypeConfig, summary, operator)
		if serr != nil {
			logger.L.Warn("提交审批环境 Secret envFrom 配置变更单失败",
				zap.String("app_id", appID), zap.String("env_id", env.ID), zap.String("secret", secretName), zap.Error(serr))
			return &ConfigChangeResult{PendingApproval: true, RenderedDiff: diff}
		}
		return res
	}

	msg := kustomize.FormatCommitMessage(model.DeploymentChangeTypeConfig, t.env.Name, t.app.Name, "sync secretRef "+secretName, operator)
	sha, _, err := s.appSvc.commitEnvAppFiles(ctx, t, next, snap.token, msg)
	if err != nil {
		logger.L.Warn("提交 Secret envFrom 补丁失败（已忽略）",
			zap.String("app_id", appID), zap.String("env_id", env.ID), zap.String("secret", secretName), zap.Error(err))
		return nil
	}
	s.appSvc.afterEnvAppCommit(ctx, t, next)
	return &ConfigChangeResult{CommitID: sha, CommitSHA: sha}
}

func (s *ApplicationConfigSecretService) loadAppAndEnv(ctx context.Context, appID, envID string) (*model.Application, *model.Environment, error) {
	if s.apps == nil || s.envs == nil {
		return nil, nil, errx.ServiceUnavailable("应用或环境仓储未装配")
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, nil, errx.NotFound("应用不存在")
		}
		return nil, nil, err
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, nil, errx.NotFound("环境不存在")
		}
		return nil, nil, err
	}
	if !env.IsActive {
		return nil, nil, errx.Validation("环境已停用: " + env.Name)
	}
	if env.IsHost() {
		return nil, nil, errx.Validation("Docker 主机环境不支持 K8s 业务 Secret 托管")
	}
	return app, env, nil
}

// ---- 3. Manual CronJob Trigger ----

type CronJobTriggerResult struct {
	JobName     string    `json:"job_name"`
	Namespace   string    `json:"namespace"`
	CronJobName string    `json:"cronjob_name"`
	CreatedAt   time.Time `json:"created_at"`
}

func (s *ApplicationConfigSecretService) TriggerCronJob(ctx context.Context, appID, envID string, user middleware.CurrentUser) (*CronJobTriggerResult, error) {
	envID = strings.TrimSpace(envID)
	if envID == "" {
		return nil, errx.Validation("environment_id 不能为空")
	}
	app, env, err := s.loadAppAndEnv(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	if s.appSvc != nil {
		if err := s.appSvc.CheckEnvPermission(ctx, app.ID, env.ID, user, EnvActionDeploy); err != nil {
			return nil, err
		}
	}
	var binding *model.GitOpsBinding
	if s.appSvc != nil {
		binding, err = s.appSvc.GitOpsBindingForEnv(ctx, app, env.ID)
		if err != nil {
			return nil, err
		}
	} else if s.gitopsBindings != nil {
		row, err := s.gitopsBindings.Find(ctx, app.ID, env.ID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			binding = row.ToBinding()
		}
	}
	if binding == nil {
		return nil, errx.Conflict("该应用尚未接入目标环境 " + env.Name)
	}
	kind := strings.TrimSpace(binding.WorkloadKind)
	if kind == "" {
		kind = model.WorkloadKindDeployment
	}
	if kind != model.WorkloadKindCronJob {
		return nil, errx.Validation("仅 CronJob 类型的工作负载支持手动立即执行（当前为 " + kind + "）")
	}
	ns := strings.TrimSpace(binding.Namespace)
	if ns == "" {
		ns = app.DeploymentNamespace()
	}
	cronJobName := strings.TrimSpace(binding.WorkloadName)
	if cronJobName == "" {
		cronJobName = app.Name
	}

	triggerFn := s.TriggerCronJobFn
	if triggerFn == nil {
		triggerFn = defaultTriggerCronJob
	}
	if s.TriggerCronJobFn == nil && strings.TrimSpace(env.K8sKubeconfig) == "" {
		return nil, errx.Validation("目标环境未配置 kubeconfig，无法手动触发 CronJob")
	}
	trigCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	jobName, err := triggerFn(trigCtx, []byte(env.K8sKubeconfig), ns, cronJobName, user.Username)
	if err != nil {
		return nil, errx.ServiceUnavailableDetail("手动触发 CronJob 失败: ", err)
	}
	return &CronJobTriggerResult{
		JobName:     jobName,
		Namespace:   ns,
		CronJobName: cronJobName,
		CreatedAt:   time.Now().UTC(),
	}, nil
}

func defaultTriggerCronJob(ctx context.Context, kubeconfig []byte, namespace, cronJobName, triggeredBy string) (string, error) {
	created, err := k8s.TriggerCronJobOnce(ctx, kubeconfig, namespace, cronJobName, triggeredBy)
	if err != nil {
		return "", err
	}
	return created.Name, nil
}
