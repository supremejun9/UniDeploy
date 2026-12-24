package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/sshclient"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh"
)

type DeployHostService struct {
	hosts *repository.DeployHostRepository
	envs  *repository.EnvironmentRepository
}

func NewDeployHostService(hosts *repository.DeployHostRepository, envs *repository.EnvironmentRepository) *DeployHostService {
	return &DeployHostService{hosts: hosts, envs: envs}
}

type SaveDeployHostInput struct {
	Name       string
	Host       string
	Port       int
	Username   string
	AuthType   string
	Password   string
	PrivateKey string
	KnownHosts string
	Tags       []string
	Remarks    string
}

type UpdateDeployHostInput struct {
	Name       *string
	Host       *string
	Port       *int
	Username   *string
	AuthType   *string
	Password   *string
	PrivateKey *string
	KnownHosts *string
	Tags       *[]string
	Remarks    *string
}

// DeployHostOption 研发消费侧轻量脱敏选项（不含密码/私钥）
type DeployHostOption struct {
	ID                   string     `json:"id"`
	Name                 string     `json:"name"`
	Host                 string     `json:"host"`
	Port                 int        `json:"port"`
	Username             string     `json:"username"`
	Tags                 []string   `json:"tags"`
	Remarks              string     `json:"remarks,omitempty"`
	LastConnectionStatus string     `json:"last_connection_status"`
	LastConnectionAt     *time.Time `json:"last_connection_at,omitempty"`
}

// DeployHostTestResult 主机连通性探测结果
type DeployHostTestResult struct {
	OK                 bool   `json:"ok"`
	Message            string `json:"message"`
	DockerVersion      string `json:"docker_version,omitempty"`
	HostKeyLine        string `json:"host_key_line,omitempty"`
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
}

func (s *DeployHostService) List(ctx context.Context) ([]model.DeployHost, error) {
	return s.hosts.List(ctx)
}

// ListOptions 返回脱敏后的主机选项；传入 envID 且对应环境为 host 型时，按环境的 host_tags 自动过滤安全范围
func (s *DeployHostService) ListOptions(ctx context.Context, envID string) ([]DeployHostOption, error) {
	hosts, err := s.hosts.ListSummary(ctx)
	if err != nil {
		return nil, err
	}
	var allowedTags []string
	if id := strings.TrimSpace(envID); id != "" && s.envs != nil {
		if _, parseErr := uuid.Parse(id); parseErr != nil {
			return nil, errx.Validation("环境 ID 无效")
		}
		env, envErr := s.envs.FindByID(ctx, id)
		if envErr != nil {
			if errors.Is(envErr, model.ErrEnvironmentNotFound) {
				return nil, errx.NotFound("环境不存在")
			}
			return nil, envErr
		}
		if env.IsHost() {
			allowedTags = env.HostTags
		}
	}
	out := make([]DeployHostOption, 0, len(hosts))
	for _, h := range hosts {
		if !h.MatchesEnvTags(allowedTags) {
			continue
		}
		tags := []string(h.Tags)
		if tags == nil {
			tags = []string{}
		}
		out = append(out, DeployHostOption{
			ID:                   h.ID,
			Name:                 h.Name,
			Host:                 h.Host,
			Port:                 h.Port,
			Username:             h.Username,
			Tags:                 tags,
			Remarks:              h.Remarks,
			LastConnectionStatus: h.LastConnectionStatus,
			LastConnectionAt:     h.LastConnectionAt,
		})
	}
	return out, nil
}

func (s *DeployHostService) Create(ctx context.Context, in SaveDeployHostInput, createdBy string) (*model.DeployHost, error) {
	if !crypto.Enabled() {
		return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法保存主机 SSH 凭证")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("主机名称不能为空")
	}
	if len(name) > 128 {
		return nil, errx.Validation("主机名称不能超过 128 个字符")
	}
	host := strings.TrimSpace(in.Host)
	if err := sshclient.ValidateHost(host); err != nil {
		return nil, errx.Validation(err.Error())
	}
	port := in.Port
	if port == 0 {
		port = sshclient.DefaultPort
	}
	if err := sshclient.ValidatePort(port); err != nil {
		return nil, errx.Validation(err.Error())
	}
	username := strings.TrimSpace(in.Username)
	if err := sshclient.ValidateUsername(username); err != nil {
		return nil, errx.Validation(err.Error())
	}
	authType := strings.TrimSpace(in.AuthType)
	if authType == "" {
		authType = model.SSHAuthTypePassword
	}
	if !model.IsValidSSHAuthType(authType) {
		return nil, errx.Validation("认证方式仅支持 password 或 private_key")
	}
	var password, privateKey string
	switch authType {
	case model.SSHAuthTypePassword:
		if in.Password == "" {
			return nil, errx.Validation("密码认证模式下密码不能为空")
		}
		password = in.Password
	case model.SSHAuthTypePrivateKey:
		if strings.TrimSpace(in.PrivateKey) == "" {
			return nil, errx.Validation("私钥认证模式下私钥不能为空")
		}
		if _, err := ssh.ParsePrivateKey([]byte(in.PrivateKey)); err != nil {
			return nil, errx.Validation("SSH 私钥格式非法: " + err.Error())
		}
		privateKey = in.PrivateKey
	}
	exists, err := s.hosts.ExistsByName(ctx, name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("部署主机名称已存在: " + name)
	}
	knownHosts := strings.TrimSpace(in.KnownHosts)
	if err := sshclient.ValidateKnownHosts(knownHosts); err != nil {
		return nil, errx.Validation("known_hosts 格式非法: " + err.Error())
	}
	entity := &model.DeployHost{
		Name:       name,
		Host:       host,
		Port:       port,
		Username:   username,
		AuthType:   authType,
		Password:   password,
		PrivateKey: privateKey,
		KnownHosts: knownHosts,
		Tags:       cleanHostTags(in.Tags),
		Remarks:    strings.TrimSpace(in.Remarks),
		CreatedBy:  createdBy,
	}
	if err := s.hosts.Create(ctx, entity); err != nil {
		return nil, err
	}
	entity.SyncSecretFlags()
	return entity, nil
}

func (s *DeployHostService) Update(ctx context.Context, id string, in UpdateDeployHostInput) (*model.DeployHost, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("部署主机不存在")
	}
	entity, err := s.hosts.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeployHostNotFound) {
			return nil, errx.NotFound("部署主机不存在")
		}
		return nil, err
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("主机名称不能为空")
		}
		if len(name) > 128 {
			return nil, errx.Validation("主机名称不能超过 128 个字符")
		}
		if name != entity.Name {
			exists, eerr := s.hosts.ExistsByName(ctx, name, id)
			if eerr != nil {
				return nil, eerr
			}
			if exists {
				return nil, errx.Conflict("部署主机名称已存在: " + name)
			}
		}
		entity.Name = name
	}
	if in.Host != nil {
		host := strings.TrimSpace(*in.Host)
		if err := sshclient.ValidateHost(host); err != nil {
			return nil, errx.Validation(err.Error())
		}
		entity.Host = host
	}
	if in.Port != nil {
		if err := sshclient.ValidatePort(*in.Port); err != nil {
			return nil, errx.Validation(err.Error())
		}
		entity.Port = *in.Port
	}
	if in.Username != nil {
		user := strings.TrimSpace(*in.Username)
		if err := sshclient.ValidateUsername(user); err != nil {
			return nil, errx.Validation(err.Error())
		}
		entity.Username = user
	}
	if in.AuthType != nil {
		at := strings.TrimSpace(*in.AuthType)
		if !model.IsValidSSHAuthType(at) {
			return nil, errx.Validation("认证方式仅支持 password 或 private_key")
		}
		entity.AuthType = at
	}
	if in.Password != nil && *in.Password != "" {
		if !crypto.Enabled() {
			return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法保存主机 SSH 凭证")
		}
		entity.Password = *in.Password
	}
	if in.PrivateKey != nil && strings.TrimSpace(*in.PrivateKey) != "" {
		if !crypto.Enabled() {
			return nil, errx.ServiceUnavailable("未配置 SECRET_ENCRYPT_KEY，无法保存主机 SSH 凭证")
		}
		if _, perr := ssh.ParsePrivateKey([]byte(*in.PrivateKey)); perr != nil {
			return nil, errx.Validation("SSH 私钥格式非法: " + perr.Error())
		}
		entity.PrivateKey = *in.PrivateKey
	}
	// 切换认证方式后确认对应凭证已存在，并清空不再使用的旧凭证避免密文滞留
	if entity.AuthType == model.SSHAuthTypePassword {
		if entity.Password == "" {
			return nil, errx.Validation("切换为密码认证时必须填写密码")
		}
		entity.PrivateKey = ""
	}
	if entity.AuthType == model.SSHAuthTypePrivateKey {
		if strings.TrimSpace(entity.PrivateKey) == "" {
			return nil, errx.Validation("切换为私钥认证时必须填写私钥")
		}
		entity.Password = ""
	}
	if in.KnownHosts != nil {
		knownHosts := strings.TrimSpace(*in.KnownHosts)
		if err := sshclient.ValidateKnownHosts(knownHosts); err != nil {
			return nil, errx.Validation("known_hosts 格式非法: " + err.Error())
		}
		entity.KnownHosts = knownHosts
	}
	if in.Tags != nil {
		entity.Tags = cleanHostTags(*in.Tags)
	}
	if in.Remarks != nil {
		entity.Remarks = strings.TrimSpace(*in.Remarks)
	}
	if err := s.hosts.Update(ctx, entity); err != nil {
		return nil, err
	}
	entity.SyncSecretFlags()
	return entity, nil
}

func (s *DeployHostService) Delete(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return errx.NotFound("部署主机不存在")
	}
	refCount, err := s.hosts.CountReferencingNodes(ctx, id)
	if err != nil {
		return err
	}
	if refCount > 0 {
		return errx.Conflict(fmt.Sprintf("该主机仍被 %d 个流水线 SSH 部署节点引用，请先解绑后再删除", refCount))
	}
	if err := s.hosts.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrDeployHostNotFound) {
			return errx.NotFound("部署主机不存在")
		}
		return err
	}
	return nil
}

// deployHostSSHConfig 将部署主机实体转换为 sshclient.Config，统一凭证与超时装配。
func deployHostSSHConfig(h *model.DeployHost, requireKnownHosts bool, timeout time.Duration) sshclient.Config {
	return sshclient.Config{
		Host:              h.Host,
		Port:              h.Port,
		Username:          h.Username,
		AuthType:          h.AuthType,
		Password:          h.Password,
		PrivateKey:        h.PrivateKey,
		KnownHosts:        h.KnownHosts,
		ConnectTimeout:    timeout,
		RequireKnownHosts: requireKnownHosts,
	}
}

func (s *DeployHostService) TestConnection(ctx context.Context, id string) (*DeployHostTestResult, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("部署主机不存在")
	}
	host, err := s.hosts.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrDeployHostNotFound) {
			return nil, errx.NotFound("部署主机不存在")
		}
		return nil, err
	}
	probeRes, probeErr := sshclient.ProbeWithHostKey(ctx, deployHostSSHConfig(host, false, 0))
	now := time.Now()
	if probeErr != nil {
		if uerr := s.hosts.UpdateConnectionStatus(ctx, host.ID, "unhealthy", &now); uerr != nil {
			logger.L.Warn("回写部署主机连通性状态失败", zap.String("host_id", host.ID), zap.Error(uerr))
		}
		return &DeployHostTestResult{
			OK:      false,
			Message: probeErr.Error(),
		}, nil
	}
	if uerr := s.hosts.UpdateConnectionStatus(ctx, host.ID, "healthy", &now); uerr != nil {
		logger.L.Warn("回写部署主机连通性状态失败", zap.String("host_id", host.ID), zap.Error(uerr))
	}
	dockerVer := probeRes.DockerVersion
	msg := "SSH 连接成功"
	if dockerVer != "" {
		msg = fmt.Sprintf("SSH 连接成功（Docker %s）", dockerVer)
	} else {
		msg = "SSH 连接成功（未检测到运行中的 Docker 守护进程）"
	}
	return &DeployHostTestResult{
		OK:                 true,
		Message:            msg,
		DockerVersion:      dockerVer,
		HostKeyLine:        probeRes.HostKeyLine,
		HostKeyFingerprint: probeRes.HostKeyFingerprint,
	}, nil
}

// cleanHostTags 清理主机标签：去首尾空白、去重、保序、限长度
func cleanHostTags(tags []string) model.StringList {
	seen := make(map[string]struct{}, len(tags))
	out := make(model.StringList, 0, len(tags))
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if len(t) > 64 {
			t = t[:64]
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}
