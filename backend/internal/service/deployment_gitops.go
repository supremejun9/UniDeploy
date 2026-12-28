package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	stdpath "path"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// resolveDeploymentTarget 解析部署目标。binding 是调用方按目标环境显式解析的
// GitOps 绑定（gitopsBindingForEnv / GitOpsBindingForEnv），取代历史上的
// scopeAppToTargetEnv 就地变异 app.GitOps——隐式变异依赖 AST 护栏才能防串环境，
// 现在绑定作为独立参数沿调用链传递，未传即编译期可见。
func resolveDeploymentTarget(app *model.Application, env *model.Environment, path, revision string, binding *model.GitOpsBinding) (model.DeploymentTarget, error) {
	if !env.IsActive {
		return model.DeploymentTarget{}, errx.Validation("环境已停用: " + env.Name)
	}
	path, revision = strings.TrimSpace(path), strings.TrimSpace(revision)
	target := model.DeploymentTarget{
		ArgoURL: takeoverArgoURL(env.ArgoCDURL), Project: env.Name, Name: ArgoCDApplicationName(app.Name, env.Name),
		ClusterURL: env.K8sClusterURL, Server: env.K8sClusterURL, Namespace: app.Name, RepoURL: app.GitRepo,
		Revision: revision, Path: path,
	}
	if target.Revision == "" {
		target.Revision = "main"
	}
	if target.Path == "" {
		target.Path = "k8s/" + env.Name
	}
	bind := func(b *model.GitOpsBinding) error {
		dir, ok := managedEnvAppDirFromBinding(b, env.Name, app.Name)
		if !ok || strings.TrimSpace(b.RepoURL) == "" || strings.TrimSpace(b.Revision) == "" {
			return errx.Conflict("部署 Kustomize 目录绑定不完整（须为标准 envs/" + env.Name + "/" + app.Name + "）")
		}
		if (path != "" && path != dir) || (revision != "" && revision != b.Revision) {
			return errx.Conflict("请求的部署来源与当前 GitOps 绑定不一致")
		}
		target.RepoURL = b.RepoURL
		target.Revision = b.Revision
		target.Path = dir
		target.ValuesPath = stdpath.Join(dir, "kustomization.yaml")
		target.Server = env.EffectiveArgoCDDestinationServer()
		target.Project = env.EffectiveArgoCDProject()
		if strings.TrimSpace(b.Project) != "" {
			target.Project = strings.TrimSpace(b.Project)
		}
		if strings.TrimSpace(b.Namespace) != "" {
			target.Namespace = strings.TrimSpace(b.Namespace)
		}
		if strings.TrimSpace(b.ArgoCDApplication) != "" {
			target.Name = strings.TrimSpace(b.ArgoCDApplication)
		}
		target.WorkloadKind = b.WorkloadKind
		target.WorkloadName = b.WorkloadName
		target.TargetContainer = b.TargetContainer
		target.HPAManaged = b.HPAManaged
		target.AutoSync = b.AutoSync
		target.SelfHeal = b.SelfHeal
		return nil
	}
	b := binding
	if b == nil {
		b = app.GitOps
	}
	if app.Takeover != nil && (b == nil || b.EnvironmentID != env.ID) {
		if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			if err := validateTakeoverEnvironment(app, env); err != nil {
				return model.DeploymentTarget{}, err
			}
			tb := &model.GitOpsBinding{
				EnvironmentID:     app.Takeover.EnvironmentID,
				Namespace:         app.Takeover.Namespace,
				RepoURL:           app.Takeover.RepoURL,
				Revision:          app.Takeover.Revision,
				KustomizePath:     app.Takeover.ChartPath,
				ChartPath:         app.Takeover.ChartPath,
				ValuesPath:        app.Takeover.ValuesPath,
				ArgoCDApplication: app.Takeover.ArgoCDApplication,
				Project:           app.Takeover.Project,
				AutoSync:          true,
				SelfHeal:          true,
			}
			if err := bind(tb); err != nil {
				return model.DeploymentTarget{}, err
			}
			return target, nil
		}
		return model.DeploymentTarget{}, errx.Conflict(fmt.Sprintf("目标环境 %s 尚未接入 GitOps 部署配置，请先在应用详情页「接入环境」", env.Name))
	}
	if b != nil {
		switch {
		case b.EnvironmentID == env.ID && b.EnvironmentID != "":
			if err := bind(b); err != nil {
				return model.DeploymentTarget{}, err
			}
		default:
			if b.EnvironmentID != "" {
				return model.DeploymentTarget{}, errx.Conflict(fmt.Sprintf("目标环境 %s 尚未接入 GitOps 部署配置，请先在应用详情页「接入环境」；若该环境集群已存在存量同名负载，可使用原地收编接入", env.Name))
			}
			if _, ok := managedEnvAppDirFromBinding(b, env.Name, app.Name); ok {
				if err := bind(b); err != nil {
					return model.DeploymentTarget{}, err
				}
				break
			}
			if app.GitRepo == "" {
				return model.DeploymentTarget{}, errx.Conflict("目标环境没有部署配置，且应用未配置源码仓库")
			}
			if path != "" && (path == b.KustomizePath || path == b.ChartPath) {
				return model.DeploymentTarget{}, errx.Conflict("不能在其他环境使用原 GitOps 部署来源")
			}
		}
	}
	return target, nil
}

func deploymentTargetForRecord(record *model.DeploymentRecord, app *model.Application, env *model.Environment, binding *model.GitOpsBinding) (model.DeploymentTarget, error) {
	if record.Target == nil && isTakeoverEnv(app, env.ID) && (stringValue(record.Path) != app.Takeover.ChartPath ||
		stringValue(record.TargetRevision) != app.Takeover.Revision || record.Path == nil || record.TargetRevision == nil) {
		return model.DeploymentTarget{}, errx.Conflict("旧发布记录与当前接管来源不一致，请重新发起部署")
	}
	target, err := resolveDeploymentTarget(app, env, stringValue(record.Path), stringValue(record.TargetRevision), binding)
	if err != nil {
		return model.DeploymentTarget{}, err
	}
	if record.Target != nil {
		target.ArgoUID = record.Target.ArgoUID
		target.ArgoCreateState = record.Target.ArgoCreateState
		target.ArgoCreateHelmDigest = record.Target.ArgoCreateHelmDigest
		target.RestoreValuesCommitSHA = record.Target.RestoreValuesCommitSHA
		target.ImageRepository = record.Target.ImageRepository
	}
	if record.EnvironmentID != env.ID || record.ApplicationID != app.ID ||
		record.ArgoCDApplicationName != target.Name || (record.Target != nil && (!deploymentTargetIdentityMatches(*record.Target, target) || record.Namespace != target.Namespace)) {
		return model.DeploymentTarget{}, errx.Conflict("发布目标与受理时不一致，请重新发起部署")
	}
	// 早期误存应用名的旧记录兼容：接管绑定与毕业后的 GitOps 绑定都会把工作负载
	// 迁到绑定命名空间，旧记录按当前绑定解析（毕业清空 takeover 后仍须兼容）
	legacyTakeoverNamespace := record.Namespace == app.Name &&
		(isTakeoverEnv(app, record.EnvironmentID) || (binding != nil && binding.EnvironmentID == record.EnvironmentID))
	if record.Target == nil && record.Namespace != "" && record.Namespace != target.Namespace && !legacyTakeoverNamespace {
		return model.DeploymentTarget{}, errx.Conflict("发布记录的命名空间与当前目标不一致")
	}
	return target, nil
}

// deploymentTargetIdentityMatches 仅校验不可变身份/来源/目标字段，
// 允许在途部署期间切换 AutoSync/SelfHeal/HPAManaged/TargetContainer 等运行策略开关而不误杀在途部署。
func deploymentTargetIdentityMatches(a, b model.DeploymentTarget) bool {
	return a.ArgoURL == b.ArgoURL &&
		a.Project == b.Project &&
		a.Name == b.Name &&
		a.Namespace == b.Namespace &&
		a.ClusterURL == b.ClusterURL &&
		a.Server == b.Server &&
		a.RepoURL == b.RepoURL &&
		a.Revision == b.Revision &&
		a.Path == b.Path &&
		a.ValuesPath == b.ValuesPath &&
		a.WorkloadKind == b.WorkloadKind &&
		a.WorkloadName == b.WorkloadName
}

const (
	deploymentAdmissionReadTimeout = 5 * time.Second
	deploymentCreateAnnotation     = "unideploy.io/created-by-deployment"
)

// rejectUnmanagedDeploymentBeforeCreate 首次创建 ArgoCD 应用前的集群存量防覆盖护栏：
// 若目标命名空间已存在同名 Deployment，直接拒绝首次建应用，防止新建带 auto-sync 的
// ArgoCD 应用绕过收编链路静默覆盖存量工作负载。
func (s *DeploymentService) rejectUnmanagedDeploymentBeforeCreate(ctx context.Context, app *model.Application, env *model.Environment, namespace, workloadName string) error {
	if app == nil || env == nil || strings.TrimSpace(env.K8sKubeconfig) == "" || strings.TrimSpace(namespace) == "" {
		return nil
	}
	workloadName = strings.TrimSpace(workloadName)
	if workloadName == "" {
		workloadName = app.Name
	}
	exists, err := k8s.CheckDeploymentExists(ctx, []byte(env.K8sKubeconfig), namespace, workloadName)
	if err != nil {
		return errx.ServiceUnavailableDetail("探测目标集群存量 Deployment 失败，已中止首次创建 ArgoCD 应用: ", err)
	}
	if exists {
		return errx.Conflict(fmt.Sprintf("目标环境 %s 的命名空间 %s 已存在存量 Deployment（%s），请先使用原地收编接入环境，避免直接部署覆盖现有工作负载", env.Name, namespace, workloadName))
	}
	return nil
}

func (s *DeploymentService) pinDeploymentTarget(ctx context.Context, app *model.Application, env *model.Environment, target *model.DeploymentTarget) error {
	ctx, cancel := context.WithTimeout(ctx, deploymentAdmissionReadTimeout)
	defer cancel()
	envTakeover := isTakeoverEnv(app, env.ID)
	live, err := s.argo(env).GetApplicationInProject(ctx, target.Name, target.Project)
	if errors.Is(err, argocd.ErrApplicationAbsent) && !envTakeover {
		if err := s.rejectUnmanagedDeploymentBeforeCreate(ctx, app, env, target.Namespace, target.WorkloadName); err != nil {
			return err
		}
		target.ArgoCreateState = model.ArgoCreateAllowed
		return nil
	}
	if err != nil {
		return deploymentArgoWriteError(err)
	}
	if _, err := liveDeploymentSource(live, deploymentSpec(*target, app, ""), envTakeover || env.RequireApproval || kustomize.IsManagedEnvAppDir(target.Path, env.Name, app.Name)); err != nil {
		return err
	}
	target.ArgoUID, err = deploymentApplicationUID(live)
	return err
}

func deploymentApplicationUID(live map[string]any) (string, error) {
	meta, _ := live["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	if uid == "" {
		return "", errx.Conflict("无法确认当前 ArgoCD 应用的 UID")
	}
	return uid, nil
}

func (s *DeploymentService) createDeploymentApplication(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, app *model.Application, env *model.Environment, target model.DeploymentTarget, spec argocd.ApplicationSpec) (bool, error) {
	// 凭证按目标环境的构建配置解析（回退应用级初始值）
	// B13 构建配置读取失败必须 fail closed：配置库故障时若继续，会创建不带
	// imagePullSecret 的部署，镜像拉取必然失败
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return false, errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	allowNS := env.AllowCreateNamespace
	spec.AllowCreateNamespace = &allowNS
	spec.ApplicationID = app.ID
	spec.EnvironmentID = env.ID
	spec.EnvironmentName = env.Name
	if envHasPullCredential && !spec.Kustomize {
		spec.ImagePullSecret = registryPullSecretName(app.Name)
	}
	_, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err == nil {
		return false, errx.Conflict("受理后已有同名 ArgoCD 应用，请核对目标后重新发起")
	}
	if !errors.Is(err, argocd.ErrApplicationAbsent) {
		return false, deploymentArgoWriteError(err)
	}
	// 执行前二次复核目标集群无存量同名 Deployment，关闭审批/排队期间的 TOCTOU 窗口
	if err := s.rejectUnmanagedDeploymentBeforeCreate(ctx, app, env, target.Namespace, target.WorkloadName); err != nil {
		return false, err
	}
	// 纯 GitOps 单一真相源：新建 ArgoCD 应用前先把目标镜像强一致提交到
	// Git envs/<env>/<app>/kustomization.yaml，避免 ArgoCD 首次 auto-sync 拉到旧 tag；Git 提交失败直接中止
	if spec.PureGitOps {
		if _, err := s.commitPureGitOpsImageTag(ctx, app, env, target, record); err != nil {
			return false, err
		}
	}
	manifest, err := argocd.RenderApplicationMap(spec)
	if err != nil {
		return false, err
	}
	metadata := manifest["metadata"].(map[string]any)
	metadata["annotations"] = map[string]any{deploymentCreateAnnotation: record.ID}
	digest, err := argoCreateSourceDigest(manifest, spec.Name)
	if err != nil {
		return false, err
	}
	claimed, err := s.deploys.ClaimArgoApplicationCreate(ctx, record.ID, digest)
	if err != nil || !claimed {
		return false, err
	}
	if envHasPullCredential {
		if _, err := s.ensureRegistryPullSecret(ctx, app, env, target.Namespace); err != nil {
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			now := time.Now()
			updated, persistErr := s.deploys.FailArgoCreateBeforeDispatchWithMessage(persistCtx, record.ID, now,
				"准备镜像拉取 Secret 失败，未向 ArgoCD 发起创建")
			if updated {
				record.Status, record.FinishedAt = model.DeploymentStatusFailed, &now
				s.onDeploymentTerminal(record, now)
			}
			return false, errors.Join(err, persistErr)
		}
	}
	sendErr := client.PostApplicationOnce(ctx, manifest)
	return s.confirmAfterArgoDispatch(ctx, record.ID, sendErr)
}

// A response code cannot settle a dispatched POST; only the original request's evidence can.
func (s *DeploymentService) confirmAfterArgoDispatch(ctx context.Context, id string, sendErr error) (bool, error) {
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	record, err := s.deploys.FindByID(readCtx, id)
	if err == nil && record.AppliedAt != nil {
		return true, nil
	}
	if err == nil {
		var uid string
		uid, err = s.confirmArgoWrite(readCtx, record, nil)
		if uid != "" {
			s.mirrorConfirmedDeploymentImage(ctx, record, uid)
			return true, nil
		}
	}
	// The intent is already durable; return it to the caller and let reconciliation retry the read.
	logger.WithCtx(ctx).Warn("ArgoCD 写入回执尚未确认", zap.String("deployment", id),
		zap.Bool("dispatch_error", sendErr != nil), zap.NamedError("dispatch_send_error", sendErr), zap.Error(err))
	return false, nil
}

func (s *DeploymentService) confirmArgoWrite(ctx context.Context, record *model.DeploymentRecord, audit *model.AuditLog) (string, error) {
	if record.UnconfirmedArgoWrite() == "" {
		return "", nil
	}
	uid, err := s.readArgoWriteEvidence(ctx, record, record.Environment)
	if err != nil {
		converged, convergeErr := s.failAbsentArgoCreate(ctx, record, err)
		if convergeErr != nil {
			logger.WithCtx(ctx).Warn("自动收敛未落地的 ArgoCD 创建失败", zap.String("deployment", record.ID), zap.Error(convergeErr))
		}
		if converged {
			return "", errx.Conflict("ArgoCD 未收到创建请求（应用不存在），已将部署收敛为失败并释放发布互斥")
		}
		return "", errx.Conflict("未能核验原 ArgoCD 写入回执；不会重发或释放发布互斥")
	}
	confirmed, err := s.deploys.ConfirmArgoWrite(ctx, record, uid, audit)
	if !confirmed || err != nil {
		return "", err
	}
	return uid, nil
}

// 创建是同步写：落地即立即可见，回查持续确认不存在（项目域 404）即证明请求未落地。
// 宽限期覆盖 POST 已被受理但回读尚未可见的瞬时窗口。
const argoCreateAbsentGrace = 10 * time.Minute

func (s *DeploymentService) failAbsentArgoCreate(ctx context.Context, record *model.DeploymentRecord, evidenceErr error) (bool, error) {
	if record.UnconfirmedArgoWrite() != model.DeploymentWriteCreate || record.StartedAt == nil ||
		!errors.Is(evidenceErr, argocd.ErrApplicationAbsent) {
		return false, nil
	}
	now := time.Now()
	if now.Sub(*record.StartedAt) < argoCreateAbsentGrace {
		return false, nil
	}
	failed, err := s.deploys.FailArgoCreateAfterAbsentWithMessage(ctx, record.ID, now, now.Add(-argoCreateAbsentGrace),
		"ArgoCD 未收到应用创建请求（应用不存在），自动收敛为 failed")
	if err != nil || !failed {
		return false, err
	}
	record.Status, record.FinishedAt = model.DeploymentStatusFailed, &now
	s.onDeploymentTerminal(record, now)
	logger.WithCtx(ctx).Warn("ArgoCD 创建请求未落地，自动收敛为失败",
		zap.String("deployment", record.ID), zap.String("argocd_app", record.ArgoCDApplicationName))
	return true, nil
}

func (s *DeploymentService) readArgoWriteEvidence(ctx context.Context, dispatched *model.DeploymentRecord, env *model.Environment) (string, error) {
	target := dispatched.Target
	if target == nil || env == nil || !env.IsActive || env.ID != dispatched.EnvironmentID || target.ArgoURL == "" ||
		target.ArgoURL != takeoverArgoURL(env.ArgoCDURL) || target.ClusterURL != env.K8sClusterURL ||
		target.Name == "" || target.Project == "" || target.Name != dispatched.ArgoCDApplicationName || target.Namespace != dispatched.Namespace {
		return "", errx.Conflict("原部署环境或回执目标已变化")
	}
	readCtx, cancel := context.WithTimeout(ctx, deploymentAdmissionReadTimeout)
	defer cancel()
	client := s.argo(env)
	spec := deploymentTargetSpec(*target)
	spec.ImageTag = dispatched.ImageTag
	if dispatched.ArgoApplicationCreateUnconfirmed() {
		return readCreatedDeploymentApplication(readCtx, client, dispatched, spec)
	}
	if !dispatched.RollbackSyncUnconfirmed() || target.ArgoUID == "" {
		return "", errx.Conflict("缺少原同步派发记录或 ArgoCD 应用 UID")
	}
	live, err := readAppliedDeployment(readCtx, client, dispatched, spec)
	if err != nil {
		return "", err
	}
	if !argocd.ApplicationHasSyncRequest(live, "rollback:"+dispatched.ID) {
		return "", errx.Conflict("未读到本次回滚同步回执")
	}
	return target.ArgoUID, nil
}

func (s *DeploymentService) mirrorConfirmedDeploymentImage(ctx context.Context, dispatched *model.DeploymentRecord, uid string) {
	if s.applicationSvc == nil || dispatched.Target == nil || dispatched.Target.ValuesPath == "" ||
		strings.TrimSpace(dispatched.GitCommitSHA) != "" || ctx.Err() != nil {
		return
	}
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	until := time.Now().Add(20 * time.Second).Truncate(time.Microsecond)
	if err := s.apps.ClaimExternalWrite(opCtx, dispatched.ApplicationID, until, true); err != nil {
		logger.WithCtx(ctx).Warn("已确认发布的 Git 双写未领取", zap.String("deployment", dispatched.ID), zap.Error(err))
		return
	}
	defer func() {
		releaseCtx, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer release()
		if err := s.apps.ReleaseExternalWrite(releaseCtx, dispatched.ApplicationID, until); err != nil {
			logger.WithCtx(ctx).Warn("释放 Git 双写操作权失败", zap.String("deployment", dispatched.ID), zap.Error(err))
		}
	}()
	expected := *dispatched.Target
	expected.ArgoUID, expected.ArgoCreateState, expected.ArgoCreateHelmDigest = uid, "", ""
	verifyLocal := func(ctx context.Context) (*model.DeploymentRecord, error) {
		current, err := s.deploys.FindByID(ctx, dispatched.ID)
		if err != nil {
			return nil, err
		}
		if !deploymentCanTrack(current) || current.Application == nil || current.Environment == nil || !current.Environment.IsActive ||
			current.Target == nil || *current.Target != expected || current.ImageTag != dispatched.ImageTag ||
			current.Application.ExternalWriteUntil == nil || !current.Application.ExternalWriteUntil.Equal(until) || !until.After(time.Now()) {
			return nil, errx.Conflict("发布目标或写入领取已变化，未双写 Git")
		}
		binding, err := s.envBinding(ctx, current.Application, current.EnvironmentID)
		if err != nil {
			return nil, err
		}
		if _, err := deploymentTargetForRecord(current, current.Application, current.Environment, binding); err != nil {
			return nil, err
		}
		return current, nil
	}
	if current, err := verifyLocal(opCtx); err == nil {
		s.commitImageTagGit(opCtx, current.Application, expected, current, func(ctx context.Context) error {
			seen, err := verifyLocal(ctx)
			if err != nil {
				return err
			}
			observedUID, err := s.readArgoWriteEvidence(ctx, dispatched, seen.Environment)
			if err != nil || observedUID != uid {
				return errx.Conflict("原 ArgoCD 对象或派发证据已变化，未双写 Git")
			}
			latest, err := verifyLocal(ctx)
			if err != nil {
				return err
			}
			if latest.Environment.ArgoCDToken != seen.Environment.ArgoCDToken {
				return errx.Conflict("原 ArgoCD 连接已变化，未双写 Git")
			}
			return nil
		})
	}
}

func readCreatedDeploymentApplication(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, spec argocd.ApplicationSpec) (string, error) {
	live, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err != nil {
		return "", err
	}
	metadata, _ := live["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	if annotations[deploymentCreateAnnotation] != record.ID {
		return "", errx.Conflict("无法证明同名 ArgoCD 应用由本次发布创建")
	}
	if _, err := liveDeploymentSource(live, spec, true); err != nil {
		return "", err
	}
	digest, err := argoCreateSourceDigest(live, spec.Name)
	if err != nil || record.Target.ArgoCreateHelmDigest == "" || digest != record.Target.ArgoCreateHelmDigest {
		return "", errx.Conflict("ArgoCD 来源配置与原创建请求不一致")
	}
	if spec.AutomatedEnabled() && !liveHasAutomatedSync(live) {
		return "", errx.Conflict("ArgoCD 应用尚未启用自动同步")
	}
	return deploymentApplicationUID(live)
}

func argoCreateSourceDigest(application map[string]any, name string) (string, error) {
	spec, _ := application["spec"].(map[string]any)
	source, _ := spec["source"].(map[string]any)
	sources, multi := spec["sources"].([]any)
	if source == nil || (spec["sources"] != nil && !multi) || len(sources) != 0 {
		return "", errx.Conflict("原创建请求必须使用单一部署来源")
	}
	helm, _ := source["helm"].(map[string]any)
	source = maps.Clone(source)
	if helm == nil {
		encoded, err := json.Marshal(source)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
	}
	helm = maps.Clone(helm)
	source["helm"] = helm
	if helm["releaseName"] == nil || helm["releaseName"] == "" {
		helm["releaseName"] = name
	}
	if helm["ignoreMissingValueFiles"] == false {
		delete(helm, "ignoreMissingValueFiles")
	}
	// S5 纯 GitOps 形态在未配置 imagePullSecret 时无 helm.parameters（omitempty）；
	// 缺失或空列表均归一化为删除键，非空时保持顺序与重数严格核验
	if rawParams, exists := helm["parameters"]; !exists || rawParams == nil {
		delete(helm, "parameters")
	} else {
		parameters, ok := rawParams.([]any)
		if !ok {
			return "", errx.Conflict("ArgoCD Helm 参数不可核验")
		}
		if len(parameters) == 0 {
			delete(helm, "parameters")
		} else {
			// Keep order and multiplicity: a duplicate or reordered assignment need not be equivalent to the dispatched source.
			normalized := make([]map[string]any, 0, len(parameters))
			for _, raw := range parameters {
				parameter, ok := raw.(map[string]any)
				if !ok {
					return "", errx.Conflict("ArgoCD Helm 参数不可核验")
				}
				parameter = maps.Clone(parameter)
				if parameter["forceString"] == false {
					delete(parameter, "forceString")
				}
				normalized = append(normalized, parameter)
			}
			helm["parameters"] = normalized
		}
	}
	encoded, err := json.Marshal(source)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded)), nil
}
