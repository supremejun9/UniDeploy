package native

import (
	"encoding/base64"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// 构建镜像默认值（可经 BuildInput 覆盖，config 化在 service 接线时做）。
// BuildkitImage 仍用 rootless 变体：特权模式下其内置用户 uid 1000 运行，
// 因此 Harbor 凭证必须挂载 /home/user/.docker/config.json（而非 /root/.docker/）
const (
	DefaultBuildkitImage = "zh-harbor.dev.bitv-ex.com/unideploy/buildkit:buildx-stable-1-rootless"
	DefaultGitCloneImage = "zh-harbor.dev.bitv-ex.com/unideploy/git-curl:v1"
)

// Job 生命周期：失败不重试（重试语义归平台）、超时与轮询超时对齐、
// 完成后集群侧自清理（平台只管 DB，不留孤儿 Job）
const (
	backoffLimitValue          = int32(0)
	activeDeadlineSecondsValue = int64(1800) // 30min，与 PipelineService.pollTimeout 对齐
	ttlSecondsAfterFinishedVal = int32(3600)
)

// 卷与挂载路径：workspace 承载 init 容器产出的代码，其余为 buildkit 运行时写入点
const (
	workspaceVolumeName   = "workspace"
	cacheVolumeName       = "buildkit-cache"
	tmpVolumeName         = "tmp"
	dockerConfigVolume    = "docker-config"
	dependencyVolumeName  = "dependency-config"
	workspaceMountPath    = "/workspace"
	buildkitCachePath     = "/home/user/.local/share/buildkit"
	dockerConfigMountPath = "/home/user/.docker/config.json"

	// buildBaseImageArg 平台强制编译镜像的 build-arg 键：Dockerfile 编译阶段首行
	// 须为 FROM ${BUILD_BASE_IMAGE} 才能生效（应用流水线配置 base_image）
	buildBaseImageArg = "BUILD_BASE_IMAGE"
	// runtimeBaseImageArg 平台强制运行镜像的 build-arg 键：Dockerfile 运行阶段首行
	// 须为 FROM ${RUNTIME_BASE_IMAGE} 才能生效（应用流水线配置 runtime_base_image）
	runtimeBaseImageArg = "RUNTIME_BASE_IMAGE"

	gitCloneContainer = "git-clone"
	buildkitContainer = "buildkit"
	envGitURLVar      = "GIT_URL" // 经 envFrom 注入（含凭证，由 Secret 承载）
	envGitRefVar      = "GIT_REF"
	envImageRef       = "IMAGE_REF"
	secretGitURLKey   = "GIT_URL"
	defaultDockerfile = "Dockerfile"
	jobNamePatternReg = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	maxJobNameLength  = 253

	// upstream 模式：预签名下载 URL 经 env 注入（短时效凭证不进命令行），
	// 压缩包落 init 容器根 fs 临时路径（/workspace 为共享卷，不留中间文件）
	envSourceArchiveURLVar = "SOURCE_ARCHIVE_URL"
	workspaceArchivePath   = "/tmp/workspace.tar.gz"

	// 平台托管 Dockerfile（template/inline 模式）：内容 base64 经 env 注入，
	// 主容器启动时解码落 workspace 内独立目录，--local=dockerfile 指向该目录
	envPlatformDockerfileB64 = "PLATFORM_DOCKERFILE_B64"
	platformDockerfileDir    = workspaceMountPath + "/.unideploy"
	platformDockerfileName   = "Dockerfile"
)

// 资源配额：单次构建的用量上限，防止构建挤占平台负载
var (
	buildResourceRequests = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("500m"),
			corev1.ResourceMemory: resource.MustParse("4Gi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("2"),
			// 2Gi/4Gi 实测均被 OOMKilled：buildkitd 与内层打包进程共用容器 cgroup，
			// 前端 Vite/sass 构建峰值即超限
			corev1.ResourceMemory: resource.MustParse("8Gi"),
		},
	}
	workspaceSizeLimit = resource.MustParse("2Gi")
	// 5Gi 实测不够一次冷缓存构建（基础镜像解压+依赖缓存即超限，kubelet 会驱逐 Pod）
	cacheSizeLimit = resource.MustParse("15Gi")
)

// BuildInput 一次构建的完整输入；Secret 由平台在创建 Job 前另行生成
// （registry 的 dockerconfigjson 与 git 的 GIT_URL），本结构只引用其名字
type BuildInput struct {
	// Namespace 构建命名空间（空 → DefaultNamespace）
	Namespace string
	// JobName K8s Job 名（DeriveJobName 生成），调用方生成以保证纯函数渲染
	JobName string
	// RunID / PipelineID 注入标签：轮询定位与构建历史回查
	RunID      string
	PipelineID string
	// GitSecretName git 模式必填：含 GIT_URL（可含凭证重写）的 Secret；
	// upstream 模式（SourceArchiveURL 非空）留空
	GitSecretName string
	// SourceArchiveURL 上游工作区压缩包的预签名下载 URL（buildkit source=upstream）。
	// 非空时 init 容器改为下载解包、不再 git clone，GitSecretName 可留空；
	// URL 为短时效凭证，经 env 注入不进命令行
	SourceArchiveURL string
	// GitRef 克隆分支/Tag（空 = 仓库默认分支）
	GitRef string
	// GitCloneImage 克隆镜像（空 → DefaultGitCloneImage）
	GitCloneImage string
	// RegistrySecretName 必填：dockerconfigjson 类型 Secret，挂载给 buildkitd 推送认证
	RegistrySecretName string
	// BuildkitImage 构建镜像（空 → DefaultBuildkitImage）
	BuildkitImage string
	// BuildkitdToml buildkitd 守护进程配置整段注入（registry http/mirror），
	// 空则不注入（使用 buildkitd 默认配置）
	BuildkitdToml string
	// ImageRef 必填：完整镜像引用（harbor/project/app:tag），构建成功即推送
	ImageRef string
	// DockerfilePath 仓库内 Dockerfile 绝对路径（应用 dockerfile_path，如 /Dockerfile）；
	// DockerfileInline 非空时忽略本字段（平台托管模式）
	DockerfilePath string
	// DockerfileInline 平台托管的 Dockerfile 全文（template 渲染产物或应用自定义内容）。
	// 非空时经 base64 env 注入、主容器落盘到 workspace/.unideploy/Dockerfile，
	// 不再依赖仓库内文件；与 DockerfilePath 二选一必填
	DockerfileInline string
	// ContextDir 构建上下文相对仓库根的子目录（空 = 仓库根）
	ContextDir string
	// BuildArgs 额外构建参数（--opt build-arg:KEY=VALUE，按键排序保证渲染确定性）
	BuildArgs map[string]string
	// BaseImage 平台指定编译镜像（非空时注入 build-arg BUILD_BASE_IMAGE，
	// Dockerfile 编译阶段首行须为 FROM ${BUILD_BASE_IMAGE} 才能生效；空则不注入）
	BaseImage string
	// RuntimeBaseImage 平台指定运行镜像（非空时注入 build-arg RUNTIME_BASE_IMAGE，
	// Dockerfile 运行阶段首行须为 FROM ${RUNTIME_BASE_IMAGE} 才能生效；空则不注入）
	RuntimeBaseImage string
	// DependencySecretName 私有依赖库凭证 Secret（maven settings.xml / npmrc 等，
	// 由平台按 build_credentials 渲染）；空表示不挂载（向后兼容）
	DependencySecretName string
	// DependencyMounts 凭证挂载清单：与 DependencySecretName 同时为空或同时非空
	DependencyMounts []DependencyMount
	// TimeoutSeconds Job 超时秒数（0 → 默认 1800，与平台轮询超时对齐）
	TimeoutSeconds int64
}

// DependencyMount 构建容器内的单条凭证挂载：Secret key 经 SubPath 只读挂到
// 标准路径（如 settings.xml → /home/user/.m2/settings.xml）。
// MountPath 必须位于 /home/user/ 下——特权模式下镜像内置用户仍为 uid 1000，
// Maven/NPM 等工具按该 home 读取配置
type DependencyMount struct {
	// Key Secret 中的键名（同时作为 SubPath）
	Key string
	// MountPath 容器内绝对路径（必须以 /home/user/ 开头）
	MountPath string
}

// DeriveJobName 由 runID 派生 Job 名：build-<runID前8位>-<unix秒>。
// 秒级后缀避免同 run 重复创建时的名字冲突；at 由调用方传入保持可测
func DeriveJobName(runID string, at time.Time) string {
	id := strings.ToLower(runID)
	id = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return -1
	}, id)
	if len(id) > 8 {
		id = id[:8]
	}
	return fmt.Sprintf("build-%s-%d", id, at.Unix())
}

var jobNamePattern = regexp.MustCompile(jobNamePatternReg)

// BuildJobSpec 纯函数渲染构建 Job：init 容器拉代码 → 主容器 BuildKit 构建推送。
// 特权模式（实机验证结论：部分宿主机内核不支持 rootless user namespaces，
// Rootless 方案已废弃）
func BuildJobSpec(in BuildInput) (*batchv1.Job, error) {
	if err := validateInput(in); err != nil {
		return nil, err
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.JobName,
			Namespace: in.namespace(),
			Labels:    BuildResourceLabels(in.PipelineID, in.RunID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            int32Ptr(backoffLimitValue),
			ActiveDeadlineSeconds:   int64Ptr(deadlineSeconds(in)),
			TTLSecondsAfterFinished: int32Ptr(ttlSecondsAfterFinishedVal),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: BuildResourceLabels(in.PipelineID, in.RunID)},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					// 构建 Pod 不挂载 ServiceAccount Token：特权容器持 K8s API
					// 凭据等于把节点级权限放大到集群控制面（生产就绪第 17 项）
					AutomountServiceAccountToken: boolPtr(false),
					Volumes:                      buildVolumes(in),
					InitContainers:               []corev1.Container{buildInitContainer(in)},
					Containers:                   []corev1.Container{buildMainContainer(in)},
				},
			},
		},
	}
	return job, nil
}

func (in BuildInput) namespace() string {
	if in.Namespace == "" {
		return DefaultNamespace
	}
	return in.Namespace
}

// deadlineSeconds Job 超时：未配置时回落到与平台轮询超时对齐的默认值。
// 配置值小于默认时仍按默认执行——超短超时只会产生必然失败的构建
func deadlineSeconds(in BuildInput) int64 {
	if in.TimeoutSeconds > activeDeadlineSecondsValue {
		return in.TimeoutSeconds
	}
	return activeDeadlineSecondsValue
}

func validateInput(in BuildInput) error {
	switch {
	case in.JobName == "":
		return fmt.Errorf("JobName 不能为空")
	case len(in.JobName) > maxJobNameLength || !jobNamePattern.MatchString(in.JobName):
		return fmt.Errorf("JobName 非法（仅小写字母、数字与连字符）: %s", in.JobName)
	case in.RunID == "":
		return fmt.Errorf("RunID 不能为空")
	case in.PipelineID == "":
		return fmt.Errorf("PipelineID 不能为空")
	case in.SourceArchiveURL == "" && in.GitSecretName == "":
		return fmt.Errorf("GitSecretName 与 SourceArchiveURL 必须配置其一（git 克隆或上游工作区）")
	case in.RegistrySecretName == "":
		return fmt.Errorf("RegistrySecretName 不能为空")
	case in.ImageRef == "":
		return fmt.Errorf("ImageRef 不能为空")
	case strings.TrimSpace(in.DockerfilePath) == "" && strings.TrimSpace(in.DockerfileInline) == "":
		return fmt.Errorf("DockerfilePath 与 DockerfileInline 必须配置其一（仓库内文件或平台托管内容）")
	case hasDotDotSegment(in.DockerfilePath):
		return fmt.Errorf("DockerfilePath 不允许 .. 路径段（防止逃出工作区挂载）: %s", in.DockerfilePath)
	case hasDotDotSegment(in.ContextDir):
		return fmt.Errorf("ContextDir 不允许 .. 路径段（防止逃出工作区挂载）: %s", in.ContextDir)
	case in.BaseImage != "" && (strings.TrimSpace(in.BaseImage) != in.BaseImage || strings.ContainsAny(in.BaseImage, " \t\n\"'")):
		return fmt.Errorf("BaseImage 非法（镜像引用不允许空白或引号）: %s", in.BaseImage)
	case in.RuntimeBaseImage != "" && (strings.TrimSpace(in.RuntimeBaseImage) != in.RuntimeBaseImage || strings.ContainsAny(in.RuntimeBaseImage, " \t\n\"'")):
		return fmt.Errorf("RuntimeBaseImage 非法（镜像引用不允许空白或引号）: %s", in.RuntimeBaseImage)
	case (in.DependencySecretName == "") != (len(in.DependencyMounts) == 0):
		return fmt.Errorf("DependencySecretName 与 DependencyMounts 必须同时配置或同时为空")
	}
	for _, m := range in.DependencyMounts {
		switch {
		case m.Key == "":
			return fmt.Errorf("DependencyMount.Key 不能为空")
		case !strings.HasPrefix(m.MountPath, "/home/user/"):
			return fmt.Errorf("DependencyMount.MountPath 必须位于 /home/user/ 下（镜像内用户为 uid 1000）: %s", m.MountPath)
		}
	}
	return nil
}

// buildVolumes emptyDir 共享分工：workspace 传代码（init 写 → main 读）、
// cache 为 buildkit 数据目录、tmp 供运行时临时文件、docker-config 挂 Harbor 凭证、
// dependency-config 挂私有依赖库凭证（仅配置时追加，向后兼容）
func buildVolumes(in BuildInput) []corev1.Volume {
	volumes := []corev1.Volume{
		{
			Name: workspaceVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(workspaceSizeLimit.Value(), resource.BinarySI)},
			},
		},
		{
			Name: cacheVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(cacheSizeLimit.Value(), resource.BinarySI)},
			},
		},
		{
			Name:         tmpVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name: dockerConfigVolume,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: in.RegistrySecretName,
					Items: []corev1.KeyToPath{{
						Key:  ".dockerconfigjson",
						Path: "config.json",
					}},
				},
			},
		},
	}
	if in.DependencySecretName != "" && len(in.DependencyMounts) > 0 {
		volumes = append(volumes, corev1.Volume{
			Name: dependencyVolumeName,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: in.DependencySecretName},
			},
		})
	}
	return volumes
}

// buildInitContainer 源码就绪容器，双模式：
//   - git 模式（SourceArchiveURL 为空）：浅克隆，GIT_URL 经 Secret 注入
//   - upstream 模式：wget 下载上游工作区压缩包并解包（presigned URL 经 env
//     注入，不进命令行；alpine 基底 busybox wget 即可，无需装 curl）
//
// 特权模式（实机验证结论：部分宿主机内核不支持 rootless user namespaces）
func buildInitContainer(in BuildInput) corev1.Container {
	image := in.GitCloneImage
	if image == "" {
		image = DefaultGitCloneImage
	}
	script := gitCloneScript(in.GitRef)
	env := gitCloneEnv(in.GitRef)
	envFrom := []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: in.GitSecretName}}}}
	if in.SourceArchiveURL != "" {
		script = upstreamFetchScript()
		env = []corev1.EnvVar{{Name: envSourceArchiveURLVar, Value: in.SourceArchiveURL}}
		envFrom = nil // 上游模式无 Git 凭证
	}
	// 平台托管 Dockerfile 在本容器落盘（root 特权）而非主容器：工作区卷由本容器
	// 以 root 写入，主容器（uid 1000）对根目录无写权限，mkdir 会 Permission denied；
	// 主容器仅读取该目录（root 属主 755/644 可读）
	if strings.TrimSpace(in.DockerfileInline) != "" {
		script += fmt.Sprintf(" && mkdir -p %s && printf '%%s' \"$%s\" | base64 -d > %s/%s",
			platformDockerfileDir, envPlatformDockerfileB64, platformDockerfileDir, platformDockerfileName)
		env = append(env, corev1.EnvVar{
			Name:  envPlatformDockerfileB64,
			Value: base64.StdEncoding.EncodeToString([]byte(in.DockerfileInline)),
		})
	}
	return corev1.Container{
		Name:         gitCloneContainer,
		Image:        image,
		Command:      []string{"sh", "-c"},
		Args:         []string{script},
		WorkingDir:   workspaceMountPath,
		Env:          env,
		EnvFrom:      envFrom,
		VolumeMounts: []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: workspaceMountPath}},
		SecurityContext: &corev1.SecurityContext{
			Privileged: boolPtr(true),
		},
	}
}

// upstreamFetchScript 下载解包脚本：先落盘再解压（流式解压失败会留半截
// 工作区；落盘校验完整后才展开），失败即退出由 Job 终态暴露
func upstreamFetchScript() string {
	return fmt.Sprintf("set -e && wget -q -O %s \"$%s\" && tar -xzf %s -C %s && rm -f %s",
		workspaceArchivePath, envSourceArchiveURLVar, workspaceArchivePath, workspaceMountPath, workspaceArchivePath)
}

// gitCloneScript 浅克隆脚本：%q 转义分支名（service 层已白名单校验，此处双保险）
func gitCloneScript(gitRef string) string {
	script := "git clone --depth 1"
	if gitRef != "" {
		script += fmt.Sprintf(" --branch %q", gitRef)
	}
	return script + fmt.Sprintf(" \"$%s\" %s", envGitURLVar, workspaceMountPath)
}

func gitCloneEnv(gitRef string) []corev1.EnvVar {
	if gitRef == "" {
		return nil
	}
	return []corev1.EnvVar{{Name: envGitRefVar, Value: gitRef}}
}

// buildMainContainer BuildKit 构建推送容器：buildctl-daemonless.sh 前台跑
// daemon + build，日志即容器日志。特权模式（实机验证结论：部分宿主机内核
// 不支持 rootless user namespaces）；镜像内置用户仍为 uid 1000，
// Harbor 凭证挂载点保持 /home/user/.docker/config.json
func buildMainContainer(in BuildInput) corev1.Container {
	image := in.BuildkitImage
	if image == "" {
		image = DefaultBuildkitImage
	}
	mounts := []corev1.VolumeMount{
		{Name: workspaceVolumeName, MountPath: workspaceMountPath},
		{Name: cacheVolumeName, MountPath: buildkitCachePath},
		{Name: tmpVolumeName, MountPath: "/tmp"},
		{
			Name:      dockerConfigVolume,
			MountPath: dockerConfigMountPath,
			SubPath:   "config.json",
			ReadOnly:  true,
		},
	}
	// 私有依赖库凭证：逐条 SubPath 只读挂载（validateInput 已保证路径在 /home/user/ 下）
	for _, m := range in.DependencyMounts {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      dependencyVolumeName,
			MountPath: m.MountPath,
			SubPath:   m.Key,
			ReadOnly:  true,
		})
	}
	return corev1.Container{
		Name:         buildkitContainer,
		Image:        image,
		Command:      buildkitCommand(in),
		Args:         buildctlArgs(in),
		Env:          buildkitEnv(in),
		Resources:    buildResourceRequests,
		VolumeMounts: mounts,
		SecurityContext: &corev1.SecurityContext{
			Privileged: boolPtr(true),
		},
	}
}

// buildkitEnv 构建容器环境：镜像引用与可选的 buildkitd 配置整段注入；
// 平台托管 Dockerfile 由源码就绪容器落盘（见 buildInitContainer），此处不再注入
func buildkitEnv(in BuildInput) []corev1.EnvVar {
	env := []corev1.EnvVar{{Name: envImageRef, Value: in.ImageRef}}
	if strings.TrimSpace(in.BuildkitdToml) != "" {
		env = append(env, corev1.EnvVar{Name: "BUILDKITD_TOML", Value: in.BuildkitdToml})
	}
	return env
}

// buildkitCommand 构建容器入口：注入 BUILDKITD_TOML 时先落盘为临时配置，
// 经 BUILDKITD_FLAGS 传给 buildkitd（registry http/insecure 场景）；
// 参数经 "$@" 透传避免二次转义。
// 平台托管 Dockerfile 已由源码就绪容器落盘，主容器仅以 --local 只读引用
func buildkitCommand(in BuildInput) []string {
	script := "exec buildctl-daemonless.sh \"$@\""
	if strings.TrimSpace(in.BuildkitdToml) != "" {
		// %b 解释字面 \n（env 链路可能未还原换行）；已是真实换行时原样保留
		script = "printf '%b' \"$BUILDKITD_TOML\" > /tmp/buildkitd.toml && " +
			"BUILDKITD_FLAGS=\"${BUILDKITD_FLAGS:-} --config /tmp/buildkitd.toml\" " + script
	}
	return []string{"sh", "-c", script, "buildctl-daemonless.sh"}
}

// buildctlArgs dockerfile.v0 前端构建：context 与 dockerfile 目录均定位到 workspace，
// filename 仅在非默认值时显式传递；build-arg（含平台注入的 BUILD_BASE_IMAGE）
// 按键排序保证渲染输出确定
func buildctlArgs(in BuildInput) []string {
	dockerfileDir := path.Join(workspaceMountPath, path.Dir(in.DockerfilePath))
	filename := path.Base(in.DockerfilePath)
	if strings.TrimSpace(in.DockerfileInline) != "" {
		// 平台托管模式：Dockerfile 由主容器落盘到独立目录，与仓库内容解耦
		dockerfileDir = platformDockerfileDir
		filename = platformDockerfileName
	}
	args := []string{
		"build",
		"--frontend=dockerfile.v0",
		fmt.Sprintf("--local=context=%s%s", workspaceMountPath, normalizeSubDir(in.ContextDir)),
		fmt.Sprintf("--local=dockerfile=%s", dockerfileDir),
	}
	if filename != defaultDockerfile {
		args = append(args, fmt.Sprintf("--opt=filename=%s", filename))
	}
	buildArgs := make(map[string]string, len(in.BuildArgs)+1)
	for k, v := range in.BuildArgs {
		buildArgs[k] = v
	}
	if in.BaseImage != "" {
		buildArgs[buildBaseImageArg] = in.BaseImage
	}
	if in.RuntimeBaseImage != "" {
		buildArgs[runtimeBaseImageArg] = in.RuntimeBaseImage
	}
	keys := make([]string, 0, len(buildArgs))
	for k := range buildArgs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, fmt.Sprintf("--opt=build-arg:%s=%s", k, buildArgs[k]))
	}
	args = append(args, fmt.Sprintf("--output=type=image,name=%s,push=true", in.ImageRef))
	return args
}

// normalizeSubDir 上下文子目录统一为 "/<dir>" 形态（空输入返回空串）
func normalizeSubDir(dir string) string {
	dir = strings.Trim(path.Clean("/"+strings.TrimSpace(dir)), "/")
	if dir == "" {
		return ""
	}
	return "/" + dir
}

// hasDotDotSegment 路径含 ".." 段即拒绝：normalizeSubDir 的 Clean 会把越界 ".."
// 折叠回挂载根（ContextDir 实际不可逃逸），但 DockerfilePath 经 path.Dir+Join
// 直拼，"../.." 形态可指向工作区挂载外的容器路径——入口统一拒绝而非依赖下游
func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func int32Ptr(v int32) *int32 { return &v }
func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }
