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

// 构建镜像默认值（无私有开发域名硬编码；企业内网/离线环境经 BUILDKIT_IMAGE / GIT_CLONE_IMAGE 覆盖）。
// BuildkitImage 使用 rootless 变体：内置用户 uid 1000 运行，
// 因此仓库凭证挂载 /home/user/.docker/config.json（而非 /root/.docker/）
const (
	DefaultBuildkitImage = "moby/buildkit:buildx-stable-1-rootless"
	DefaultGitCloneImage = "alpine/git:latest"
)

// 构建资源规格三档常量（对齐 deploy/k8s/native-builder.yaml ResourceQuota，避免单次硬编码 8Gi 触发拒绝）
const (
	BuildProfileSmall  = "small"  // 500m/1Gi -> 1C/2Gi
	BuildProfileMedium = "medium" // 默认：1C/2Gi -> 2C/4Gi
	BuildProfileLarge  = "large"  // 2C/4Gi -> 2C/8Gi

	// BuildKit 执行模式：job（默认，单次 Job 内部拉起 buildkitd）| daemon（连接常驻 buildkitd 守护池，主容器完全非特权）
	BuildkitModeJob    = "job"
	BuildkitModeDaemon = "daemon"

	nonRootBuildUID = int64(1000)
	nonRootBuildGID = int64(1000)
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
	// init 容器启动时解码落 workspace 内独立目录，--local=dockerfile 指向该目录
	envPlatformDockerfileB64 = "PLATFORM_DOCKERFILE_B64"
	platformDockerfileDir    = workspaceMountPath + "/.unideploy"
	platformDockerfileName   = "Dockerfile"
)

var (
	workspaceSizeLimit = resource.MustParse("2Gi")
	// 5Gi 实测不够一次冷缓存构建（基础镜像解压+依赖缓存即超限，kubelet 会驱逐 Pod）
	cacheSizeLimit = resource.MustParse("15Gi")
)

// ResolveBuildResources 按档位解析主构建容器的资源配额（空串默认 medium）
func ResolveBuildResources(profile string) (corev1.ResourceRequirements, error) {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "", BuildProfileMedium:
		return corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("1"),
				corev1.ResourceMemory: resource.MustParse("2Gi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("2"),
				corev1.ResourceMemory: resource.MustParse("4Gi"),
			},
		}, nil
	case BuildProfileSmall:
		return corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("1"),
				corev1.ResourceMemory: resource.MustParse("2Gi"),
			},
		}, nil
	case BuildProfileLarge:
		return corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("2"),
				corev1.ResourceMemory: resource.MustParse("4Gi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("2"),
				corev1.ResourceMemory: resource.MustParse("8Gi"),
			},
		}, nil
	default:
		return corev1.ResourceRequirements{}, fmt.Errorf("ResourceProfile 非法（仅支持 small / medium / large）: %s", profile)
	}
}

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
	// BuildkitMode 构建执行模式："job"（默认，单次 Job 内运行 buildctl-daemonless.sh）|
	// "daemon"（连接常驻 buildkitd 守护池，主构建容器以非特权 buildctl 运行）
	BuildkitMode string
	// BuildkitDaemonAddr daemon 模式下 buildkitd 守护池地址（如 tcp://buildkitd.unideploy-builds.svc.cluster.local:1234）
	BuildkitDaemonAddr string
	// BuildkitdToml buildkitd 守护进程配置整段注入（registry http/mirror），
	// 空则不注入（使用 buildkitd 默认配置）
	BuildkitdToml string
	// ImageRef 必填：完整镜像引用（harbor/project/app:tag），构建成功即推送
	ImageRef string
	// RegistryType 可选目标仓库类型（harbor / dockerhub / huaweicloud_swr）；
	// 为空时自动根据 ImageRef 域名识别华为云 SWR（swr.*.myhuaweicloud.com）
	RegistryType string
	// DisableCache 是否禁用 BuildKit 远端镜像层缓存（默认 false = 开启 Harbor/SWR 自适应远端缓存）
	DisableCache bool
	// CacheImportRef 可选显式指定 SWR inline 缓存模式的导入参考镜像（如 <repo>:latest）；
	// 为空时 SWR 模式默认导入目标镜像（无 tag 时回退 :latest）
	CacheImportRef string
	// ResourceProfile 构建资源规格档位：small | medium（默认）| large
	ResourceProfile string
	// NodeSelector 可选构建专用节点选择器
	NodeSelector map[string]string
	// Tolerations 可选构建专用节点污点容忍
	Tolerations []corev1.Toleration
	// DockerfilePath 仓库内 Dockerfile 绝对路径（应用 dockerfile_path，如 /Dockerfile）；
	// DockerfileInline 非空时忽略本字段（平台托管模式）
	DockerfilePath string
	// DockerfileInline 平台托管的 Dockerfile 全文（template 渲染产物或应用自定义内容）。
	// 非空时经 base64 env 注入、init 容器落盘到 workspace/.unideploy/Dockerfile，
	// 不再依赖仓库内文件；与 DockerfilePath 二选一必填
	DockerfileInline string
	// ContextDir 构建上下文相对仓库根的子目录（空 = 仓库根）
	ContextDir string
	// BuildArgs 额外构建参数（--opt build-arg:KEY=VALUE，按键排序保证渲染确定性）
	BuildArgs map[string]string
	// BaseImage 平台指定编译镜像（非空时注入 build-arg BUILD_BASE_IMAGE）
	BaseImage string
	// RuntimeBaseImage 平台指定运行镜像（非空时注入 build-arg RUNTIME_BASE_IMAGE）
	RuntimeBaseImage string
	// DependencySecretName 私有依赖库凭证 Secret（maven settings.xml / npmrc 等）；空表示不挂载
	DependencySecretName string
	// DependencyMounts 凭证挂载清单：与 DependencySecretName 同时为空或同时非空
	DependencyMounts []DependencyMount
	// TimeoutSeconds Job 超时秒数（0 → 默认 1800，与平台轮询超时对齐）
	TimeoutSeconds int64
}

// DependencyMount 构建容器内的单条凭证挂载：Secret key 经 SubPath 只读挂到标准路径
type DependencyMount struct {
	// Key Secret 中的键名（同时作为 SubPath）
	Key string
	// MountPath 容器内绝对路径（必须以 /home/user/ 开头）
	MountPath string
}

// DeriveJobName 由 runID 派生 Job 名：build-<runID前8位>-<unix秒>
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

// BuildJobSpec 纯函数渲染构建 Job：非特权 init 容器拉代码（uid/fsGroup 1000）→ 主容器 BuildKit 构建推送
func BuildJobSpec(in BuildInput) (*batchv1.Job, error) {
	if err := validateInput(in); err != nil {
		return nil, err
	}
	res, err := ResolveBuildResources(in.ResourceProfile)
	if err != nil {
		return nil, err
	}

	var nodeSelector map[string]string
	if len(in.NodeSelector) > 0 {
		nodeSelector = make(map[string]string, len(in.NodeSelector))
		for k, v := range in.NodeSelector {
			nodeSelector[k] = v
		}
	}
	var tolerations []corev1.Toleration
	if len(in.Tolerations) > 0 {
		tolerations = make([]corev1.Toleration, len(in.Tolerations))
		copy(tolerations, in.Tolerations)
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
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: boolPtr(false),
					SecurityContext: &corev1.PodSecurityContext{
						FSGroup: int64Ptr(nonRootBuildGID),
					},
					NodeSelector:   nodeSelector,
					Tolerations:    tolerations,
					Volumes:        buildVolumes(in),
					InitContainers: []corev1.Container{buildInitContainer(in)},
					Containers:     []corev1.Container{buildMainContainer(in, res)},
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

func (in BuildInput) isDaemonMode() bool {
	return strings.EqualFold(strings.TrimSpace(in.BuildkitMode), BuildkitModeDaemon) &&
		strings.TrimSpace(in.BuildkitDaemonAddr) != ""
}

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
	case in.CacheImportRef != "" && (strings.TrimSpace(in.CacheImportRef) != in.CacheImportRef || strings.ContainsAny(in.CacheImportRef, " \t\n\"'")):
		return fmt.Errorf("CacheImportRef 非法（镜像引用不允许空白或引号）: %s", in.CacheImportRef)
	case (in.DependencySecretName == "") != (len(in.DependencyMounts) == 0):
		return fmt.Errorf("DependencySecretName 与 DependencyMounts 必须同时配置或同时为空")
	}
	if _, err := ResolveBuildResources(in.ResourceProfile); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(in.BuildkitMode)) {
	case "", BuildkitModeJob, BuildkitModeDaemon:
	default:
		return fmt.Errorf("BuildkitMode 非法（仅支持 job / daemon）: %s", in.BuildkitMode)
	}
	if addr := in.BuildkitDaemonAddr; addr != "" && (strings.TrimSpace(addr) != addr || strings.ContainsAny(addr, " \t\n\"'")) {
		return fmt.Errorf("BuildkitDaemonAddr 非法（不允许空白或引号）: %s", addr)
	}
	for _, m := range in.DependencyMounts {
		switch {
		case m.Key == "":
			return fmt.Errorf("DependencyMount.Key 不能为空")
		case hasDotDotSegment(m.MountPath):
			return fmt.Errorf("DependencyMount.MountPath 不允许 .. 路径段: %s", m.MountPath)
		case !strings.HasPrefix(m.MountPath, "/home/user/"):
			return fmt.Errorf("DependencyMount.MountPath 必须位于 /home/user/ 下（镜像内用户为 uid 1000）: %s", m.MountPath)
		}
	}
	return nil
}

func buildVolumes(in BuildInput) []corev1.Volume {
	volumes := []corev1.Volume{
		{
			Name: workspaceVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(workspaceSizeLimit.Value(), resource.BinarySI)},
			},
		},
	}
	if !in.isDaemonMode() {
		volumes = append(volumes, corev1.Volume{
			Name: cacheVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(cacheSizeLimit.Value(), resource.BinarySI)},
			},
		})
	}
	volumes = append(volumes,
		corev1.Volume{
			Name:         tmpVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		corev1.Volume{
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
	)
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

// buildInitContainer 源码就绪容器（去特权化：以 uid/gid 1000 + Pod fsGroup 1000 非特权运行，
// 移除多余的 Privileged: true，进一步收敛攻击面）。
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
		envFrom = nil
	}
	if strings.TrimSpace(in.DockerfileInline) != "" {
		script += fmt.Sprintf(" && mkdir -p %s && printf '%%s' \"$%s\" | base64 -d > %s/%s",
			platformDockerfileDir, envPlatformDockerfileB64, platformDockerfileDir, platformDockerfileName)
		env = append(env, corev1.EnvVar{
			Name:  envPlatformDockerfileB64,
			Value: base64.StdEncoding.EncodeToString([]byte(in.DockerfileInline)),
		})
	}
	return corev1.Container{
		Name:            gitCloneContainer,
		Image:           image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c"},
		Args:            []string{script},
		WorkingDir:      workspaceMountPath,
		Env:             env,
		EnvFrom:         envFrom,
		VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: workspaceMountPath}},
		SecurityContext: &corev1.SecurityContext{
			Privileged:               boolPtr(false),
			RunAsNonRoot:             boolPtr(true),
			RunAsUser:                int64Ptr(nonRootBuildUID),
			RunAsGroup:               int64Ptr(nonRootBuildGID),
			AllowPrivilegeEscalation: boolPtr(false),
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		},
	}
}

func upstreamFetchScript() string {
	return fmt.Sprintf("set -e && wget -q -O %s \"$%s\" && tar -xzf %s -C %s && rm -f %s",
		workspaceArchivePath, envSourceArchiveURLVar, workspaceArchivePath, workspaceMountPath, workspaceArchivePath)
}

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

func buildMainContainer(in BuildInput, resources corev1.ResourceRequirements) corev1.Container {
	image := in.BuildkitImage
	if image == "" {
		image = DefaultBuildkitImage
	}
	mounts := []corev1.VolumeMount{
		{Name: workspaceVolumeName, MountPath: workspaceMountPath},
	}
	if !in.isDaemonMode() {
		mounts = append(mounts, corev1.VolumeMount{Name: cacheVolumeName, MountPath: buildkitCachePath})
	}
	mounts = append(mounts,
		corev1.VolumeMount{Name: tmpVolumeName, MountPath: "/tmp"},
		corev1.VolumeMount{
			Name:      dockerConfigVolume,
			MountPath: dockerConfigMountPath,
			SubPath:   "config.json",
			ReadOnly:  true,
		},
	)
	for _, m := range in.DependencyMounts {
		mounts = append(mounts, corev1.VolumeMount{
			Name:      dependencyVolumeName,
			MountPath: m.MountPath,
			SubPath:   m.Key,
			ReadOnly:  true,
		})
	}

	if in.isDaemonMode() {
		addr := strings.TrimSpace(in.BuildkitDaemonAddr)
		args := append([]string{"--addr", addr}, buildctlArgs(in)...)
		return corev1.Container{
			Name:            buildkitContainer,
			Image:           image,
			ImagePullPolicy: corev1.PullIfNotPresent,
			Command:         []string{"buildctl"},
			Args:            args,
			Env:             buildkitDaemonEnv(in),
			Resources:       resources,
			VolumeMounts:    mounts,
			SecurityContext: &corev1.SecurityContext{
				Privileged:               boolPtr(false),
				RunAsNonRoot:             boolPtr(true),
				RunAsUser:                int64Ptr(nonRootBuildUID),
				RunAsGroup:               int64Ptr(nonRootBuildGID),
				AllowPrivilegeEscalation: boolPtr(false),
				Capabilities: &corev1.Capabilities{
					Drop: []corev1.Capability{"ALL"},
				},
			},
		}
	}

	return corev1.Container{
		Name:            buildkitContainer,
		Image:           image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         buildkitCommand(in),
		Args:            buildctlArgs(in),
		Env:             buildkitEnv(in),
		Resources:       resources,
		VolumeMounts:    mounts,
		SecurityContext: &corev1.SecurityContext{
			Privileged: boolPtr(true),
		},
	}
}

func buildkitDaemonEnv(in BuildInput) []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: envImageRef, Value: in.ImageRef},
		{Name: "DOCKER_CONFIG", Value: "/home/user/.docker"},
	}
}

func buildkitEnv(in BuildInput) []corev1.EnvVar {
	env := []corev1.EnvVar{{Name: envImageRef, Value: in.ImageRef}}
	if strings.TrimSpace(in.BuildkitdToml) != "" {
		env = append(env, corev1.EnvVar{Name: "BUILDKITD_TOML", Value: in.BuildkitdToml})
	}
	return env
}

func buildkitCommand(in BuildInput) []string {
	script := "exec buildctl-daemonless.sh \"$@\""
	if strings.TrimSpace(in.BuildkitdToml) != "" {
		script = "printf '%b' \"$BUILDKITD_TOML\" > /tmp/buildkitd.toml && " +
			"BUILDKITD_FLAGS=\"${BUILDKITD_FLAGS:-} --config /tmp/buildkitd.toml\" " + script
	}
	return []string{"sh", "-c", script, "buildctl-daemonless.sh"}
}

// isHuaweiCloudSWRTarget 判断目标仓库是否为华为云 SWR（显式类型或 swr.*.myhuaweicloud.com 域名）
func isHuaweiCloudSWRTarget(registryType, imageRef string) bool {
	if strings.EqualFold(strings.TrimSpace(registryType), "huaweicloud_swr") {
		return true
	}
	ref := strings.TrimSpace(imageRef)
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "https://"), "http://")
	host := ref
	if slash := strings.Index(ref, "/"); slash >= 0 {
		host = ref[:slash]
	}
	if colon := strings.Index(host, ":"); colon >= 0 {
		host = host[:colon]
	}
	host = strings.ToLower(host)
	return strings.HasPrefix(host, "swr.") && strings.HasSuffix(host, ".myhuaweicloud.com")
}

// splitImageRepoAndHasTag 从镜像引用中安全剥离末尾 :tag 与 @digest，保留 host:port/ns/repo
func splitImageRepoAndHasTag(imageRef string) (repo string, hasTag bool) {
	ref := strings.TrimSpace(imageRef)
	if at := strings.Index(ref, "@"); at >= 0 {
		ref = ref[:at]
	}
	lastSlash := strings.LastIndex(ref, "/")
	if colon := strings.Index(ref[lastSlash+1:], ":"); colon >= 0 {
		return ref[:lastSlash+1+colon], true
	}
	return ref, false
}

// buildCacheArgs 按目标镜像仓库类型生成自适应 BuildKit 远端层缓存参数：
//   - DisableCache=true：返回空切片（降级关闭远端缓存）
//   - 华为云 SWR（经典版不支持独立 OCI Cache Manifest）：
//     --export-cache=type=inline + --import-cache=type=registry,ref=<targetImageOrLatest>
//   - Harbor / DockerHub 等标准仓库：
//     --export-cache=type=registry,ref=<repo>:buildcache,mode=max + --import-cache=type=registry,ref=<repo>:buildcache
func buildCacheArgs(in BuildInput) []string {
	if in.DisableCache {
		return nil
	}
	repo, hasTag := splitImageRepoAndHasTag(in.ImageRef)
	if repo == "" {
		return nil
	}
	if isHuaweiCloudSWRTarget(in.RegistryType, in.ImageRef) {
		importRef := strings.TrimSpace(in.CacheImportRef)
		if importRef == "" {
			if hasTag {
				importRef = strings.TrimSpace(in.ImageRef)
			} else {
				importRef = repo + ":latest"
			}
		}
		return []string{
			"--export-cache=type=inline",
			fmt.Sprintf("--import-cache=type=registry,ref=%s", importRef),
		}
	}
	cacheRef := repo + ":buildcache"
	return []string{
		fmt.Sprintf("--export-cache=type=registry,ref=%s,mode=max", cacheRef),
		fmt.Sprintf("--import-cache=type=registry,ref=%s", cacheRef),
	}
}

func buildctlArgs(in BuildInput) []string {
	dockerfileDir := path.Join(workspaceMountPath, path.Dir(in.DockerfilePath))
	filename := path.Base(in.DockerfilePath)
	if strings.TrimSpace(in.DockerfileInline) != "" {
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
	buildArgs := make(map[string]string, len(in.BuildArgs)+2)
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
	args = append(args, buildCacheArgs(in)...)
	args = append(args, fmt.Sprintf("--output=type=image,name=%s,push=true", in.ImageRef))
	return args
}

func normalizeSubDir(dir string) string {
	dir = strings.Trim(path.Clean("/"+strings.TrimSpace(dir)), "/")
	if dir == "" {
		return ""
	}
	return "/" + dir
}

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
