package executors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
		if e.envs != nil {
			if tc.EnvironmentID == "" {
				return nil, nil, fmt.Errorf("引用部署主机池（host_ids）必须绑定主机型发布环境，拒绝越权执行")
			}
			env, eerr := e.envs.FindByID(ctx, tc.EnvironmentID)
			if eerr != nil {
				return nil, nil, fmt.Errorf("校验环境主机权限失败: %w", eerr)
			}
			if env == nil || !env.IsHost() {
				return nil, nil, fmt.Errorf("当前环境不是 Docker 主机环境，禁止通过 ssh_deploy 引用主机池")
			}
			isProd = env.IsProduction
			allowedTags = env.HostTags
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
		env, eerr := e.envs.FindByID(ctx, tc.EnvironmentID)
		if eerr != nil && !errors.Is(eerr, model.ErrEnvironmentNotFound) {
			return nil, nil, fmt.Errorf("校验环境属性失败: %w", eerr)
		}
		if env != nil {
			if !env.IsHost() {
				return nil, nil, fmt.Errorf("当前环境 %q 不是 Docker 主机环境，禁止执行 ssh_deploy 节点", env.Name)
			}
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
