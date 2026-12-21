package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gopkg.in/yaml.v3"
)

var imageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// Select the named application container; never change an unrelated sidecar.
func primaryImageNode(content, name, namespace string) (*yaml.Node, *yaml.Node, string, error) {
	if _, err := validateValues(content, name, namespace); err != nil {
		return nil, nil, "", err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		// validateValues 已做过一遍强校验，此处为防御分支；同样带上下文避免裸 err
		return nil, nil, "", errx.Validation(fmt.Sprintf("应用 %s 的 values YAML 解析失败：%s", name, err.Error()))
	}
	root := doc.Content[0]
	containers := yamlField(root, "containers")
	if containers == nil || containers.Kind != yaml.SequenceNode || len(containers.Content) == 0 {
		return nil, nil, "", errx.Validation("values 缺少可识别的应用容器")
	}
	var primary *yaml.Node
	for _, c := range containers.Content {
		if n := yamlField(c, "name"); n != nil && n.Value == name {
			if primary != nil {
				return nil, nil, "", errx.Validation("values 存在重复的应用容器")
			}
			primary = c
		}
	}
	if primary == nil && len(containers.Content) == 1 {
		primary = containers.Content[0]
	}
	if primary == nil || primary.Kind != yaml.MappingNode || primary.Anchor != "" || yamlField(primary, "<<") != nil {
		return nil, nil, "", errx.Validation("无法确定主容器，请在部署模板中配置容器名称")
	}
	if img := yamlField(primary, "image"); img != nil && img.Value != "" {
		if img.Kind != yaml.ScalarNode || img.Tag != "!!str" || img.Anchor != "" {
			return nil, nil, "", errx.Validation("主容器镜像必须为字符串，不能使用 YAML 别名")
		}
		return &doc, primary, img.Value, nil
	}
	img := yamlField(root, "image")
	for _, c := range containers.Content {
		if c != primary {
			other := yamlField(c, "image")
			if other == nil || other.Value == "" {
				return nil, nil, "", errx.Validation("多个容器共用默认镜像，请在部署模板中为各容器单独配置镜像")
			}
		}
	}
	if img == nil || img.Kind != yaml.MappingNode || img.Anchor != "" || yamlField(img, "<<") != nil {
		return nil, nil, "", errx.Validation("values 未配置应用镜像仓库")
	}
	repo, tag := yamlField(img, "repository"), yamlField(img, "tag")
	if repo == nil || repo.Kind != yaml.ScalarNode || repo.Tag != "!!str" || repo.Anchor != "" || repo.Value == "" {
		return nil, nil, "", errx.Validation("values 镜像仓库必须为字符串")
	}
	image := repo.Value
	if tag != nil {
		if tag.Kind != yaml.ScalarNode || tag.Anchor != "" {
			return nil, nil, "", errx.Validation("values 镜像版本不受支持")
		}
		image += ":" + tag.Value
	}
	return &doc, img, image, nil
}

func imageRepository(image string) string {
	image = strings.SplitN(strings.TrimSpace(image), "@", 2)[0]
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		image = image[:colon]
	}
	return image
}

func registryImageLocation(image string) (string, string) {
	repo := imageRepository(image)
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) == 2 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		return strings.ToLower(parts[0]), parts[1]
	}
	if len(parts) == 1 {
		repo = "library/" + repo
	}
	return "docker.io", repo
}

// normalizedImageLocation 归一 docker.io 别名后的仓库定位（host, repo）
func normalizedImageLocation(image string) (string, string) {
	host, repo := registryImageLocation(image)
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "docker.io"
	}
	return host, repo
}

// sameImageRepository 两个镜像仓库引用是否指向同一仓库（host 归一化比较）
func sameImageRepository(a, b string) bool {
	ah, ar := normalizedImageLocation(a)
	bh, br := normalizedImageLocation(b)
	return ah == bh && ar == br
}

func credentialRegistryHost(c model.RegistryCredential) string {
	if c.Type == "dockerhub" {
		return "docker.io"
	}
	// SWR 无 RegistryURL 概念（认证走 Region），拉取端点按 Region 派生，
	// 与 registry.SWRClient.swrHost 同构
	if c.Type == model.CredentialTypeHuaweiCloudSWR {
		if c.Region == "" {
			return ""
		}
		return strings.ToLower("swr." + c.Region + ".myhuaweicloud.com")
	}
	base, _ := registry.SplitBaseAndPrefix(c.RegistryURL)
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// Only a credential explicitly associated with this host may be sent to it.
func (s *ApplicationService) takeoverImageClient(ctx context.Context, app *model.Application) (registry.Client, string, error) {
	bound, c, project, err := s.valuesTarget(ctx, app.ID)
	if err != nil {
		return nil, "", err
	}
	// 接管应用的镜像仓库/凭证按绑定环境的构建配置解析（回退应用级初始值）
	cfg, err := s.effectiveBuildConfig(ctx, app, bound.Takeover.EnvironmentID)
	if err != nil {
		return nil, "", err
	}
	f, err := c.GetFile(ctx, project, bound.Takeover.ValuesPath, bound.Takeover.Revision)
	if err != nil {
		return nil, "", valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return nil, "", errx.Validation("values 文件无法解码")
	}
	_, _, image, err := primaryImageNode(content, app.Name, bound.Takeover.Namespace)
	if err != nil {
		return nil, "", err
	}
	host, repo := registryImageLocation(image)
	if host == "index.docker.io" || host == "registry-1.docker.io" {
		host = "docker.io"
	}
	if s.creds == nil {
		return nil, "", errx.Validation("镜像凭证服务未配置")
	}
	var chosen *model.RegistryCredential
	if cfg.RegistryCredentialID != "" {
		chosen, err = s.creds.FindByID(ctx, cfg.RegistryCredentialID)
		if err != nil {
			return nil, "", errx.Validation("应用关联的镜像凭证不存在，请重新选择")
		}
		if credentialRegistryHost(*chosen) != host {
			return nil, "", errx.Validation("values 镜像地址与应用镜像凭证不匹配")
		}
	} else {
		creds, e := s.creds.List(ctx)
		if e != nil {
			return nil, "", e
		}
		for i := range creds {
			if credentialRegistryHost(creds[i]) == host {
				if chosen != nil {
					return nil, "", errx.Validation("该镜像仓库有多个凭证，请在环境构建配置中选择")
				}
				chosen = &creds[i]
			}
		}
	}
	if chosen != nil {
		client, _, e := registry.ClientForCredential(registry.CredentialParams{Type: chosen.Type, RegistryURL: chosen.RegistryURL, Username: chosen.Username, Secret: chosen.Secret, Region: chosen.Region, ProjectID: chosen.ProjectID})
		return client, repo, e
	}
	if cfg.RegistryType != "" && s.registry != nil {
		if credentialRegistryHost(model.RegistryCredential{Type: cfg.RegistryType, RegistryURL: cfg.RegistryURL}) != host {
			return nil, "", errx.Validation("values 镜像地址与应用镜像仓库不匹配")
		}
		client, _, e := s.registry.ClientFor(cfg.RegistryType, cfg.RegistryURL)
		return client, repo, e
	}
	if host == "docker.io" {
		return registry.NewDockerHubClient("", ""), repo, nil
	}
	return nil, "", errx.Validation("未找到 values 镜像仓库对应的凭证，请在编辑应用中配置")
}

// isTakeoverEnv 判断应用在目标环境是否处于进行中的接管绑定（跨环境接管并存时，
// 仅接管环境本身走接管分支，其他已毕业/GitOps 绑定环境走标准 GitOps 路径）
func isTakeoverEnv(app *model.Application, envID string) bool {
	if app == nil || app.Takeover == nil || app.Takeover.Status != model.TakeoverBindingStatusRegistered {
		return false
	}
	return app.Takeover.EnvironmentID == "" || (envID != "" && app.Takeover.EnvironmentID == envID)
}

func validateTakeoverEnvironment(app *model.Application, env *model.Environment) error {
	b := app.Takeover
	if b == nil || b.Status != "registered" || b.EnvironmentID != env.ID || b.Namespace == "" || b.ArgoCDApplication == "" || !env.IsActive {
		return errx.Validation("只能发布到此应用已绑定的活跃环境")
	}
	return nil
}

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
	bind := func(repo, rev, chart, values, namespace, project, name string) error {
		if repo == "" || rev == "" || chart == "" || !valuesPathSupported(values, app.Name) {
			return errx.Conflict("部署模板绑定不完整")
		}
		if (path != "" && path != chart) || (revision != "" && revision != rev) {
			return errx.Conflict("请求的部署来源与当前 GitOps 绑定不一致")
		}
		target.RepoURL, target.Revision, target.Path, target.ValuesPath = repo, rev, chart, values
		target.Server, target.ReleaseName = "https://kubernetes.default.svc", app.Name
		if namespace != "" {
			target.Namespace = namespace
		}
		if project != "" {
			target.Project = project
		}
		if name != "" {
			target.Name = name
		}
		return nil
	}
	if isTakeoverEnv(app, env.ID) {
		if err := validateTakeoverEnvironment(app, env); err != nil {
			return model.DeploymentTarget{}, err
		}
		b := app.Takeover
		if err := bind(b.RepoURL, b.Revision, b.ChartPath, b.ValuesPath, b.Namespace, b.Project, b.ArgoCDApplication); err != nil {
			return model.DeploymentTarget{}, err
		}
	} else {
		// 环境级绑定未命中（nil）时回落主绑定：运行时调用方传的是 envBinding 的结果，
		// 主绑定在其他环境时这里为 nil，若整段跳过会同时架空「禁止静默回退」护栏
		// 与 GitRepo/ChartPath 校验；老源码仓应用 app.GitOps 同为 nil，不受影响。
		b := binding
		if b == nil {
			b = app.GitOps
		}
		// 纯接管应用部署到未绑定环境仍按接管环境约束拒绝；跨环境接管并存或已回滚后新接入环境时，已绑定环境放行走 GitOps 分支
		if app.Takeover != nil && (b == nil || b.EnvironmentID != env.ID) {
			if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
				return model.DeploymentTarget{}, validateTakeoverEnvironment(app, env)
			}
			return model.DeploymentTarget{}, errx.Conflict(fmt.Sprintf("目标环境 %s 尚未接入 GitOps 部署配置，请先在应用详情页「接入环境」", env.Name))
		}
		if b != nil {
			switch {
			case b.EnvironmentID == env.ID && b.EnvironmentID != "":
				if err := bind(b.RepoURL, b.Revision, b.ChartPath, b.ValuesPath, b.Namespace, b.Project, b.ArgoCDApplication); err != nil {
					return model.DeploymentTarget{}, err
				}
			case b.EnvironmentID == "" && b.ValuesPath == "apps/"+app.Name+"/values.yaml" && b.ArgoCDApplication == "" && b.Project == "":
				if err := bind(b.RepoURL, b.Revision, b.ChartPath, b.ValuesPath, b.Namespace, "", ""); err != nil {
					return model.DeploymentTarget{}, err
				}
			default:
				// 已绑定其他环境的 GitOps 应用不再静默回退到源码仓（k8s/<env>），
				// 避免跳过环境接入与存量探测、在无绑定行的情况下直接新建 ArgoCD 应用
				if b.EnvironmentID != "" {
					return model.DeploymentTarget{}, errx.Conflict(fmt.Sprintf("目标环境 %s 尚未接入 GitOps 部署配置，请先在应用详情页「接入环境」；若该环境集群已存在存量同名负载，请前往接管工作台反推收编", env.Name))
				}
				if app.GitRepo == "" {
					return model.DeploymentTarget{}, errx.Conflict("目标环境没有部署模板，且应用未配置源码仓库")
				}
				// A history retry can carry the original template path; it must not select it in another environment.
				if path != "" && path == b.ChartPath {
					return model.DeploymentTarget{}, errx.Conflict("不能在其他环境使用原 GitOps 部署来源")
				}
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
	}
	if record.EnvironmentID != env.ID || record.ApplicationID != app.ID ||
		record.ArgoCDApplicationName != target.Name || (record.Target != nil && (*record.Target != target || record.Namespace != target.Namespace)) {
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

const (
	deploymentAdmissionReadTimeout = 5 * time.Second
	deploymentCreateAnnotation     = "unideploy.io/created-by-deployment"
)

// rejectUnmanagedDeploymentBeforeCreate 首次创建 ArgoCD 应用前的集群存量防覆盖护栏：
// 若目标命名空间已存在同名 Deployment，直接拒绝首次建应用，防止新建带 auto-sync 的
// ArgoCD 应用绕过接管链路静默收编并覆盖存量工作负载。
func (s *DeploymentService) rejectUnmanagedDeploymentBeforeCreate(ctx context.Context, app *model.Application, env *model.Environment, namespace string) error {
	if app == nil || env == nil || strings.TrimSpace(env.K8sKubeconfig) == "" || strings.TrimSpace(namespace) == "" {
		return nil
	}
	exists, err := k8s.CheckDeploymentExists(ctx, []byte(env.K8sKubeconfig), namespace, app.Name)
	if err != nil {
		return errx.ServiceUnavailableDetail("探测目标集群存量 Deployment 失败，已中止首次创建 ArgoCD 应用: ", err)
	}
	if exists {
		return errx.Conflict(fmt.Sprintf("目标环境 %s 的命名空间 %s 已存在存量同名 Deployment（%s），请先前往接管工作台反推收编，避免直接部署覆盖现有工作负载", env.Name, namespace, app.Name))
	}
	return nil
}

func (s *DeploymentService) pinDeploymentTarget(ctx context.Context, app *model.Application, env *model.Environment, target *model.DeploymentTarget) error {
	ctx, cancel := context.WithTimeout(ctx, deploymentAdmissionReadTimeout)
	defer cancel()
	envTakeover := isTakeoverEnv(app, env.ID)
	live, err := s.argo(env).GetApplicationInProject(ctx, target.Name, target.Project)
	if errors.Is(err, argocd.ErrApplicationAbsent) && !envTakeover {
		if err := s.rejectUnmanagedDeploymentBeforeCreate(ctx, app, env, target.Namespace); err != nil {
			return err
		}
		target.ArgoCreateState = model.ArgoCreateAllowed
		return nil
	}
	if err != nil {
		return deploymentArgoWriteError(err)
	}
	if _, err := liveDeploymentSource(live, deploymentSpec(*target, app, ""), envTakeover || env.RequireApproval); err != nil {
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
	// imagePullSecret 的 ArgoCD 应用，镜像拉取必然失败
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return false, errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	if envHasPullCredential {
		spec.ImagePullSecret = registryPullSecretName(app.Name)
		index, err := s.pullSecretParamIndex(ctx, app, target)
		if err != nil {
			return false, err
		}
		spec.ImagePullSecretIndex = index
	}
	_, err := client.GetApplicationInProject(ctx, spec.Name, spec.Project)
	if err == nil {
		return false, errx.Conflict("受理后已有同名 ArgoCD 应用，请核对目标后重新发起")
	}
	if !errors.Is(err, argocd.ErrApplicationAbsent) {
		return false, deploymentArgoWriteError(err)
	}
	// 执行前二次复核目标集群无存量同名 Deployment，关闭审批/排队期间的 TOCTOU 窗口
	if err := s.rejectUnmanagedDeploymentBeforeCreate(ctx, app, env, target.Namespace); err != nil {
		return false, err
	}
	// S5 纯 GitOps 单一真相源：新建 ArgoCD 应用前先把目标 image.tag 强一致提交到
	// Git values.yaml，避免 ArgoCD 首次 auto-sync 拉到旧 tag；Git 提交失败直接中止
	if spec.PureGitOps {
		if _, err := s.commitPureGitOpsImageTag(ctx, app, target, record); err != nil {
			return false, err
		}
	}
	// ArgoCD 对不带 project 的缺失应用恒返 403，跨项目同名由 Secret 归属注解与创建冲突兜底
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
	if spec.ImagePullSecret != "" {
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
	if s.applicationSvc == nil || dispatched.Target.ValuesPath == "" || ctx.Err() != nil {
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
		return "", errx.Conflict("ArgoCD Helm 配置与原创建请求不一致")
	}
	if !liveHasAutomatedSync(live) {
		return "", errx.Conflict("ArgoCD 应用尚未启用自动同步")
	}
	return deploymentApplicationUID(live)
}

func argoCreateSourceDigest(application map[string]any, name string) (string, error) {
	spec, _ := application["spec"].(map[string]any)
	source, _ := spec["source"].(map[string]any)
	helm, _ := source["helm"].(map[string]any)
	sources, multi := spec["sources"].([]any)
	if helm == nil || (spec["sources"] != nil && !multi) || len(sources) != 0 {
		return "", errx.Conflict("原创建请求必须使用单一 Helm 来源")
	}
	source = maps.Clone(source)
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

var errDeploymentTargetDrift = errors.New("发布目标归属无法确认")

func deploymentObservationTarget(record *model.DeploymentRecord, binding *model.GitOpsBinding) (model.DeploymentTarget, error) {
	if record.Application == nil || record.Environment == nil {
		return model.DeploymentTarget{}, fmt.Errorf("%w：应用或环境已删除", errDeploymentTargetDrift)
	}
	var target model.DeploymentTarget
	var err error
	if record.Target == nil && record.GitOpsImage != "" {
		// 早期按完整镜像跟踪的接管记录没有持久化 chart/branch，以仍匹配的接管绑定补齐；
		// 毕业后 takeover 已清空，用毕业环境的 GitOps 绑定补齐（旧 Argo 名保留在绑定中）
		graduatedBinding := binding != nil && binding.EnvironmentID == record.EnvironmentID
		if !isTakeoverEnv(record.Application, record.EnvironmentID) && !graduatedBinding {
			return target, errDeploymentTargetDrift
		}
		target, err = resolveDeploymentTarget(record.Application, record.Environment, stringValue(record.Path), stringValue(record.TargetRevision), binding)
		if err == nil && record.ArgoCDApplicationName != target.Name {
			err = errDeploymentTargetDrift
		}
	} else {
		target, err = deploymentTargetForRecord(record, record.Application, record.Environment, binding)
	}
	if err != nil || target.Name == "" || target.Project == "" || target.ArgoURL == "" {
		if err == nil {
			err = errors.New("发布绑定缺少 ArgoCD 地址、应用名或项目")
		}
		return model.DeploymentTarget{}, fmt.Errorf("%w：%v", errDeploymentTargetDrift, err)
	}
	return target, nil
}

func readDeploymentApplication(ctx context.Context, client *argocd.Client, record *model.DeploymentRecord, target model.DeploymentTarget) (map[string]any, map[string]any, error) {
	live, err := client.GetApplicationInProject(ctx, target.Name, target.Project)
	if err != nil {
		return nil, nil, err
	}
	source, err := liveDeploymentSource(live, deploymentSpec(target, record.Application, record.ImageTag), true)
	if err == nil {
		err = checkDeploymentArgoUID(live, target.ArgoUID)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w：%v", errDeploymentTargetDrift, err)
	}
	return live, source, nil
}

func sameDeploymentDestination(a, b model.DeploymentTarget) bool {
	return a.ArgoURL == b.ArgoURL && a.Project == b.Project && a.Name == b.Name &&
		a.Namespace == b.Namespace && a.ClusterURL == b.ClusterURL && a.Server == b.Server
}

func liveDeploymentSource(live map[string]any, target argocd.ApplicationSpec, exactSource bool) (map[string]any, error) {
	conflict := errx.Conflict("ArgoCD 应用的项目、目标或来源与本次发布不一致")
	meta, _ := live["metadata"].(map[string]any)
	spec, _ := live["spec"].(map[string]any)
	dest, _ := spec["destination"].(map[string]any)
	if meta["name"] != target.Name || meta["deletionTimestamp"] != nil || spec["project"] != target.Project ||
		dest["server"] != target.DestinationServer || dest["namespace"] != target.DestinationNamespace {
		return nil, conflict
	}
	source, _ := spec["source"].(map[string]any)
	prefix := ""
	if sources, _ := spec["sources"].([]any); len(sources) > 0 {
		if source != nil || len(sources) != 2 || len(target.ValuesFiles) != 1 {
			return nil, conflict
		}
		var values map[string]any
		for _, raw := range sources {
			part, _ := raw.(map[string]any)
			if part["ref"] == "values" {
				values = part
			} else {
				source = part
			}
		}
		if values == nil || values["repoURL"] != target.RepoURL || values["targetRevision"] != target.TargetRevision ||
			values["path"] != nil || values["chart"] != nil || values["helm"] != nil {
			return nil, conflict
		}
		prefix = "$values/"
	}
	if source == nil || source["repoURL"] != target.RepoURL || source["ref"] != nil || source["chart"] != nil {
		return nil, conflict
	}
	if (exactSource || len(target.ValuesFiles) != 0) && (source["targetRevision"] != target.TargetRevision || source["path"] != target.Path) {
		return nil, conflict
	}
	if exactSource || len(target.ValuesFiles) != 0 {
		helm, _ := source["helm"].(map[string]any)
		files, ok := helm["valueFiles"].([]any)
		if (helm["valueFiles"] != nil && !ok) || len(files) != len(target.ValuesFiles) {
			return nil, conflict
		}
		for i, path := range target.ValuesFiles {
			if prefix != "" {
				path = prefix + strings.TrimPrefix(path, "../../")
			}
			if files[i] != path {
				return nil, conflict
			}
		}
	}
	return source, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func deploymentSpec(target model.DeploymentTarget, app *model.Application, tag string) argocd.ApplicationSpec {
	spec := deploymentTargetSpec(target)
	spec.ImageTag, spec.Replicas = tag, app.DefaultReplicas
	return spec
}

func deploymentTargetSpec(target model.DeploymentTarget) argocd.ApplicationSpec {
	spec := argocd.ApplicationSpec{
		Name: target.Name, Project: target.Project, RepoURL: target.RepoURL, TargetRevision: target.Revision, Path: target.Path,
		DestinationNamespace: target.Namespace, DestinationServer: target.Server, ReleaseName: target.ReleaseName,
	}
	if target.ValuesPath != "" {
		spec.ValuesFiles = []string{"../../" + target.ValuesPath}
		spec.UseValuesReplicas = true
		spec.PureGitOps = true
	}
	return spec
}

// takeoverUnified 应用已迁移到统一平台部署形态的判定：live spec 的 Helm source
// 带 image.tag 参数（接管登记时是无参数 + 手动 Sync 形态）
func liveHasImageTagParameter(live map[string]any) bool {
	spec, _ := live["spec"].(map[string]any)
	sources, multi := spec["sources"].([]any)
	if !multi {
		if spec["source"] != nil {
			sources = []any{spec["source"]}
		}
	}
	for _, raw := range sources {
		source, _ := raw.(map[string]any)
		helm, _ := source["helm"].(map[string]any)
		parameters, _ := helm["parameters"].([]any)
		for _, p := range parameters {
			if pm, ok := p.(map[string]any); ok && pm["name"] == "image.tag" {
				return true
			}
		}
	}
	return false
}

// workloadDiffPaths 迁移安全校验关注的工作负载字段前缀：差异落在这些路径上
// 意味着统一 spec 后 ArgoCD 会立即改写现有工作负载
var workloadDiffPaths = []string{
	"spec.replicas",
	"spec.template.spec.containers",
	"spec.template.spec.initContainers",
	"spec.template.spec.volumes",
	"spec.template.spec.nodeSelector",
	"spec.template.spec.tolerations",
	"spec.strategy",
}

// hasUnexpectedWorkloadChange 把渲染目标与 live 的工作负载差异分为两类：
//   - 用户主动升级镜像：容器 image 变为目标镜像（本次部署请求的 image.tag 注入结果）→ 放行
//   - 其余工作负载差异（replicas/env/resources/volumes/亲和容忍/策略等）：values/chart
//     与 live 的非预期偏差，迁移后 auto-sync 会立即 patch 工作负载 → 拦截
//
// 返回需要确认的差异明细；空切片表示可安全迁移
func hasUnexpectedWorkloadChange(details []takeover.DiffDetail, targetImage string) []takeover.DiffDetail {
	unexpected := make([]takeover.DiffDetail, 0)
	for _, d := range details {
		hit := false
		for _, prefix := range workloadDiffPaths {
			if d.Path == prefix || strings.HasPrefix(d.Path, prefix+".") || strings.HasPrefix(d.Path, prefix+"[") {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		// 用户主动升级的镜像差异：目标容器的 image 变为本次部署指定的镜像
		if strings.HasSuffix(d.Path, ".image") && d.Rendered == targetImage {
			continue
		}
		unexpected = append(unexpected, d)
	}
	return unexpected
}

// updateDeploymentApplication 写入 ArgoCD 应用；changed 表示本次是否真正改动了 spec。
// 同 Tag 重部署时 changed=false：调用方据此跳过「等待新 rollout」，直接复用当前健康状态（B12）。
// S5 纯 GitOps（spec.PureGitOps=true）：不再向 ArgoCD 写入 image.tag 参数，并对存量遗留的
// image.tag 参数执行自动清除（传空 tag 给 PatchDeploymentImage），确保 Git values.yaml 是唯一真相源。
func (s *DeploymentService) updateDeploymentApplication(ctx context.Context, client *argocd.Client, app *model.Application, env *model.Environment, spec argocd.ApplicationSpec, uid string, force, approved bool) (bool, error) {
	envTakeover := isTakeoverEnv(app, env.ID)
	imageOnly := approved && !envTakeover
	patchTag := spec.ImageTag
	if spec.PureGitOps {
		patchTag = ""
	}
	changed := false
	err := client.EnsureApplicationChecked(ctx, spec, false, func(live, desired map[string]any) (bool, error) {
		change, err := func() (bool, error) {
			if err := checkDeploymentArgoUID(live, uid); err != nil {
				return false, err
			}
			source, err := liveDeploymentSource(live, spec, envTakeover || imageOnly)
			if err != nil {
				return false, err
			}
			if imageOnly {
				return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
			}
			if envTakeover {
				migrated := liveHasAutomatedSync(live)
				if !spec.PureGitOps {
					migrated = migrated && liveHasImageTagParameter(live)
				}
				if migrated {
					return argocd.PatchDeploymentImage(source, patchTag, spec.ImagePullSecret, spec.ImagePullSecretIndex)
				}
				if !force {
					if err := s.checkTakeoverWorkloadDiff(ctx, app, env, spec.ImageTag); err != nil {
						return false, err
					}
				}
			}
			desiredSpec, _ := desired["spec"].(map[string]any)
			mergedSpec := make(map[string]any, len(desiredSpec)+1)
			for key, value := range desiredSpec {
				mergedSpec[key] = value
			}
			// 免管规则只存在于 ArgoCD 应用 live spec，desired 模板不渲染它；
			// 重建 spec 时必须原样保留，且不改写重试共享的 desired
			if _, has := mergedSpec["ignoreDifferences"]; !has {
				if liveSpec, ok := live["spec"].(map[string]any); ok {
					if rules, ok := liveSpec["ignoreDifferences"]; ok {
						mergedSpec["ignoreDifferences"] = rules
					}
				}
			}
			if reflect.DeepEqual(live["spec"], mergedSpec) {
				return false, nil
			}
			live["spec"] = mergedSpec
			return true, nil
		}()
		if err == nil && change {
			changed = true
		}
		return change, err
	}, func(live map[string]any) error {
		if err := checkDeploymentArgoUID(live, uid); err != nil {
			return err
		}
		if err := verifyDeploymentImageSpec(live, spec); err != nil {
			return err
		}
		if !imageOnly && !liveHasAutomatedSync(live) {
			return errx.Conflict("ArgoCD 应用尚未启用自动同步")
		}
		return nil
	})
	return changed, err
}

func liveHasAutomatedSync(live map[string]any) bool {
	spec, _ := live["spec"].(map[string]any)
	policy, _ := spec["syncPolicy"].(map[string]any)
	automated, ok := policy["automated"].(map[string]any)
	return ok && automated["enabled"] != false
}

func rollbackDeploymentSource(live map[string]any, spec argocd.ApplicationSpec, exactSource, requireMigrated bool) (map[string]any, error) {
	source, err := liveDeploymentSource(live, spec, exactSource)
	if err != nil {
		return nil, err
	}
	if requireMigrated {
		migrated := liveHasAutomatedSync(live)
		if !spec.PureGitOps {
			migrated = migrated && helmSourceParameter(source, "image.tag") != ""
		}
		if !migrated {
			return nil, errx.Conflict("接管应用尚未迁移到平台发布形态，请先完成首次发布")
		}
	}
	return source, nil
}

func verifyDeploymentImageSpec(live map[string]any, spec argocd.ApplicationSpec) error {
	source, err := liveDeploymentSource(live, spec, true)
	if err != nil {
		return err
	}
	wantTag := spec.ImageTag
	if spec.PureGitOps {
		wantTag = ""
	}
	if helmSourceParameter(source, "image.tag") != wantTag ||
		helmSourceParameter(source, argocd.ImagePullSecretParamKeyAt(spec.ImagePullSecretIndex)) != spec.ImagePullSecret {
		return errx.Conflict("ArgoCD 尚未确认本次镜像或拉取凭证配置")
	}
	return nil
}

func helmSourceParameter(source map[string]any, key string) string {
	return argocd.HelmParameterValue(map[string]any{"spec": map[string]any{"source": source}}, key)
}

func (s *DeploymentService) checkTakeoverWorkloadDiff(ctx context.Context, app *model.Application, env *model.Environment, imageTag string) error {
	details, targetImage, err := s.dryRunWorkloadDiff(ctx, app, env, imageTag)
	if err != nil {
		return err
	}
	unexpected := hasUnexpectedWorkloadChange(details, targetImage)
	if len(unexpected) == 0 {
		return nil
	}
	return errx.Conflict("接管应用迁移首次部署会变更工作负载，请核对差异详情后确认执行").WithDetail(WorkloadChangeDetail{
		Type:        "workload_change_requires_confirmation",
		TargetImage: targetImage,
		Diff:        unexpected,
	})
}

// WorkloadChangeDetail 迁移首部署安全校验失败的错误详情（40901 响应 detail 字段）
type WorkloadChangeDetail struct {
	Type        string                `json:"type"`
	TargetImage string                `json:"target_image"`
	Diff        []takeover.DiffDetail `json:"diff"`
}

// dryRunWorkloadDiff 迁移首部署干跑对比：读取最新 values + 模板仓 chart，
// 注入 image.tag 参数渲染目标 Deployment，与集群 live Deployment 逐字段对比。
// 返回差异明细与目标镜像（image.tag 参数注入后的主容器镜像，用于区分
// 用户主动升级与其他工作负载差异）
func (s *DeploymentService) dryRunWorkloadDiff(ctx context.Context, app *model.Application, env *model.Environment, imageTag string) ([]takeover.DiffDetail, string, error) {
	b := app.Takeover
	if s.applicationSvc == nil {
		return nil, "", errx.ServiceUnavailable("GitOps 发布服务未配置")
	}
	bound, c, project, err := s.applicationSvc.valuesTarget(ctx, app.ID)
	if err != nil {
		return nil, "", err
	}
	if bound.Takeover == nil || !bound.Takeover.Equal(*b) {
		return nil, "", errx.Conflict("应用绑定已变化，请重新发起发布")
	}
	f, err := c.GetFile(ctx, project, b.ValuesPath, b.Revision)
	if err != nil {
		return nil, "", valuesGitError(err)
	}
	content, err := f.DecodedContent()
	if err != nil {
		return nil, "", errx.Validation("values 文件无法解码")
	}
	// 镜像结构前置校验：image.tag 参数只能覆盖 repository/tag 分离结构，
	// 整串镜像的定制 chart 需先拆分模板（迁移瞬间不得用默认镜像覆盖）
	_, node, current, err := primaryImageNode(content, app.Name, b.Namespace)
	if err != nil {
		return nil, "", err
	}
	if yamlField(node, "repository") == nil {
		return nil, "", errx.Conflict("values 镜像为整串结构，image.tag 参数无法覆盖；请先将 chart 模板拆分为 image.repository/image.tag 分离结构")
	}
	repo := imageRepository(current)
	if repo == "" || strings.ContainsAny(repo, " \t\n") {
		return nil, "", errx.Conflict("values 镜像地址无效")
	}
	targetImage := repo + ":" + imageTag

	values, err := validateValues(content, app.Name, b.Namespace)
	if err != nil {
		return nil, "", err
	}
	image, _ := values["image"].(map[string]any)
	image["tag"] = imageTag

	// 干跑渲染目标与实际部署对齐：绑定凭证的应用部署时会把平台凭证追加到
	// imagePullSecrets 列表末尾（索引=列表长度），渲染 values 同步追加，避免差异误报
	// B13 读取失败 fail closed：否则干跑会漏注入凭证，与真实部署产生假差异
	envHasPullCredential := false
	if s.applicationSvc != nil {
		cfg, cerr := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
		if cerr != nil {
			return nil, "", errx.InternalDetail("读取目标环境构建配置失败: ", cerr)
		}
		envHasPullCredential = cfg.RegistryCredentialID != ""
	}
	if envHasPullCredential {
		list, _ := values["imagePullSecrets"].([]any)
		values["imagePullSecrets"] = append(list, map[string]any{"name": registryPullSecretName(app.Name)})
	}

	source, err := takeover.NewRemoteChartSource(&gitlabChartFetcher{client: c, projectID: project, branch: b.Revision})
	if err != nil {
		return nil, "", err
	}
	defer source.Close()
	dir, err := source.ChartDir(ctx, strings.TrimPrefix(b.ChartPath, "templates/"))
	if err != nil {
		return nil, "", errx.ServiceUnavailable("无法读取部署模板 Chart，请稍后重试")
	}
	rendered, err := takeover.RenderChart(dir, values, app.Name, b.Namespace)
	if err != nil {
		return nil, "", errx.Validation("目标形态渲染失败，请检查部署模板与 values")
	}
	target, err := takeover.ExtractRenderedDeployment(rendered, app.Name)
	if err != nil {
		return nil, "", err
	}
	// 与 live 同一 typed 表达（Quantity 规范化等），避免字面差异误判
	target, err = takeover.NormalizeDeploymentTyped(target)
	if err != nil {
		return nil, "", err
	}
	liveDep, err := k8s.GetDeployment(ctx, []byte(env.K8sKubeconfig), b.Namespace, app.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// 集群无此工作负载：迁移不会 patch 任何现有资源
			return nil, targetImage, nil
		}
		return nil, "", errx.ServiceUnavailableDetail("无法读取集群工作负载: ", err)
	}
	liveMap, err := takeover.DeploymentToMap(liveDep)
	if err != nil {
		return nil, "", err
	}
	return takeover.ValidateRendering(liveMap, target).Details, targetImage, nil
}

func matchesGitOpsImage(record *model.DeploymentRecord, status *argocd.ApplicationStatus) bool {
	if record.GitOpsImage == "" {
		// 统一后新部署不写 GitOpsImage：与普通应用一致按 summary 匹配
		return false
	}
	for _, image := range status.Images {
		if image == record.GitOpsImage {
			return true
		}
	}
	return false
}

func matchesDeploymentImage(ctx context.Context, record *model.DeploymentRecord, status *argocd.ApplicationStatus, env *model.Environment) (bool, error) {
	if matchesGitOpsImage(record, status) {
		return true, nil
	}
	// A nonempty summary with a different image remains authoritative; never mask it.
	if len(status.Images) > 0 || record.GitOpsImage == "" || record.Application == nil || record.Application.Takeover == nil {
		return false, nil
	}
	b := record.Application.Takeover
	if b.EnvironmentID != record.EnvironmentID || b.ArgoCDApplication != record.ArgoCDApplicationName {
		return false, nil
	}
	return k8s.DeploymentHasImage(ctx, []byte(env.K8sKubeconfig), b.Namespace, record.Application.Name, record.GitOpsImage, status.Health == model.ArgoHealthHealthy && status.Sync == model.ArgoSyncSynced)
}
