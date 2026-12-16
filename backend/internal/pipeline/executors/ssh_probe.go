package executors

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
)

// SSH 探测（连通性测试）与部署共用白名单与脚本渲染，但语义不同：
// 探测只验证「凭证能连上目标机」，远端仅执行 echo 探针，不触碰 docker；
// 连接超时收紧到 8s，让编辑器「测试连接」按钮在接口超时内得到结论。
const (
	sshProbeConnectTimeoutSecs = 8
	sshProbeJobDeadline        = int64(120) // 覆盖拉镜像 apk add + ssh 全程
)

// ParseSSHProbeConfig 校验连通性测试请求的 ssh 配置：与部署同源的安全白名单
// （host/username/端口范围/凭证二选一/known_hosts），但不要求镜像、容器名与端口映射
func ParseSSHProbeConfig(cfg map[string]any) (*sshConfig, error) {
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
	if err := validateSSHProbeHost(c.host); err != nil {
		return nil, err
	}
	if !sshUserPattern.MatchString(c.username) {
		return nil, fmt.Errorf("username 非法（仅允许字母、数字与 . _ -）: %s", c.username)
	}
	c.knownHosts = configStr(cfg, "known_hosts")
	return c, nil
}

// validateSSHProbeHost 探测目标安全网段校验：拒绝本机名与环回/链路本地/
// 未指定/组播 IP 字面量（防探测 Job 被当作访问云元数据或本机的跳板）；
// 私网与公网目标照常允许（目标机内网部署是正常形态）
func validateSSHProbeHost(host string) error {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("host 非法（不允许本机地址）: %s", host)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("host 非法（不允许环回/链路本地/组播地址）: %s", host)
	}
	return nil
}

// probeScript 渲染探测容器脚本：安装 ssh 客户端（密码模式加 sshpass），
// 连接目标机远端仅执行 echo 探针标记，退出码即连通性结论
func probeScript(cfg *sshConfig) string {
	authPrefix := "ssh -i /root/.ssh/private_key"
	pkgs := "openssh-client"
	if cfg.authType == "password" {
		pkgs += " sshpass"
		authPrefix = "sshpass -f /root/.ssh/password ssh"
	}
	opts := fmt.Sprintf(
		"-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=%d",
		sshProbeConnectTimeoutSecs,
	)
	if cfg.knownHosts != "" {
		opts = fmt.Sprintf(
			"-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/root/.ssh/known_hosts -o ConnectTimeout=%d",
			sshProbeConnectTimeoutSecs,
		)
	}
	return fmt.Sprintf("set -e\napk add --no-cache %s\nexec %s %s -p %d %s@%s %s\n",
		pkgs, authPrefix, opts, cfg.port, cfg.username, cfg.host, shQuote("echo SSH_PROBE_OK"))
}

// SSHProbeResources 产出连通性探测的 Job 与凭证 Secret：复用部署 Job 形态
// （alpine 单容器 + Secret 只读挂载 /root/.ssh/），但截止时间收紧到探测窗口，
// 脚本只做 ssh 连接验证；配置非法时直接返回错误，不产出任何资源
func SSHProbeResources(name, namespace, image string, cfg model.JSONMap) (*batchv1.Job, *corev1.Secret, error) {
	parsed, err := ParseSSHProbeConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	labels := native.BuildResourceLabels("", "")
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   int64Ptr(sshProbeJobDeadline),
			TTLSecondsAfterFinished: newInt32(600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					// 与 native/job.go 同规则：构建 Pod 不挂载 ServiceAccount Token
					AutomountServiceAccountToken: newBoolPtr(false),
					Volumes: []corev1.Volume{{
						Name: "ssh-auth",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{
								SecretName:  name,
								DefaultMode: newInt32(0o400),
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:         sshContainerName,
						Image:        image,
						Command:      []string{"/bin/sh", "-c", probeScript(parsed)},
						VolumeMounts: []corev1.VolumeMount{{Name: "ssh-auth", MountPath: "/root/.ssh", ReadOnly: true}},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("50m"),
								corev1.ResourceMemory: resource.MustParse("64Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("200m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
						},
					}},
				},
			},
		},
	}
	data := map[string][]byte{}
	if parsed.authType == "password" {
		data["password"] = []byte(parsed.password)
	} else {
		data["private_key"] = []byte(parsed.privateKey)
	}
	if parsed.knownHosts != "" {
		data["known_hosts"] = []byte(parsed.knownHosts)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    labels,
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	return job, secret, nil
}
