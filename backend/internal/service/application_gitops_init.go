package service

import (
	"context"
	"errors"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// GreenfieldOptions 新建应用 / 无存量环境接入时初始化 envs/<env>/<app>/ 的选项。
type GreenfieldOptions struct {
	Namespace       string
	WorkloadName    string
	TargetContainer string
	Replicas        int32
	CPURequest      string
	MemoryRequest   string
	CPULimit        string
	MemoryLimit     string
	ServicePort     int32
	CreateService   bool
	IngressHost     string
	IngressClass    string
	// CloneFromEnvID 非空时从该环境已有清单克隆骨架（CloneEnvManifests）
	CloneFromEnvID string
}

// initializeGitOpsTx 新建应用初始化目标环境 Kustomize 目录，并在同一创建事务内登记绑定行
// （事务失败时绑定行随主记录回滚；Git 目录保留可被同名重建复用）。
func (s *ApplicationService) initializeGitOpsTx(ctx context.Context, tx *gorm.DB, app *model.Application, env *model.Environment, opts GreenfieldOptions) error {
	if env == nil {
		return nil
	}
	row, err := s.initializeEnvGitOps(ctx, app, env, opts, app.CreatedBy)
	if err != nil {
		return err
	}
	row.ApplicationID = app.ID
	if s.gitopsBindings == nil {
		return nil
	}
	if err := s.ensureBindingUnique(ctx, env, row); err != nil {
		return err
	}
	if tx != nil {
		return s.gitopsBindings.UpsertTx(ctx, tx, row)
	}
	return s.gitopsBindings.Save(ctx, row)
}

// defaultImageRepository 由构建配置推导应用默认镜像仓库地址（不含 tag）。
func defaultImageRepository(app *model.Application, registryType, imageURL string) (string, error) {
	imageRepo := app.Name
	if imageURL == "" {
		return imageRepo, nil
	}
	raw := imageURL
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errx.Validation("镜像仓库地址无效")
	}
	prefix := strings.Trim(parsed.Path, "/")
	if registryType == "dockerhub" {
		return registry.JoinRepo(prefix, app.Name), nil
	}
	return parsed.Host + "/" + registry.JoinRepo(prefix, app.Name), nil
}

// envInitialImage 解析目标环境构建配置推导的初始镜像（latest 占位，首次部署写入真实 tag）与拉取 Secret 名。
func (s *ApplicationService) envInitialImage(ctx context.Context, app *model.Application, env *model.Environment) (string, string, error) {
	cfg, err := s.effectiveBuildConfig(ctx, app, env.ID)
	if err != nil {
		return "", "", err
	}
	imageURL := cfg.RegistryURL
	regType := cfg.RegistryType
	credID := cfg.RegistryCredentialID
	proj := strings.Trim(cfg.RegistryProject, "/")

	// 若目标环境配置了专属默认镜像凭证且应用尚未针对该环境单独覆盖 build_config，
	// 优先使用目标环境的默认镜像仓（如 UAT 用 Harbor、Prod 用华为云 SWR/生产仓）。
	hasEnvOverride := false
	if s.buildConfigs != nil && env != nil {
		if existingCfg, berr := s.buildConfigs.Find(ctx, app.ID, env.ID); berr == nil && existingCfg != nil {
			hasEnvOverride = true
		}
	}
	if !hasEnvOverride && env != nil && strings.TrimSpace(env.DefaultRegistryCredentialID) != "" {
		credID = strings.TrimSpace(env.DefaultRegistryCredentialID)
		if p := strings.Trim(env.DefaultRegistryProject, "/"); p != "" {
			proj = p
		}
		imageURL = ""
	}
	if credID == "" && env != nil {
		credID = strings.TrimSpace(env.DefaultRegistryCredentialID)
	}
	if imageURL == "" && credID != "" && s.creds != nil {
		cred, err := s.creds.FindByID(ctx, credID)
		if err != nil {
			return "", "", err
		}
		regType = cred.Type
		imageURL = buildRegistryURLFromCredential(cred, proj)
	}
	repo, err := defaultImageRepository(app, regType, imageURL)
	if err != nil {
		return "", "", err
	}
	pullSecret := ""
	if credID != "" {
		pullSecret = registryPullSecretName(app.Name)
	}
	return repo + ":latest", pullSecret, nil
}

func buildRegistryURLFromCredential(cred *model.RegistryCredential, project string) string {
	if cred == nil {
		return ""
	}
	proj := strings.Trim(project, "/")
	if cred.Type == model.CredentialTypeHuaweiCloudSWR && strings.TrimSpace(cred.Region) != "" {
		base := "swr." + strings.TrimSpace(cred.Region) + ".myhuaweicloud.com"
		if proj != "" {
			return base + "/" + proj
		}
		return base
	}
	base := strings.TrimRight(strings.TrimSpace(cred.RegistryURL), "/")
	if base == "" {
		return proj
	}
	if proj != "" && !strings.HasSuffix(base, "/"+proj) {
		return base + "/" + proj
	}
	return base
}

// initializeEnvGitOps 在环境 GitOps 配置仓初始化 envs/<env>/<app>/（新建 BuildGreenfieldManifests，
// 或 clone_from_env_id 克隆已有环境骨架）；目录已存在且可渲染时复用不覆盖。返回待登记的绑定行。
func (s *ApplicationService) initializeEnvGitOps(ctx context.Context, app *model.Application, env *model.Environment, opts GreenfieldOptions, operator string) (*model.ApplicationGitOpsBinding, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	namespace := strings.TrimSpace(opts.Namespace)
	if namespace == "" {
		namespace = app.Name
	}
	workload := strings.TrimSpace(opts.WorkloadName)
	if workload == "" {
		workload = app.Name
	}
	container := strings.TrimSpace(opts.TargetContainer)
	if container == "" {
		container = workload
	}
	repo, branch, err := resolveGitOpsRepoForEnv(ctx, s.gitlabs, env)
	if err != nil {
		return nil, errx.Conflict(err.Error())
	}
	project, err := gitlab.ParseProjectID(repo.URL)
	if err != nil {
		return nil, errx.Validation("GitOps 配置仓地址无效")
	}
	client := gitlab.NewClient(repo.URL, repo.Token, gitlab.WithRetries(1))
	dir := kustomize.EnvAppDir(env.Name, app.Name)
	header := buildEnvHeaderMeta(env, namespace, app.Name, model.WorkloadKindDeployment, workload)
	image, pullSecret, err := s.envInitialImage(ctx, app, env)
	if err != nil {
		return nil, err
	}
	var files map[string]string
	if strings.TrimSpace(opts.CloneFromEnvID) != "" {
		files, err = s.cloneEnvFiles(ctx, app, strings.TrimSpace(opts.CloneFromEnvID), env, header, workload, container, image, pullSecret)
		if err != nil {
			return nil, err
		}
	} else {
		replicas := opts.Replicas
		if replicas <= 0 {
			replicas = int32(app.DefaultReplicas)
		}
		if replicas <= 0 {
			replicas = 1
		}
		cpuLimit, memLimit := strings.TrimSpace(opts.CPULimit), strings.TrimSpace(opts.MemoryLimit)
		if cpuLimit == "" {
			cpuLimit = strings.TrimSpace(app.CPULimit)
		}
		if memLimit == "" {
			memLimit = strings.TrimSpace(app.MemoryLimit)
		}
		for _, v := range []string{opts.CPURequest, opts.MemoryRequest, cpuLimit, memLimit} {
			if strings.TrimSpace(v) != "" {
				if err := validateResourceLimit(strings.TrimSpace(v)); err != nil {
					return nil, err
				}
			}
		}
		if err := validateRequestLimitPair("CPU", strings.TrimSpace(opts.CPURequest), cpuLimit); err != nil {
			return nil, err
		}
		if err := validateRequestLimitPair("内存", strings.TrimSpace(opts.MemoryRequest), memLimit); err != nil {
			return nil, err
		}
		if opts.ServicePort < 0 || opts.ServicePort > 65535 {
			return nil, errx.Validation("service_port 必须在 1-65535 之间")
		}
		ingressHost := strings.TrimSpace(opts.IngressHost)
		if ingressHost != "" && opts.ServicePort <= 0 {
			return nil, errx.Validation("配置 ingress_host 时必须指定大于 0 的 service_port")
		}
		createSvc := (opts.CreateService || ingressHost != "") && opts.ServicePort > 0
		files, _, err = kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
			Header: header, WorkloadName: workload, TargetContainer: container, InitialImage: image,
			Replicas: replicas, PullSecretName: pullSecret,
			CPURequest: strings.TrimSpace(opts.CPURequest), MemoryRequest: strings.TrimSpace(opts.MemoryRequest),
			CPULimit: cpuLimit, MemoryLimit: memLimit,
			ServicePort: opts.ServicePort, CreateService: createSvc,
			IngressHost: ingressHost, IngressClass: strings.TrimSpace(opts.IngressClass),
		})
		if err != nil {
			return nil, errx.Validation("生成 Kustomize 清单失败: " + err.Error())
		}
	}
	if _, err := renderGate(files); err != nil {
		return nil, err
	}
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, gitopsLockTarget(repo.URL, branch))
	if err != nil {
		return nil, err
	}
	defer release()
	opCtx, cancelOp := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancelOp()
	if _, err := client.GetBranch(opCtx, project, branch); err != nil {
		return nil, valuesGitError(err)
	}
	existing, rerr := readEnvAppDir(opCtx, client, project, dir, branch)
	switch {
	case rerr == nil:
		// 目录已存在（同名重建或网络超时后的重试）：可渲染则复用，绝不覆盖
		if _, err := kustomize.RenderInMemory(existing.files, true); err != nil {
			return nil, errx.Conflict("GitOps 仓库已存在 " + dir + " 但无法渲染，请核对后重试；未覆盖原文件")
		}
	case errors.Is(rerr, gitlab.ErrNotFound):
		actions := make([]gitlab.CommitAction, 0, len(files))
		for name, content := range files {
			actions = append(actions, gitlab.CommitAction{Action: "create", FilePath: path.Join(dir, name), Content: content})
		}
		msg := kustomize.FormatCommitMessage("init", env.Name, app.Name, "initialize kustomize manifests", operator)
		if _, err := client.CommitFiles(opCtx, project, branch, msg, actions); err != nil {
			// 请求可能在传输超时前已成功：重读确认，绝不覆盖或删除重试
			if again, readErr := readEnvAppDir(opCtx, client, project, dir, branch); readErr != nil || again == nil {
				return nil, valuesGitError(err)
			}
		}
	default:
		return nil, valuesGitError(rerr)
	}
	return &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: env.ID, Namespace: namespace,
		RepoURL: repo.URL, Revision: branch, KustomizePath: dir,
		WorkloadKind: model.WorkloadKindDeployment, WorkloadName: workload, TargetContainer: container,
		Origin: model.GitOpsOriginCreated, AutoSync: true, SelfHeal: true,
		ArgoCDApplication: kustomize.ArgoCDApplicationName(app.Name, env.Name), Project: env.EffectiveArgoCDProject(),
		IgnoreFields: model.StringList{},
	}, nil
}

// cloneEnvFiles 读取源环境绑定目录并克隆为目标环境骨架（替换 Namespace/Workload/横幅/目标环境镜像仓库，剥离 restartedAt）。
func (s *ApplicationService) cloneEnvFiles(ctx context.Context, app *model.Application, sourceEnvID string, target *model.Environment, header kustomize.HeaderMeta, workload, container, targetImage, pullSecret string) (map[string]string, error) {
	if sourceEnvID == target.ID {
		return nil, errx.Validation("clone_from_env_id 不能是目标环境本身")
	}
	// BindEnvironment 已持有当前应用的 claimApplicationWrite 锁，克隆读源环境须跳过同应用外部写租约自拦截
	src, err := s.resolveEnvAppTargetWithOpts(ctx, app.ID, sourceEnvID, true)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, src.client, src.project, src.dir, src.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	files, _, err := kustomize.CloneEnvManifests(snap.files, kustomize.CloneEnvInput{
		Header: header, TargetWorkloadName: workload, TargetContainer: container,
		TargetImage: targetImage, PullSecretName: pullSecret, HPAManaged: src.binding.HPAManaged,
	})
	if err != nil {
		return nil, errx.Validation("克隆环境清单失败: " + err.Error())
	}
	return files, nil
}
