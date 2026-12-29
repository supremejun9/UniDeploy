package registry

import (
	"context"
	"errors"
	"fmt"
)

// 镜像仓库凭证类型（与 model.RegistryCredential 对应）
const (
	CredentialTypeHarbor         = "harbor"
	CredentialTypeDockerHub      = "dockerhub"
	CredentialTypeHuaweiCloudSWR = "huaweicloud_swr"
)

// Credential 探针/客户端共用的凭证参数
type CredentialParams struct {
	Type                  string
	RegistryURL           string
	Username              string
	Secret                string
	Region                string
	ProjectID             string
	InsecureSkipTLSVerify bool
}

// ProbeCredential 校验镜像仓库凭证连通性，返回 nil 表示凭证有效
func ProbeCredential(ctx context.Context, cred CredentialParams) error {
	switch cred.Type {
	case CredentialTypeHarbor:
		base, _ := SplitBaseAndPrefix(cred.RegistryURL)
		if base == "" {
			return errors.New("Harbor 凭证需填写仓库地址（如 https://harbor.example.com）")
		}
		// SSRF 防线：release 模式拒绝内网/回环端点
		if err := ValidateEndpointURL(base); err != nil {
			return err
		}
		return NewHarborClientWithTLS(base, cred.Username, cred.Secret, cred.InsecureSkipTLSVerify).Ping(ctx)
	case CredentialTypeDockerHub:
		return NewDockerHubClient(cred.Username, cred.Secret).Ping(ctx)
	case CredentialTypeHuaweiCloudSWR:
		if err := ValidateSWRRegion(cred.Region); err != nil {
			return err
		}
		return NewSWRClient(SWRConfig{
			Region:    cred.Region,
			AccessKey: cred.Username,
			SecretKey: cred.Secret,
			ProjectID: cred.ProjectID,
		}).Ping(ctx)
	default:
		return fmt.Errorf("不支持的凭证类型: %s", cred.Type)
	}
}

// ClientForCredential 按应用关联的凭证构造镜像仓库客户端，返回 (client, repo 前缀, error)
func ClientForCredential(cred CredentialParams) (Client, string, error) {
	base, prefix := SplitBaseAndPrefix(cred.RegistryURL)
	switch cred.Type {
	case CredentialTypeHarbor:
		if base == "" {
			return nil, "", errors.New("harbor 类型必须配置 registry_url")
		}
		if err := ValidateEndpointURL(base); err != nil {
			return nil, "", err
		}
		return NewHarborClientWithTLS(base, cred.Username, cred.Secret, cred.InsecureSkipTLSVerify), prefix, nil
	case CredentialTypeDockerHub:
		return NewDockerHubClient(cred.Username, cred.Secret), prefix, nil
	case CredentialTypeHuaweiCloudSWR:
		if err := ValidateSWRRegion(cred.Region); err != nil {
			return nil, "", err
		}
		return NewSWRClient(SWRConfig{
			Region:    cred.Region,
			AccessKey: cred.Username,
			SecretKey: cred.Secret,
			ProjectID: cred.ProjectID,
		}), prefix, nil
	default:
		return nil, "", fmt.Errorf("不支持的镜像仓库类型: %s", cred.Type)
	}
}

// ListCredentialProjects 拉取凭证对应仓库的项目/组织列表（应用表单项目下拉数据源）：
// Harbor 返回项目名列表，华为云 SWR 返回组织名列表
func ListCredentialProjects(ctx context.Context, cred CredentialParams) ([]string, error) {
	switch cred.Type {
	case CredentialTypeHarbor:
		base, _ := SplitBaseAndPrefix(cred.RegistryURL)
		if base == "" {
			return nil, errors.New("Harbor 凭证需填写仓库地址（如 https://harbor.example.com）")
		}
		if err := ValidateEndpointURL(base); err != nil {
			return nil, err
		}
		return NewHarborClientWithTLS(base, cred.Username, cred.Secret, cred.InsecureSkipTLSVerify).ListProjects(ctx)
	case CredentialTypeHuaweiCloudSWR:
		if err := ValidateSWRRegion(cred.Region); err != nil {
			return nil, err
		}
		return NewSWRClient(SWRConfig{
			Region:    cred.Region,
			AccessKey: cred.Username,
			SecretKey: cred.Secret,
			ProjectID: cred.ProjectID,
		}).ListNamespaces(ctx)
	default:
		return nil, fmt.Errorf("不支持的凭证类型: %s（仅 harbor / huaweicloud_swr 支持项目列表）", cred.Type)
	}
}
