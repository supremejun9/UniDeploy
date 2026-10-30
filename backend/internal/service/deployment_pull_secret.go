package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	if cred.Type == model.CredentialTypeHuaweiCloudSWR {
		if err := registry.ValidateSWRRegion(cred.Region); err != nil {
			return nil, errx.Validation("SWR 区域格式非法，请先修正镜像凭证")
		}
	}
	auth := base64.StdEncoding.EncodeToString([]byte(cred.Username + ":" + cred.Secret))
	return json.Marshal(map[string]any{
		"auths": map[string]any{
			host: map[string]string{
				"username": cred.Username,
				"password": cred.Secret,
				"auth":     auth,
			},
		},
	})
}

// ensureRegistryPullSecret 应用绑定了镜像凭证时，把 dockerconfigjson Secret
// 下发到部署目标命名空间（名 unideploy-regcred-<app>），并返回该 Secret 名供
// ArgoCD Helm 参数 imagePullSecrets[0].name 注入；未绑定凭证返回空串（不渲染参数，
// 全量 PUT 语义同时完成解绑后的参数清除）。下发失败返回错误阻断部署：
// Secret 缺失时 Pod 必然 ImagePullBackOff，继续同步只会得到一个坏部署
func (s *DeploymentService) ensureRegistryPullSecret(ctx context.Context, app *model.Application, env *model.Environment, namespace string) (string, error) {
	if app == nil || app.RegistryCredentialID == "" || s.applicationSvc == nil {
		return "", nil
	}
	cred, err := s.applicationSvc.FindRegistryCredential(ctx, app.RegistryCredentialID)
	if err != nil {
		return "", errx.Validation("应用关联的镜像凭证不可用，无法下发拉取凭证")
	}
	data, err := registryDockerConfigJSON(cred)
	if err != nil {
		return "", errx.ServiceUnavailableDetail("镜像拉取凭证构造失败: ", err)
	}
	name := registryPullSecretName(app.Name)
	if err := k8s.EnsureDockerConfigSecret(ctx, []byte(env.K8sKubeconfig), namespace, name, data); err != nil {
		return "", errx.ServiceUnavailableDetail("镜像拉取凭证下发到目标集群失败: ", err)
	}
	return name, nil
}

// RefreshRegistryPullSecrets 换绑镜像凭证后刷新该应用各环境的拉取 Secret：
// 遍历有部署记录的活跃环境，按该环境最近一次部署的命名空间重新下发。
// 尽力而为：环境不可读或下发失败仅告警，不阻断换绑保存（未刷新的环境
// 随下次部署经 ensureRegistryPullSecret 收敛）
func (s *DeploymentService) RefreshRegistryPullSecrets(ctx context.Context, app *model.Application) {
	if s.applicationSvc == nil || app == nil || app.RegistryCredentialID == "" {
		return
	}
	namespaces, err := s.deploys.LatestNamespaceByApplication(ctx, app.ID)
	if err != nil {
		logger.L.Warn("查询应用部署环境失败，跳过拉取凭证刷新", zap.String("application", app.ID), zap.Error(err))
		return
	}
	for envID, namespace := range namespaces {
		env, err := s.envs.FindByID(ctx, envID)
		if err != nil {
			logger.L.Warn("加载环境失败，跳过拉取凭证刷新", zap.String("env", envID), zap.Error(err))
			continue
		}
		if strings.TrimSpace(namespace) == "" {
			namespace = app.DeploymentNamespace()
		}
		if _, err := s.ensureRegistryPullSecret(ctx, app, env, namespace); err != nil {
			logger.L.Warn("刷新环境拉取凭证失败",
				zap.String("application", app.ID), zap.String("env", env.Name), zap.Error(err))
		}
	}
}
