package executors

import (
	"encoding/base64"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/sshclient"
)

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

// shQuote shell 单引号安全包裹，委托 sshclient.ShellQuote 统一实现
func shQuote(s string) string {
	return sshclient.ShellQuote(s)
}

// containerScript 渲染 Pod 主容器脚本：预装镜像（alpine-ssh）直接复用自带
// openssh-client/sshpass，缺哪个补装哪个（在线 apk add 仅作回退）；
// 远端部署命令（含私有仓库密码与 env_vars）经 0400 Secret 文件 /root/.ssh/remote.sh
// 通过 stdin 传入远端 sh -s，避免明文凭据出现在 K8s Job Command / etcd / 进程列表。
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
	return renderSSHLaunchFromFile(passwordMode, authPrefix, opts, cfg.port, cfg.username, cfg.host, "/root/.ssh/remote.sh")
}

func renderSSHLaunchFromFile(passwordMode bool, authPrefix, opts string, port int, username, host, scriptPath string) string {
	var b strings.Builder
	b.WriteString("set -e\nneed=\"\"\ncommand -v ssh >/dev/null 2>&1 || need=\"$need openssh-client\"\n")
	if passwordMode {
		b.WriteString("command -v sshpass >/dev/null 2>&1 || need=\"$need sshpass\"\n")
	}
	fmt.Fprintf(&b, "[ -z \"$need\" ] || apk add --no-cache$need\nexec %s %s -p %d %s@%s 'sh -s' < %s\n",
		authPrefix, opts, port, username, host, shQuote(scriptPath))
	return b.String()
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
						Name:            sshContainerName,
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", containerScript(in.cfg)},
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
	// 远端脚本存入 0400 Secret（含仓库凭据与 env_vars），不在 Job Command 明文暴露
	data["remote.sh"] = []byte(remoteCommand(cfg))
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
