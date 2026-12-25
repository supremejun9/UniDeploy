package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// registryPullSecretPrefix 平台下发的镜像拉取凭证 Secret 名前缀
const registryPullSecretPrefix = "unideploy-regcred-"

// registryPullSecretName 应用在目标命名空间的拉取凭证 Secret 名。
// 应用名即 ArgoCD 应用名前缀（合法 K8s 名称），此处仅防御性归一为 DNS-1123 子域
func registryPullSecretName(appName string) string {
	name := strings.ToLower(strings.TrimSpace(appName))
	var b strings.Builder
	b.WriteString(registryPullSecretPrefix)
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// registryDockerConfigJSON 用平台镜像凭证构造 dockerconfigjson 内容
// （type=kubernetes.io/dockerconfigjson 的 data[".dockerconfigjson"]）
func registryDockerConfigJSON(cred *model.RegistryCredential) ([]byte, error) {
	host := credentialRegistryHost(*cred)
	if host == "" {
		return nil, errx.Validation("镜像凭证缺少可识别的仓库地址，无法下发拉取凭证")
	}
	// SWR host 按 Region 派生：Region 是用户输入，下发前套用既有格式校验，
	// 防止畸形值随 Secret 落到目标集群（部署链路后置校验无法收回已下发内容）
	username, password := cred.Username, cred.Secret
	if cred.Type == model.CredentialTypeHuaweiCloudSWR {
		if err := registry.ValidateSWRRegion(cred.Region); err != nil {
			return nil, errx.Validation("SWR 区域格式非法，请先修正镜像凭证")
		}
		// SWR docker 登录凭证须按官方规则从 AK/SK 派生（裸 AK/SK 会 401）
		username, password = registry.SWRDockerLoginCredential(cred.Region, cred.Username, cred.Secret)
	}
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	return json.Marshal(map[string]any{
		"auths": map[string]any{
			host: map[string]string{
				"username": username,
				"password": password,
				"auth":     auth,
			},
		},
	})
}

// ensureRegistryPullSecret 应用绑定了镜像凭证时，把 dockerconfigjson Secret
// 下发到部署目标命名空间（名 unideploy-regcred-<app>），并返回该 Secret 名供
// ArgoCD Helm 参数 imagePullSecrets[N].name 注入；未绑定凭证返回空串（不渲染参数，
// 读改写时同时完成解绑后的参数清除）。下发失败返回错误阻断部署：
// Secret 缺失时 Pod 必然 ImagePullBackOff，继续同步只会得到一个坏部署
func (s *DeploymentService) ensureRegistryPullSecret(ctx context.Context, app *model.Application, env *model.Environment, namespace string) (string, error) {
	if app == nil || s.applicationSvc == nil || env == nil || env.IsHost() {
		return "", nil
	}
	// 凭证按目标环境的构建配置解析（回退应用级初始值），各环境可用不同镜像仓库
	cfg, err := s.applicationSvc.effectiveBuildConfig(ctx, app, env.ID)
	if err != nil {
		return "", err
	}
	if cfg.RegistryCredentialID == "" {
		return "", nil
	}
	cred, err := s.applicationSvc.FindRegistryCredential(ctx, cfg.RegistryCredentialID)
	if err != nil {
		return "", errx.Validation("应用关联的镜像凭证不可用，无法下发拉取凭证")
	}
	data, err := registryDockerConfigJSON(cred)
	if err != nil {
		return "", errx.ServiceUnavailableDetail("镜像拉取凭证构造失败: ", err)
	}
	name := registryPullSecretName(app.Name)
	if err := k8s.EnsurePullSecretWithOptions(ctx, []byte(env.K8sKubeconfig), namespace, name, data, app.ID, k8s.SecretApplyOptions{
		AllowCreateNamespace: env.AllowCreateNamespace,
	}); err != nil {
		if errors.Is(err, k8s.ErrPullSecretOwnedByOther) {
			return "", errx.Conflict("目标命名空间的同名镜像拉取凭证已归属其他应用，不能下发凭证")
		}
		return "", errx.ServiceUnavailableDetail("镜像拉取凭证下发到目标集群失败: ", err)
	}
	return name, nil
}

// PushPullSecretForAppEnv 对外暴露单（应用×环境）PullSecret 下发能力，供镜像凭证批量重推回执调用。
func (s *DeploymentService) PushPullSecretForAppEnv(ctx context.Context, app *model.Application, env *model.Environment, namespace string) (string, error) {
	return s.ensureRegistryPullSecret(ctx, app, env, namespace)
}

// RefreshRegistryPullSecrets 换绑镜像凭证后刷新该应用各已绑定环境的拉取 Secret：
// 优先遍历 application_gitops_bindings（并合并历史部署记录命名空间兜底），
// 按环境 AllowCreateNamespace 选项通过 EnsurePullSecretWithOptions 下发。
func (s *DeploymentService) RefreshRegistryPullSecrets(ctx context.Context, app *model.Application) {
	if s.applicationSvc == nil || app == nil {
		return
	}
	namespaces := map[string]string{}
	if s.applicationSvc.gitopsBindings != nil {
		rows, err := s.applicationSvc.gitopsBindings.ListByApp(ctx, app.ID)
		if err != nil {
			logger.L.Warn("查询应用 GitOps 环境绑定失败，回退历史部署环境刷新拉取凭证", zap.String("application", app.ID), zap.Error(err))
		} else {
			for i := range rows {
				ns := strings.TrimSpace(rows[i].Namespace)
				if ns == "" {
					ns = app.Name
				}
				if rows[i].EnvironmentID != "" {
					namespaces[rows[i].EnvironmentID] = ns
				}
			}
		}
	}
	if s.deploys != nil {
		if hist, err := s.deploys.LatestNamespaceByApplication(ctx, app.ID); err == nil {
			for envID, ns := range hist {
				if _, exists := namespaces[envID]; !exists {
					namespaces[envID] = ns
				}
			}
		}
	}
	for envID, namespace := range namespaces {
		cfg, err := s.applicationSvc.effectiveBuildConfig(ctx, app, envID)
		if err != nil {
			logger.L.Warn("解析环境构建配置失败，跳过拉取凭证刷新", zap.String("env", envID), zap.Error(err))
			continue
		}
		if cfg.RegistryCredentialID == "" {
			continue
		}
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil || env == nil || env.IsHost() {
			logger.L.Warn("加载环境失败或非 K8s 环境，跳过拉取凭证刷新", zap.String("env", envID), zap.Error(err))
			continue
		}
		if strings.TrimSpace(namespace) == "" {
			namespace = app.Name
			if b, berr := s.applicationSvc.GitOpsBindingForEnv(ctx, app, envID); berr == nil && b != nil && b.Namespace != "" {
				namespace = b.Namespace
			}
		}
		if _, err := s.ensureRegistryPullSecret(ctx, app, env, namespace); err != nil {
			logger.L.Warn("刷新环境拉取凭证失败",
				zap.String("application", app.ID), zap.String("env", env.Name), zap.Error(err))
		}
	}
}
