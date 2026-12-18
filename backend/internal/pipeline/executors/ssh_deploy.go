package executors

import (
	"context"
	"fmt"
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

// 配置白名单：目标机地址、用户名、容器名、镜像引用全部限定安全字符集，
// 从源头杜绝这些值进入 shell（本地脚本与远端命令各一层单引号包裹兜底）
var (
	sshHostPattern  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`) // 域名/IPv4
	sshUserPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	containerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	// 镜像引用字符集：registry host/project/name:tag@digest 的合法字符，
	// 不含任何 shell 元字符（空白/引号/;/&/|/$/` 均被拒绝）
	imageRefChars = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$`)
	portSegRe     = regexp.MustCompile(`^([0-9]{1,5})(:[0-9]{1,5})?(/[a-z]+)?$`)
)

// SSHDeployExecutor SSH 部署节点：平台后端不直连目标机，而是在集群内拉起
// alpine 单容器 Job，经 Secret 挂载凭证（密码/私钥 → /root/.ssh/），容器内
// 安装 openssh-client 后 ssh 到目标 Linux 机器执行 docker 滚动替换：
// pull 新镜像 → stop/rm 旧容器 → run 新容器。标准输出/错误实时上报 WriteLog，
// 成功后产出 DEPLOY_STATUS=success 供下游节点消费。
// config: host/username/auth_type(password|private_key)/password/private_key/
// image（支持 ${IMAGE_REF} 变量）/container_name/ports（如 "8080:80"，空格分隔多条）/
// known_hosts（可选多行，非空时启用严格主机指纹校验）
type SSHDeployExecutor struct {
	client *native.Client
	image  string
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*SSHDeployExecutor)(nil)

func NewSSHDeployExecutor(client *native.Client, image string) *SSHDeployExecutor {
	return &SSHDeployExecutor{client: client, image: image}
}

func (e *SSHDeployExecutor) Type() string { return "ssh_deploy" }

// CancelExternal 恢复重放路径回收孤儿 SSH 部署 Job（统一 Cancel 接口）。
// 取消中断远端 docker 滚动替换属预期语义：目标机状态以重跑节点为准。
// 重启后 Execute 的 defer 回收已消亡，Job 与凭证 Secret 都要按名补删
func (e *SSHDeployExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	deleteJobOnCancel(ctx, e.client, externalRef, tc, "SSH 部署")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := e.client.DeleteJobSecrets(sctx, externalRef, sshSecretSuffix); err != nil {
		tc.WriteLog("回收 SSH 凭证 Secret 失败: " + err.Error())
	}
}

// sshConfig 校验后的节点配置
type sshConfig struct {
	host          string
	port          int
	username      string
	authType      string // password | private_key
	password      string
	privateKey    string
	image         string
	containerName string
	ports         []string // 已校验的端口映射段
	knownHosts    string   // 非空时写入 Secret 并启用严格主机指纹校验
}

func (e *SSHDeployExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	cfg, err := parseSSHConfig(tc.Node.Config, tc.Variables)
	if err != nil {
		return err
	}

	jobName := "ssh-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, sshSecretSuffix)
	secret := sshSecretSpec(secretName, tc.Node.PipelineID, tc.RunID.String(), cfg)
	if err := e.client.CreateSecret(ctx, secret); err != nil {
		return fmt.Errorf("创建 SSH 凭证 Secret 失败: %w", err)
	}
	// Job 终态后回收凭证：ctx 可能已取消，回收走独立 ctx；按名删除——
	// 同 run 并行节点共用 run-id 标签，不能连带误删其他节点的 Secret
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
	if err := e.watch(ctx, jobName, tc); err != nil {
		return err
	}
	tc.ReportOutput("DEPLOY_STATUS", "success")
	return nil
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
				// 瞬时抖动/传播延迟继续等；连续失败超阈值判死，防节点无限悬挂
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

// streamLogs 等 Pod 出现后跟读主容器日志逐行上报；读取错误静默结束
// （终态判定以 Job 状态为准，日志是尽力而为的数据面）
func (e *SSHDeployExecutor) streamLogs(ctx context.Context, jobName string, tc *pipeline.TaskContext) {
	followPodLogs(ctx, e.client, jobName, sshContainerName, tc, nil)
}

// parseSSHConfig 读取并校验节点配置：必填项、白名单字符集、端口范围、
// auth_type 与凭证字段配对；image 先做 ${VAR} 变量展开再校验（展开值
// 同样受白名单约束，上游产出不合规即拒绝）
func parseSSHConfig(cfg model.JSONMap, vars map[string]string) (*sshConfig, error) {
	c := &sshConfig{port: defaultSSHPort}
	var err error
	if c.host, err = requireConfig(cfg, "host"); err != nil {
		return nil, err
	}
	if c.username, err = requireConfig(cfg, "username"); err != nil {
		return nil, err
	}
	if c.authType, err = requireConfig(cfg, "auth_type"); err != nil {
		return nil, err
	}
	if c.image, err = requireConfig(cfg, "image"); err != nil {
		return nil, err
	}
	if c.containerName, err = requireConfig(cfg, "container_name"); err != nil {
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
	if c.image, err = ExpandVars(c.image, vars); err != nil {
		return nil, fmt.Errorf("镜像变量解析失败: %w", err)
	}
	if !sshHostPattern.MatchString(c.host) {
		return nil, fmt.Errorf("host 非法（仅允许域名或 IPv4）: %s", c.host)
	}
	if !sshUserPattern.MatchString(c.username) {
		return nil, fmt.Errorf("username 非法（仅允许字母、数字与 . _ -）: %s", c.username)
	}
	if !imageRefChars.MatchString(c.image) {
		return nil, fmt.Errorf("镜像引用非法（含不允许的字符）: %s", c.image)
	}
	if !containerNameRe.MatchString(c.containerName) {
		return nil, fmt.Errorf("容器名非法（字母或数字开头，仅允许字母、数字与 . _ -）: %s", c.containerName)
	}
	if c.ports, err = parsePortMappings(configStr(cfg, "ports")); err != nil {
		return nil, err
	}
	// known_hosts 可选：多行原文写入 Secret 挂载为 known_hosts 文件，
	// 不进命令行（ssh 参数只传挂载路径），无需白名单
	c.knownHosts = configStr(cfg, "known_hosts")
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

// remoteCommand 渲染远端 docker 滚动替换命令：所有动态片段经 shQuote
// 单引号包裹，目标机 shell 无法解释注入片段
func remoteCommand(cfg *sshConfig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "docker pull %s", shQuote(cfg.image))
	// 旧容器不存在不视为失败：首次部署时 stop/rm 均无对象
	fmt.Fprintf(&b, " && (docker stop %s || true)", shQuote(cfg.containerName))
	fmt.Fprintf(&b, " && (docker rm %s || true)", shQuote(cfg.containerName))
	fmt.Fprintf(&b, " && docker run -d --name %s", shQuote(cfg.containerName))
	for _, p := range cfg.ports {
		fmt.Fprintf(&b, " -p %s", shQuote(p))
	}
	fmt.Fprintf(&b, " %s", shQuote(cfg.image))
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

// renderSSHLaunch 渲染 SSH Job 主容器脚本的公共段（部署与探测共用，安装逻辑
// 保持同源）：逐项探测 ssh/sshpass 是否已预装，只补装缺失包，避免纯 alpine
// 基础镜像场景下的全量在线安装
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

// sshJobSpec 单容器 alpine Job：凭证 Secret 只读挂载 /root/.ssh/（0400），
// 失败不重试、完成 TTL 自清理、ActiveDeadlineSeconds 兜底防 Job 卡死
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
					RestartPolicy: corev1.RestartPolicyNever,
					// 与 native/job.go 同规则：构建 Pod 不挂载 ServiceAccount Token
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

// sshSecretSpec SSH 凭证 Secret：密码或私钥二选一；known_hosts 非空时一并写入
// （同 Secret 机制，随 /root/.ssh/ 只读挂载为 known_hosts 文件），打 run 标签便于审计与排查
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
		Data: data, // client-go 序列化时自动 base64
	}
}

func int64Ptr(v int64) *int64 { return &v }
