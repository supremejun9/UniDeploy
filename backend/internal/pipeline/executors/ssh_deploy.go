package executors

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/sshclient"
)

// SSH 部署节点的连接与执行参数：ConnectTimeout 限制 TCP 握手，ServerAlive
// 探活防认证后挂死（2min 内判死），Job 级 ActiveDeadlineSeconds 兜底
const (
	defaultSSHPort        = 22
	sshConnectTimeoutSecs = 15
	sshKeepAliveSecs      = 30
	sshKeepAliveMax       = 4
	sshJobDeadline        = int64(1800) // 与 shell/native 构建 Job 超时对齐（30min）
	sshSecretSuffix       = "ssh"
	sshContainerName      = shellContainerName // 单容器 main：日志 WS 按该名跟读

	SSHDeployModeDockerRun     = "docker_run"
	SSHDeployModeDockerCompose = "docker_compose"

	SSHTransportDirect = "direct"
	SSHTransportJob    = "job"

	SSHComposeSourceInline     = "inline"
	SSHComposeSourceRemotePath = "remote_path"
)

// sshOptions ssh 客户端公共选项（默认指纹未登记模式）：跳过主机指纹确认、
// 已知主机写 /dev/null、连接与探活超时
var sshOptions = fmt.Sprintf(
	"-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=%d -o ServerAliveInterval=%d -o ServerAliveCountMax=%d",
	sshConnectTimeoutSecs, sshKeepAliveSecs, sshKeepAliveMax)

// sshOptionsHostKeyPinned known_hosts 预登记模式：严格指纹校验（不匹配即失败），
// 已知主机文件指向 Secret 挂载路径；不再跳过确认、不再写 /dev/null
var sshOptionsHostKeyPinned = fmt.Sprintf(
	"-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/root/.ssh/known_hosts -o ConnectTimeout=%d -o ServerAliveInterval=%d -o ServerAliveCountMax=%d",
	sshConnectTimeoutSecs, sshKeepAliveSecs, sshKeepAliveMax)

// 配置白名单：目标机地址、用户名、容器名、镜像引用、卷/环境变量/网络/compose 项目名全部限定安全字符集，
// 从源头杜绝这些值进入 shell（本地脚本与远端命令各一层单引号包裹兜底）
var (
	sshHostPattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`) // 域名/IPv4
	sshUserPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	containerNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	imageRefChars    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$`)
	portSegRe        = regexp.MustCompile(`^([0-9]{1,5})(:[0-9]{1,5})?(/[a-z]+)?$`)
	envKeyRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	dockerNetworkRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	composeProjectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	composeServiceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	safePathRe       = regexp.MustCompile(`^/[A-Za-z0-9._/@+-]+(/[A-Za-z0-9._/@+-]+)*$`)
	volumeMountRe    = regexp.MustCompile(`^[A-Za-z0-9._/@+-]+:[A-Za-z0-9._/@+-]+(:(ro|rw|z|Z))?$`)
)

// RegistryAuthInfo 私有镜像仓库登录凭证（供目标机拉取私有镜像时临时 docker login）
type RegistryAuthInfo struct {
	RegistryHost string
	Username     string
	Password     string
}

// RegistryLookupFunc 按 (applicationID, environmentID) 解析该应用生效的镜像仓库凭证
type RegistryLookupFunc func(ctx context.Context, appID, envID string) (*RegistryAuthInfo, error)

// SSHDeployExecutor SSH 主机部署节点：
// 支持两种目标来源（全局部署主机 host_ids 引用 / 存量手填单主机）、
// 两种执行通道（direct 后端进程 SSH 直连[默认] / job K8s 集群 alpine 跳板 Job）、
// 两种部署模式（docker_run 单容器增强表单 / docker_compose 多容器编排），
// 自动为私有镜像仓库注入临时 docker login 并于退出前 trap logout 清理。
type SSHDeployExecutor struct {
	client         *native.Client
	image          string
	hosts          *repository.DeployHostRepository
	envs           *repository.EnvironmentRepository
	registryLookup RegistryLookupFunc
	// directExec 可在测试中替换真实 SSH 执行（nil 时调用 sshclient.Exec）
	directExec func(ctx context.Context, cfg sshclient.Config, command string, onLine func(string)) error
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*SSHDeployExecutor)(nil)

func NewSSHDeployExecutor(client *native.Client, image string) *SSHDeployExecutor {
	return &SSHDeployExecutor{client: client, image: image}
}

func (e *SSHDeployExecutor) SetDeployHosts(hosts *repository.DeployHostRepository) {
	e.hosts = hosts
}

func (e *SSHDeployExecutor) SetEnvironments(envs *repository.EnvironmentRepository) {
	e.envs = envs
}

func (e *SSHDeployExecutor) SetRegistryLookup(fn RegistryLookupFunc) {
	e.registryLookup = fn
}

func (e *SSHDeployExecutor) Type() string { return "ssh_deploy" }

// CancelExternal 恢复重放路径回收孤儿 SSH 部署 Job（统一 Cancel 接口）。
// direct 模式无外部 K8s Job（externalRef 为空或带 direct: 前缀），跳过 Job 回收。
func (e *SSHDeployExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	if e.client == nil || externalRef == "" || strings.HasPrefix(externalRef, "direct:") {
		return
	}
	deleteJobOnCancel(ctx, e.client, externalRef, tc, "SSH 部署")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := e.client.DeleteJobSecrets(sctx, externalRef, sshSecretSuffix); err != nil {
		tc.WriteLog("回收 SSH 凭证 Secret 失败: " + err.Error())
	}
}

type sshTargetHost struct {
	name       string
	host       string
	port       int
	username   string
	authType   string
	password   string
	privateKey string
	knownHosts string
}

// sshConfig 校验后的节点配置
type sshConfig struct {
	host           string
	port           int
	username       string
	authType       string // password | private_key
	password       string
	privateKey     string
	knownHosts     string
	hostIDs        []string
	transport      string // direct | job
	deployMode     string // docker_run | docker_compose
	image          string
	containerName  string
	ports          []string
	restartPolicy  string
	envVars        []string // KEY=VALUE
	volumes        []string // /host:/container[:ro|rw]
	network        string
	composeSource  string // inline | remote_path
	composeContent string
	composePath    string
	projectName    string
	serviceName    string
	registryAuth   *RegistryAuthInfo
	appID          string
	envID          string
	isProduction   bool
}

func (e *SSHDeployExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	cfg, targets, err := e.resolveExecution(ctx, tc)
	if err != nil {
		return err
	}

	// 可选解析私有镜像仓库凭证（仅在镜像 host 匹配时注入临时 docker login）
	if e.registryLookup != nil && tc.ApplicationID != "" && cfg.image != "" {
		if auth, lerr := e.registryLookup(ctx, tc.ApplicationID, tc.EnvironmentID); lerr == nil && auth != nil && auth.RegistryHost != "" && auth.Username != "" && auth.Password != "" {
			if imageMatchesRegistryHost(cfg.image, auth.RegistryHost) {
				cfg.registryAuth = auth
			}
		}
	}

	hostLabels := make([]string, 0, len(targets))
	for i, target := range targets {
		label := fmt.Sprintf("%s (%s:%d)", target.name, target.host, target.port)
		if target.name == "" {
			label = fmt.Sprintf("%s:%d", target.host, target.port)
		}
		hostLabels = append(hostLabels, label)

		targetCfg := *cfg
		targetCfg.host = target.host
		targetCfg.port = target.port
		targetCfg.username = target.username
		targetCfg.authType = target.authType
		targetCfg.password = target.password
		targetCfg.privateKey = target.privateKey
		targetCfg.knownHosts = target.knownHosts

		if len(targets) > 1 {
			tc.WriteLog(fmt.Sprintf("===== [%d/%d] 开始部署目标主机: %s =====", i+1, len(targets), label))
		}
		var execErr error
		if targetCfg.transport == SSHTransportDirect {
			execErr = e.executeDirect(ctx, tc, &targetCfg, label)
		} else {
			execErr = e.executeViaJob(ctx, tc, &targetCfg)
		}
		if execErr != nil {
			if len(targets) > 1 {
				tc.WriteLog(fmt.Sprintf("主机 %s 部署失败，串行滚动中止（已完成 %d/%d 台）", label, i, len(targets)))
			}
			return execErr
		}
	}

	tc.ReportOutput("DEPLOY_STATUS", "success")
	if cfg.image != "" {
		tc.ReportOutput("DEPLOY_IMAGE", cfg.image)
	}
	tc.ReportOutput("DEPLOY_HOSTS", strings.Join(hostLabels, ", "))
	tc.ReportOutput("DEPLOY_MODE", cfg.deployMode)
	return nil
}

func (e *SSHDeployExecutor) resolveExecution(ctx context.Context, tc *pipeline.TaskContext) (*sshConfig, []sshTargetHost, error) {
	rawCfg := tc.Node.Config
	hostIDs := configStringList(rawCfg, "host_ids")

	if len(hostIDs) > 0 {
		cfg, err := parseSSHDeploySpec(rawCfg, tc.Variables, false)
		if err != nil {
			return nil, nil, err
		}
		cfg.hostIDs = hostIDs
		if cfg.transport == "" {
			cfg.transport = SSHTransportDirect
		}
		if e.hosts == nil {
			return nil, nil, fmt.Errorf("部署主机服务未装配，无法解析 host_ids")
		}
		loaded, err := e.hosts.FindByIDs(ctx, hostIDs)
		if err != nil {
			return nil, nil, fmt.Errorf("查询部署主机失败: %w", err)
		}
		byID := make(map[string]model.DeployHost, len(loaded))
		for _, h := range loaded {
			byID[h.ID] = h
		}
		var allowedTags []string
		isProd := false
		if tc.EnvironmentID != "" && e.envs != nil {
			env, eerr := e.envs.FindByID(ctx, tc.EnvironmentID)
			if eerr != nil && !errors.Is(eerr, model.ErrEnvironmentNotFound) {
				return nil, nil, fmt.Errorf("校验环境主机权限失败: %w", eerr)
			}
			if env != nil {
				isProd = env.IsProduction
				if env.IsHost() {
					allowedTags = env.HostTags
				}
			}
		}
		cfg.appID = tc.ApplicationID
		cfg.envID = tc.EnvironmentID
		cfg.isProduction = isProd
		targets := make([]sshTargetHost, 0, len(hostIDs))
		for _, id := range hostIDs {
			h, ok := byID[id]
			if !ok {
				return nil, nil, fmt.Errorf("引用的部署主机不存在或已删除（host_id=%s）", id)
			}
			if !h.MatchesEnvTags(allowedTags) {
				return nil, nil, fmt.Errorf("主机 %s（%s）不在当前环境允许的主机标签范围内，拒绝跨环境部署", h.Name, h.Host)
			}
			if isProd && strings.TrimSpace(h.KnownHosts) == "" {
				return nil, nil, fmt.Errorf("生产环境主机 %s（%s）未配置 known_hosts 主机指纹，请先在「系统设置 → 部署主机」测试连通并固化指纹", h.Name, h.Host)
			}
			targets = append(targets, sshTargetHost{
				name:       h.Name,
				host:       h.Host,
				port:       h.Port,
				username:   h.Username,
				authType:   h.AuthType,
				password:   h.Password,
				privateKey: h.PrivateKey,
				knownHosts: h.KnownHosts,
			})
		}
		return cfg, targets, nil
	}

	// 兼容存量手填单主机配置
	cfg, err := parseSSHConfig(rawCfg, tc.Variables)
	if err != nil {
		return nil, nil, err
	}
	cfg.appID = tc.ApplicationID
	cfg.envID = tc.EnvironmentID
	if tc.EnvironmentID != "" && e.envs != nil {
		if env, eerr := e.envs.FindByID(ctx, tc.EnvironmentID); eerr == nil && env != nil {
			cfg.isProduction = env.IsProduction
		}
	}
	if cfg.isProduction && strings.TrimSpace(cfg.knownHosts) == "" {
		return nil, nil, fmt.Errorf("生产环境 SSH 部署节点必须配置 known_hosts 主机指纹")
	}
	if cfg.transport == "" {
		cfg.transport = SSHTransportJob
	}
	return cfg, []sshTargetHost{{
		host:       cfg.host,
		port:       cfg.port,
		username:   cfg.username,
		authType:   cfg.authType,
		password:   cfg.password,
		privateKey: cfg.privateKey,
		knownHosts: cfg.knownHosts,
	}}, nil
}

func (e *SSHDeployExecutor) executeDirect(ctx context.Context, tc *pipeline.TaskContext, cfg *sshConfig, label string) error {
	tc.SetExternalRef("direct:" + cfg.host)
	tc.WriteLog(fmt.Sprintf("SSH 直连部署开始: %s@%s（模式 %s，镜像 %s）", cfg.username, label, cfg.deployMode, cfg.image))

	cmd := remoteCommand(cfg)
	sshCfg := sshclient.Config{
		Host:              cfg.host,
		Port:              cfg.port,
		Username:          cfg.username,
		AuthType:          cfg.authType,
		Password:          cfg.password,
		PrivateKey:        cfg.privateKey,
		KnownHosts:        cfg.knownHosts,
		RequireKnownHosts: cfg.isProduction,
	}
	var err error
	if e.directExec != nil {
		err = e.directExec(ctx, sshCfg, cmd, tc.WriteLog)
	} else {
		err = sshclient.Exec(ctx, sshCfg, cmd, nil, tc.WriteLog)
	}
	if err != nil {
		return fmt.Errorf("SSH 直连部署失败（%s）: %w", label, err)
	}
	tc.WriteLog(fmt.Sprintf("SSH 直连部署完成: %s", label))
	return nil
}

func (e *SSHDeployExecutor) executeViaJob(ctx context.Context, tc *pipeline.TaskContext, cfg *sshConfig) error {
	if e.client == nil {
		return fmt.Errorf("集群 Job 客户端未配置，请切换执行通道为 direct 直连模式")
	}
	jobName := "ssh-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, sshSecretSuffix)
	secret := sshSecretSpec(secretName, tc.Node.PipelineID, tc.RunID.String(), cfg)
	if err := e.client.CreateSecret(ctx, secret); err != nil {
		return fmt.Errorf("创建 SSH 凭证 Secret 失败: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := e.client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收 SSH 凭证 Secret 失败: " + err.Error())
		}
	}()

	job := sshJobSpec(sshJobInput{
		name:       jobName,
		namespace:  e.client.Namespace(),
		pipelineID: tc.Node.PipelineID,
		runID:      tc.RunID.String(),
		secretName: secretName,
		image:      e.image,
		cfg:        cfg,
	})
	if err := e.client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建 SSH 部署 Job 失败: %w", err)
	}
	if err := e.client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("设置 SSH 凭证 Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(jobName)
	tc.WriteLog(fmt.Sprintf("SSH 部署 Job 已创建: %s（%s@%s:%d，镜像 %s，容器 %s）",
		jobName, cfg.username, cfg.host, cfg.port, cfg.image, cfg.containerName))
	return e.watch(ctx, jobName, tc)
}

// watch 轮询 Job 终态；日志由独立 goroutine 流式跟读（绑定子 logCtx），终态排空后取消防止 goroutine 泄漏
func (e *SSHDeployExecutor) watch(ctx context.Context, jobName string, tc *pipeline.TaskContext) error {
	logCtx, logCancel := context.WithCancel(ctx)
	defer logCancel()
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		e.streamLogs(logCtx, jobName, tc)
	}()

	ticker := time.NewTicker(executorPollEvery)
	defer ticker.Stop()
	guard := &jobPollGuard{target: jobName}
	for {
		select {
		case <-ctx.Done():
			logCancel()
			waitLogDrain(logDone)
			deleteJobOnCancel(ctx, e.client, jobName, tc, "SSH 部署")
			return ctx.Err()
		case <-ticker.C:
			job, err := e.client.GetJob(ctx, jobName)
			if err != nil {
				if ferr := guard.onErr(err); ferr != nil {
					return fmt.Errorf("SSH 部署 Job 状态查询失败: %w", ferr)
				}
				continue
			}
			guard.ok()
			switch native.MapJobStatus(job) {
			case native.BuildStatusSuccess:
				waitLogDrain(logDone)
				tc.WriteLog("SSH 部署完成")
				return nil
			case native.BuildStatusFailure:
				waitLogDrain(logDone)
				return fmt.Errorf("SSH 部署失败（Job %s），详情见节点日志", jobName)
			case native.BuildStatusAborted:
				waitLogDrain(logDone)
				return fmt.Errorf("SSH 部署 Job 被中止（%s）", jobName)
			}
		}
	}
}

func (e *SSHDeployExecutor) streamLogs(ctx context.Context, jobName string, tc *pipeline.TaskContext) {
	followPodLogs(ctx, e.client, jobName, sshContainerName, tc, nil)
}

// parseSSHConfig 读取并校验手填单主机节点配置（向后兼容存量调用与单测）
func parseSSHConfig(cfg model.JSONMap, vars map[string]string) (*sshConfig, error) {
	return parseSSHDeploySpec(cfg, vars, true)
}

// parseSSHDeploySpec 解析并校验 ssh_deploy 节点部署规格；requireInlineHost=true 时
// 强制要求手填 host/username/auth_type/凭证，false 时表示目标机来自 host_ids。
func parseSSHDeploySpec(cfg model.JSONMap, vars map[string]string, requireInlineHost bool) (*sshConfig, error) {
	c := &sshConfig{
		port:       defaultSSHPort,
		deployMode: SSHDeployModeDockerRun,
	}
	var err error
	if mode := strings.TrimSpace(configStr(cfg, "deploy_mode")); mode != "" {
		switch mode {
		case SSHDeployModeDockerRun, SSHDeployModeDockerCompose:
			c.deployMode = mode
		default:
			return nil, fmt.Errorf("deploy_mode 仅支持 docker_run/docker_compose: %q", mode)
		}
	}
	if tr := strings.TrimSpace(configStr(cfg, "transport")); tr != "" {
		switch tr {
		case SSHTransportDirect, SSHTransportJob:
			c.transport = tr
		default:
			return nil, fmt.Errorf("transport 仅支持 direct/job: %q", tr)
		}
	}

	if requireInlineHost {
		if c.host, err = requireConfig(cfg, "host"); err != nil {
			return nil, err
		}
		if c.username, err = requireConfig(cfg, "username"); err != nil {
			return nil, err
		}
		if c.authType, err = requireConfig(cfg, "auth_type"); err != nil {
			return nil, err
		}
		if p := configStr(cfg, "port"); p != "" {
			v, convErr := strconv.Atoi(p)
			if convErr != nil || v < 1 || v > 65535 {
				return nil, fmt.Errorf("端口非法（须为 1-65535 的数字）: %s", p)
			}
			c.port = v
		}
		switch c.authType {
		case "password":
			if c.password, err = requireConfig(cfg, "password"); err != nil {
				return nil, err
			}
		case "private_key":
			if c.privateKey, err = requireConfig(cfg, "private_key"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("auth_type 仅支持 password/private_key: %q", c.authType)
		}
		if !sshHostPattern.MatchString(c.host) {
			return nil, fmt.Errorf("host 非法（仅允许域名或 IPv4）: %s", c.host)
		}
		if !sshUserPattern.MatchString(c.username) {
			return nil, fmt.Errorf("username 非法（仅允许字母、数字与 . _ -）: %s", c.username)
		}
		c.knownHosts = configStr(cfg, "known_hosts")
	}

	// image 在 docker_run 必填；在 docker_compose 可选（若提供则展开变量并校验，同时注入 IMAGE_REF）
	rawImage := strings.TrimSpace(configStr(cfg, "image"))
	if c.deployMode == SSHDeployModeDockerRun {
		if rawImage == "" {
			return nil, fmt.Errorf("缺少必填配置 image")
		}
	}
	if rawImage != "" {
		if c.image, err = ExpandVars(rawImage, vars); err != nil {
			return nil, fmt.Errorf("镜像变量解析失败: %w", err)
		}
		if !imageRefChars.MatchString(c.image) {
			return nil, fmt.Errorf("镜像引用非法（含不允许的字符）: %s", c.image)
		}
	}

	// 公共环境变量解析（KEY=VALUE 多行）
	if rawEnv := configStr(cfg, "env_vars"); strings.TrimSpace(rawEnv) != "" {
		c.envVars, err = parseEnvVars(rawEnv, vars)
		if err != nil {
			return nil, err
		}
	}

	if c.deployMode == SSHDeployModeDockerRun {
		if c.containerName, err = requireConfig(cfg, "container_name"); err != nil {
			return nil, err
		}
		if !containerNameRe.MatchString(c.containerName) {
			return nil, fmt.Errorf("容器名非法（字母或数字开头，仅允许字母、数字与 . _ -）: %s", c.containerName)
		}
		if rawPorts := strings.TrimSpace(configStr(cfg, "ports")); rawPorts != "" {
			if c.ports, err = parsePortMappings(rawPorts); err != nil {
				return nil, err
			}
		} else if requireInlineHost {
			// 保持存量手填配置严格校验 ports（避免破坏旧行为）
			if _, ok := cfg["ports"]; ok {
				if c.ports, err = parsePortMappings(""); err != nil {
					return nil, err
				}
			}
		}
		if rp := strings.TrimSpace(configStr(cfg, "restart_policy")); rp != "" {
			switch rp {
			case "no", "always", "on-failure", "unless-stopped":
				c.restartPolicy = rp
			default:
				return nil, fmt.Errorf("restart_policy 仅支持 no/always/on-failure/unless-stopped: %q", rp)
			}
		}
		if rawVols := strings.TrimSpace(configStr(cfg, "volumes")); rawVols != "" {
			c.volumes, err = parseVolumes(rawVols)
			if err != nil {
				return nil, err
			}
		}
		if netName := strings.TrimSpace(configStr(cfg, "network")); netName != "" {
			if !dockerNetworkRe.MatchString(netName) {
				return nil, fmt.Errorf("network 名称非法: %s", netName)
			}
			c.network = netName
		}
	} else {
		// docker_compose 模式
		src := strings.TrimSpace(configStr(cfg, "compose_source"))
		if src == "" {
			src = SSHComposeSourceInline
		}
		switch src {
		case SSHComposeSourceInline:
			c.composeSource = src
			content := configStr(cfg, "compose_content")
			if strings.TrimSpace(content) == "" {
				return nil, fmt.Errorf("Compose 在线模式下 compose_content 不能为空")
			}
			c.composeContent = content
		case SSHComposeSourceRemotePath:
			c.composeSource = src
			p := strings.TrimSpace(configStr(cfg, "compose_path"))
			if p == "" {
				return nil, fmt.Errorf("Compose 远端路径模式下 compose_path 不能为空")
			}
			if strings.Contains(p, "..") || !safePathRe.MatchString(p) {
				return nil, fmt.Errorf("compose_path 路径非法（须为绝对路径且不含 ..）: %s", p)
			}
			c.composePath = p
		default:
			return nil, fmt.Errorf("compose_source 仅支持 inline/remote_path: %q", src)
		}
		proj := strings.ToLower(strings.TrimSpace(configStr(cfg, "project_name")))
		if proj == "" {
			proj = strings.ToLower(strings.TrimSpace(configStr(cfg, "container_name")))
		}
		if proj == "" {
			return nil, fmt.Errorf("Compose 模式缺少必填配置 project_name")
		}
		if !composeProjectRe.MatchString(proj) {
			return nil, fmt.Errorf("project_name 非法（仅允许小写字母、数字、-、_，以字母或数字开头）: %s", proj)
		}
		c.projectName = proj
		if svc := strings.TrimSpace(configStr(cfg, "service_name")); svc != "" {
			if !composeServiceRe.MatchString(svc) {
				return nil, fmt.Errorf("service_name 非法: %s", svc)
			}
			c.serviceName = svc
		}
	}
	return c, nil
}

// parsePortMappings 校验端口映射串（"8080:80 443:443/udp"），返回规范化段列表
func parsePortMappings(s string) ([]string, error) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return nil, fmt.Errorf("缺少端口映射（如 8080:80）")
	}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		m := portSegRe.FindStringSubmatch(f)
		if m == nil {
			return nil, fmt.Errorf("端口映射非法（应为 宿主端口:容器端口[/协议]）: %s", f)
		}
		for _, part := range []string{m[1], strings.TrimPrefix(m[2], ":")} {
			if part == "" {
				continue
			}
			v, _ := strconv.Atoi(part)
			if v < 1 || v > 65535 {
				return nil, fmt.Errorf("端口超出范围（1-65535）: %s", part)
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// parseEnvVars 解析多行 KEY=VALUE 环境变量（支持 ${VAR} 变量展开与 # 注释行）
func parseEnvVars(raw string, vars map[string]string) ([]string, error) {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("环境变量行格式非法（须为 KEY=VALUE）: %s", trimmed)
		}
		k = strings.TrimSpace(k)
		if !envKeyRe.MatchString(k) {
			return nil, fmt.Errorf("环境变量名非法: %s", k)
		}
		expanded, err := ExpandVars(v, vars)
		if err != nil {
			return nil, fmt.Errorf("环境变量 %s 变量解析失败: %w", k, err)
		}
		out = append(out, k+"="+expanded)
	}
	return out, nil
}

// parseVolumes 解析多行卷挂载配置（/host/path:/container/path[:ro|rw]）
func parseVolumes(raw string) ([]string, error) {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "..") || !volumeMountRe.MatchString(trimmed) {
			return nil, fmt.Errorf("卷挂载格式非法（应为 宿主路径:容器路径[:ro|rw] 且不含 ..）: %s", trimmed)
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// imageMatchesRegistryHost 判断镜像引用（如 harbor.local:8443/team/app:v1）的 host 段是否匹配凭证仓库 host
func imageMatchesRegistryHost(imageRef, registryURL string) bool {
	if imageRef == "" || registryURL == "" {
		return false
	}
	regHost := normalizeRegistryHost(registryURL)
	if regHost == "" {
		return false
	}
	firstSeg, _, hasSlash := strings.Cut(imageRef, "/")
	if !hasSlash {
		return false
	}
	return strings.EqualFold(firstSeg, regHost)
}

func normalizeRegistryHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			return u.Host
		}
	}
	host, _, _ := strings.Cut(s, "/")
	return host
}

// remoteCommand 渲染远端 docker 部署命令：支持 docker_run 与 docker_compose，
// 私有仓库匹配时自动注入临时 docker login 并以 trap EXIT 清理，所有动态片段均经 shQuote 安全包裹。
func remoteCommand(cfg *sshConfig) string {
	var body string
	if cfg.deployMode == SSHDeployModeDockerCompose {
		body = renderComposeCommand(cfg)
	} else {
		body = renderDockerRunCommand(cfg)
	}
	if cfg.registryAuth == nil || cfg.registryAuth.RegistryHost == "" {
		return body
	}
	host := normalizeRegistryHost(cfg.registryAuth.RegistryHost)
	if host == "" {
		return body
	}
	// 用 base64 透传密码到 --password-stdin，避免特殊字符与命令行进程列表泄露；trap EXIT 确保退出必 logout
	passB64 := base64.StdEncoding.EncodeToString([]byte(cfg.registryAuth.Password))
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "trap 'docker logout %s >/dev/null 2>&1 || true' EXIT\n", shQuote(host))
	fmt.Fprintf(&b, "printf '%%s' %s | base64 -d | docker login --username %s --password-stdin %s\n",
		shQuote(passB64), shQuote(cfg.registryAuth.Username), shQuote(host))
	b.WriteString(body)
	return b.String()
}

func renderDockerRunCommand(cfg *sshConfig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "docker pull %s", shQuote(cfg.image))
	// 旧容器不存在不视为失败：首次部署时 stop/rm 均无对象
	fmt.Fprintf(&b, " && (docker stop %s || true)", shQuote(cfg.containerName))
	fmt.Fprintf(&b, " && (docker rm %s || true)", shQuote(cfg.containerName))
	fmt.Fprintf(&b, " && docker run -d --name %s", shQuote(cfg.containerName))
	if cfg.appID != "" {
		fmt.Fprintf(&b, " --label %s", shQuote("unideploy.app_id="+cfg.appID))
	}
	if cfg.envID != "" {
		fmt.Fprintf(&b, " --label %s", shQuote("unideploy.env_id="+cfg.envID))
	}
	if cfg.restartPolicy != "" {
		fmt.Fprintf(&b, " --restart %s", shQuote(cfg.restartPolicy))
	}
	if cfg.network != "" {
		fmt.Fprintf(&b, " --network %s", shQuote(cfg.network))
	}
	for _, p := range cfg.ports {
		fmt.Fprintf(&b, " -p %s", shQuote(p))
	}
	for _, v := range cfg.volumes {
		fmt.Fprintf(&b, " -v %s", shQuote(v))
	}
	for _, ev := range cfg.envVars {
		fmt.Fprintf(&b, " -e %s", shQuote(ev))
	}
	fmt.Fprintf(&b, " %s", shQuote(cfg.image))
	return b.String()
}

func renderComposeCommand(cfg *sshConfig) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	workDir := "/opt/unideploy/" + cfg.projectName
	var composeFile string
	if cfg.composeSource == SSHComposeSourceRemotePath {
		composeFile = cfg.composePath
	} else {
		composeFile = workDir + "/docker-compose.yml"
		contentB64 := base64.StdEncoding.EncodeToString([]byte(cfg.composeContent))
		fmt.Fprintf(&b, "mkdir -p %s\n", shQuote(workDir))
		fmt.Fprintf(&b, "printf '%%s' %s | base64 -d > %s\n", shQuote(contentB64), shQuote(composeFile))
	}

	// 汇总 .env：自动注入 IMAGE_REF（如果用户未覆盖），叠加用户 env_vars
	envLines := make([]string, 0, len(cfg.envVars)+1)
	hasImageRef := false
	for _, ev := range cfg.envVars {
		if strings.HasPrefix(ev, "IMAGE_REF=") {
			hasImageRef = true
		}
		envLines = append(envLines, ev)
	}
	if !hasImageRef && cfg.image != "" {
		envLines = append([]string{"IMAGE_REF=" + cfg.image}, envLines...)
	}
	envFile := ""
	if len(envLines) > 0 {
		envFile = workDir + "/.env"
		envB64 := base64.StdEncoding.EncodeToString([]byte(strings.Join(envLines, "\n") + "\n"))
		fmt.Fprintf(&b, "mkdir -p %s\n", shQuote(workDir))
		fmt.Fprintf(&b, "printf '%%s' %s | base64 -d > %s\n", shQuote(envB64), shQuote(envFile))
		fmt.Fprintf(&b, "chmod 600 %s\n", shQuote(envFile))
	}

	composeBase := fmt.Sprintf("docker compose -p %s -f %s", shQuote(cfg.projectName), shQuote(composeFile))
	if envFile != "" {
		composeBase += fmt.Sprintf(" --env-file %s", shQuote(envFile))
	}
	if cfg.serviceName != "" {
		fmt.Fprintf(&b, "%s pull %s\n", composeBase, shQuote(cfg.serviceName))
		fmt.Fprintf(&b, "%s up -d --no-deps %s\n", composeBase, shQuote(cfg.serviceName))
	} else {
		fmt.Fprintf(&b, "%s pull\n", composeBase)
		fmt.Fprintf(&b, "%s up -d\n", composeBase)
	}
	return b.String()
}

// shQuote shell 单引号安全包裹：内部单引号以 '\” 续接（与前端 shellQuote 同规则）
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// containerScript 渲染 Pod 主容器脚本：预装镜像（alpine-ssh）直接复用自带
// openssh-client/sshpass，缺哪个补装哪个（在线 apk add 仅作回退）；
// 经挂载的凭证连接目标机执行远端命令。exec 前置让 ssh 成为 PID 1，
// 退出码即容器退出码。known_hosts 非空时切换严格指纹校验选项
func containerScript(cfg *sshConfig) string {
	passwordMode := cfg.authType == "password"
	authPrefix := "ssh -i /root/.ssh/private_key"
	if passwordMode {
		authPrefix = "sshpass -f /root/.ssh/password ssh"
	}
	opts := sshOptions
	if cfg.knownHosts != "" {
		opts = sshOptionsHostKeyPinned
	}
	return renderSSHLaunch(passwordMode, authPrefix, opts, cfg.port, cfg.username, cfg.host, remoteCommand(cfg))
}

func renderSSHLaunch(passwordMode bool, authPrefix, opts string, port int, username, host, remote string) string {
	var b strings.Builder
	b.WriteString("set -e\nneed=\"\"\ncommand -v ssh >/dev/null 2>&1 || need=\"$need openssh-client\"\n")
	if passwordMode {
		b.WriteString("command -v sshpass >/dev/null 2>&1 || need=\"$need sshpass\"\n")
	}
	fmt.Fprintf(&b, "[ -z \"$need\" ] || apk add --no-cache$need\nexec %s %s -p %d %s@%s %s\n",
		authPrefix, opts, port, username, host, shQuote(remote))
	return b.String()
}

type sshJobInput struct {
	name       string
	namespace  string
	pipelineID string
	runID      string
	secretName string
	image      string
	cfg        *sshConfig
}

func sshJobSpec(in sshJobInput) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.name,
			Namespace: in.namespace,
			Labels:    native.BuildResourceLabels(in.pipelineID, in.runID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   int64Ptr(sshJobDeadline),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					Volumes: []corev1.Volume{{
						Name: "ssh-auth",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{
								SecretName:  in.secretName,
								DefaultMode: newInt32(0o400),
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:    sshContainerName,
						Image:   in.image,
						Command: []string{"/bin/sh", "-c", containerScript(in.cfg)},
						VolumeMounts: []corev1.VolumeMount{{
							Name:      "ssh-auth",
							MountPath: "/root/.ssh",
							ReadOnly:  true,
						}},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("100m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
						},
					}},
				},
			},
		},
	}
}

func sshSecretSpec(name, pipelineID, runID string, cfg *sshConfig) *corev1.Secret {
	data := map[string][]byte{}
	if cfg.authType == "password" {
		data["password"] = []byte(cfg.password)
	} else {
		data["private_key"] = []byte(cfg.privateKey)
	}
	if cfg.knownHosts != "" {
		data["known_hosts"] = []byte(cfg.knownHosts)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: native.BuildResourceLabels(pipelineID, runID),
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
}

func int64Ptr(v int64) *int64 { return &v }
