package native

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

func validBuildInput() BuildInput {
	return BuildInput{
		JobName:            "build-550e8400-1760000000",
		RunID:              "550e8400-e29b-41d4-a716-446655440000",
		PipelineID:         "pipeline-uuid-1",
		GitSecretName:      "gitcred-test",
		GitRef:             "release/1.0",
		RegistrySecretName: "regcred-test",
		ImageRef:           "harbor.example.com/proj/app:v1.0.0",
		DockerfilePath:     "/Dockerfile",
		BuildArgs:          map[string]string{"B": "2", "A": "1"},
	}
}

// 完整输入渲染：逐项断言 metadata、生命周期、Pod 安全上下文、卷、两容器
func TestBuildJobSpecFull(t *testing.T) {
	job, err := BuildJobSpec(validBuildInput())
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}

	// metadata：命名空间兜底默认值、标签用于轮询定位与历史回查
	if job.Namespace != DefaultNamespace {
		t.Errorf("namespace 应为 %s，实际 %s", DefaultNamespace, job.Namespace)
	}
	if job.Name != "build-550e8400-1760000000" {
		t.Errorf("job 名不符: %s", job.Name)
	}
	for label := range map[string]struct{}{
		"unideploy.io/run-id":          {},
		"unideploy.io/pipeline-id":     {},
		"app.kubernetes.io/managed-by": {},
	} {
		if job.Labels[label] == "" {
			t.Errorf("缺少标签 %s", label)
		}
	}
	if job.Spec.Template.ObjectMeta.Labels["unideploy.io/run-id"] == "" {
		t.Error("Pod 模板缺少 run-id 标签（轮询按此定位 Pod）")
	}

	// 生命周期：失败不重试、超时收敛、集群侧自清理
	if *job.Spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit 应为 0（重试归平台），实际 %d", *job.Spec.BackoffLimit)
	}
	if *job.Spec.ActiveDeadlineSeconds != 1800 {
		t.Errorf("activeDeadlineSeconds 应为 1800，实际 %d", *job.Spec.ActiveDeadlineSeconds)
	}
	if *job.Spec.TTLSecondsAfterFinished != 3600 {
		t.Errorf("ttlSecondsAfterFinished 应为 3600，实际 %d", *job.Spec.TTLSecondsAfterFinished)
	}

	// 特权模式：Pod 级无额外安全上下文，两容器 privileged
	if job.Spec.Template.Spec.SecurityContext != nil {
		t.Errorf("Pod 级不应设置 securityContext，实际 %+v", job.Spec.Template.Spec.SecurityContext)
	}
	if job.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Error("restartPolicy 应为 Never（失败即终态）")
	}
	// 特权构建 Pod 不得持 K8s API 凭据（NetworkPolicy 之外的最小权限）
	if job.Spec.Template.Spec.AutomountServiceAccountToken == nil || *job.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Error("构建 Pod 应关闭 automountServiceAccountToken")
	}

	// 卷：两个 sizeLimit 的 emptyDir、tmp、Harbor 凭证 Secret
	vols := map[string]corev1.Volume{}
	for _, v := range job.Spec.Template.Spec.Volumes {
		vols[v.Name] = v
	}
	if v, ok := vols[workspaceVolumeName]; !ok || v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.String() != "2Gi" {
		t.Error("workspace 卷应为 2Gi emptyDir")
	}
	if v, ok := vols[cacheVolumeName]; !ok || v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.String() != "15Gi" {
		t.Error("buildkit-cache 卷应为 15Gi emptyDir")
	}
	if v, ok := vols[tmpVolumeName]; !ok || v.EmptyDir == nil {
		t.Error("缺少 tmp emptyDir 卷")
	}
	secretVol, ok := vols[dockerConfigVolume]
	if !ok || secretVol.Secret == nil || secretVol.Secret.SecretName != "regcred-test" {
		t.Fatal("docker-config 卷应引用 regcred-test Secret")
	}
	if len(secretVol.Secret.Items) != 1 || secretVol.Secret.Items[0].Key != ".dockerconfigjson" || secretVol.Secret.Items[0].Path != "config.json" {
		t.Error("docker-config 卷应将 .dockerconfigjson 映射为 config.json")
	}

	// init 容器：git 浅克隆 + 凭证经 Secret 注入 + 特权模式
	if len(job.Spec.Template.Spec.InitContainers) != 1 {
		t.Fatalf("应有 1 个 init 容器，实际 %d", len(job.Spec.Template.Spec.InitContainers))
	}
	init := job.Spec.Template.Spec.InitContainers[0]
	if init.Name != gitCloneContainer {
		t.Errorf("init 容器名应为 git-clone，实际 %s", init.Name)
	}
	if init.Image != DefaultGitCloneImage {
		t.Errorf("init 镜像默认应为 %s，实际 %s", DefaultGitCloneImage, init.Image)
	}
	if len(init.Args) != 1 || init.Args[0] != `git clone --depth 1 --branch "release/1.0" "$GIT_URL" /workspace` {
		t.Errorf("克隆脚本不符: %v", init.Args)
	}
	hasSecretRef := false
	for _, ef := range init.EnvFrom {
		if ef.SecretRef != nil && ef.SecretRef.Name == "gitcred-test" {
			hasSecretRef = true
		}
	}
	if !hasSecretRef {
		t.Error("init 容器应经 Secret 注入 GIT_URL（凭证不落命令行）")
	}
	if len(init.Env) != 1 || init.Env[0].Name != envGitRefVar || init.Env[0].Value != "release/1.0" {
		t.Errorf("GIT_REF 应经环境变量注入: %v", init.Env)
	}
	initMounts := mountsOf(init.VolumeMounts)
	if initMounts[workspaceMountPath] != workspaceVolumeName {
		t.Errorf("init 容器应挂载 workspace 到 %s", workspaceMountPath)
	}
	assertPrivilegedSC(t, init.SecurityContext, "init")

	// 主容器：buildkit + 推送 + 凭证挂载
	if len(job.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("应有 1 个主容器，实际 %d", len(job.Spec.Template.Spec.Containers))
	}
	main := job.Spec.Template.Spec.Containers[0]
	if main.Name != buildkitContainer || main.Image != DefaultBuildkitImage {
		t.Errorf("主容器名/镜像不符: %s %s", main.Name, main.Image)
	}
	if len(main.Command) != 4 || main.Command[0] != "sh" || main.Command[1] != "-c" || main.Command[3] != "buildctl-daemonless.sh" {
		t.Errorf("入口应为 sh -c 透传 buildctl-daemonless.sh，实际 %v", main.Command)
	}
	if strings.Contains(main.Command[2], "buildkitd.toml") {
		t.Errorf("未注入配置时不应落盘 buildkitd.toml: %s", main.Command[2])
	}
	envOf := envMap(main.Env)
	if envOf[envImageRef] != "harbor.example.com/proj/app:v1.0.0" {
		t.Errorf("IMAGE_REF 不符: %s", envOf[envImageRef])
	}
	if _, ok := envOf["BUILDKITD_FLAGS"]; ok {
		t.Error("特权模式不应设置 BUILDKITD_FLAGS")
	}
	if _, ok := envOf["BUILDKITD_TOML"]; ok {
		t.Error("未配置时不应注入 BUILDKITD_TOML")
	}
	// 参数顺序确定：build-arg 按键排序
	wantArgsTail := []string{"--opt=build-arg:A=1", "--opt=build-arg:B=2", "--output=type=image,name=harbor.example.com/proj/app:v1.0.0,push=true"}
	got := main.Args
	if len(got) < len(wantArgsTail) {
		t.Fatalf("buildctl 参数缺失: %v", got)
	}
	for i, want := range wantArgsTail {
		if got[len(got)-len(wantArgsTail)+i] != want {
			t.Errorf("参数[%d] 应为 %s，实际 %s", len(got)-len(wantArgsTail)+i, want, got[len(got)-len(wantArgsTail)+i])
		}
	}
	if got[0] != "build" || got[1] != "--frontend=dockerfile.v0" {
		t.Errorf("前两个参数不符: %v", got[:2])
	}
	if got[2] != "--local=context=/workspace" {
		t.Errorf("context 应为仓库根: %s", got[2])
	}
	// 默认 /Dockerfile：目录为仓库根（path.Join 清洗掉 path.Dir 的 "."）、filename 为默认值不显式传递
	if got[3] != "--local=dockerfile=/workspace" {
		t.Errorf("dockerfile 目录不符: %s", got[3])
	}
	for _, a := range got {
		if len(a) > 5 && a[:5] == "--opt" && a[:15] == "--opt=filename" {
			t.Errorf("默认 Dockerfile 不应显式传 filename: %s", a)
		}
	}
	mainMounts := mountsOf(main.VolumeMounts)
	if mainMounts[buildkitCachePath] != cacheVolumeName {
		t.Errorf("buildkit 数据目录应挂载到 %s", buildkitCachePath)
	}
	if mainMounts[dockerConfigMountPath] != dockerConfigVolume {
		t.Error("Harbor 凭证应挂载到 /home/user/.docker/config.json")
	}
	for _, m := range main.VolumeMounts {
		if m.MountPath == dockerConfigMountPath && (!m.ReadOnly || m.SubPath != "config.json") {
			t.Error("docker config.json 挂载应为只读 subPath")
		}
	}
	assertPrivilegedSC(t, main.SecurityContext, "buildkit")

	// 资源配额
	if main.Resources.Limits.Cpu().String() != "2" || main.Resources.Limits.Memory().String() != "8Gi" {
		t.Errorf("资源上限不符: %v", main.Resources.Limits)
	}
	if main.Resources.Requests.Cpu().String() != "500m" || main.Resources.Requests.Memory().String() != "4Gi" {
		t.Errorf("资源请求不符: %v", main.Resources.Requests)
	}
}

// 仓库根相对路径 Dockerfile（不带前导 /）：path.Dir 返回 "."，
// dockerfile 目录必须清洗为仓库根而非 /workspace.（历史回归）
func TestBuildJobSpecRelativeDockerfile(t *testing.T) {
	in := validBuildInput()
	in.DockerfilePath = "Dockerfile"

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	if main.Args[3] != "--local=dockerfile=/workspace" {
		t.Errorf("dockerfile 目录应为仓库根: %s", main.Args[3])
	}
	for _, a := range main.Args {
		if a == "--opt=filename=Dockerfile" {
			t.Error("默认 Dockerfile 不应显式传 filename")
		}
	}
}

// 默认值渲染：GitRef 为空不带 --branch、Dockerfile 子目录、namespace 兜底、无 build-arg
func TestBuildJobSpecDefaults(t *testing.T) {
	in := validBuildInput()
	in.Namespace = "custom-builds"
	in.GitRef = ""
	in.DockerfilePath = "/deploy/prod.Dockerfile"
	in.ContextDir = " backend/"
	in.BuildArgs = nil

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if job.Namespace != "custom-builds" {
		t.Errorf("显式 namespace 未生效: %s", job.Namespace)
	}
	init := job.Spec.Template.Spec.InitContainers[0]
	if init.Args[0] != `git clone --depth 1 "$GIT_URL" /workspace` {
		t.Errorf("无 GitRef 时不应带 --branch: %v", init.Args)
	}
	if len(init.Env) != 0 {
		t.Errorf("无 GitRef 时不应注入 GIT_REF: %v", init.Env)
	}
	main := job.Spec.Template.Spec.Containers[0]
	if main.Args[2] != "--local=context=/workspace/backend" {
		t.Errorf("ContextDir 应清洗为 /backend: %s", main.Args[2])
	}
	if main.Args[3] != "--local=dockerfile=/workspace/deploy" {
		t.Errorf("dockerfile 目录应为 /deploy: %s", main.Args[3])
	}
	if main.Args[4] != "--opt=filename=prod.Dockerfile" {
		t.Errorf("非默认 filename 应显式传递: %s", main.Args[4])
	}
	for _, a := range main.Args {
		if len(a) > 5 && a[:5] == "--opt" && a != "--opt=filename=prod.Dockerfile" {
			t.Errorf("无 BuildArgs 时不应出现其他 --opt: %s", a)
		}
	}
}

// buildkitd 配置注入：整段 toml 经环境变量进入容器，入口脚本落盘并经
// BUILDKITD_FLAGS 传给 buildkitd（registry http/insecure 场景）
func TestBuildJobSpecBuildkitdToml(t *testing.T) {
	in := validBuildInput()
	in.BuildkitdToml = "[registry.\"harbor.test\"]\n  http = true\n"

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	envOf := envMap(main.Env)
	toml := envOf["BUILDKITD_TOML"]
	if !strings.Contains(toml, "harbor.test") {
		t.Errorf("BUILDKITD_TOML 应整段注入: %q", toml)
	}
	if !strings.Contains(main.Command[2], "buildkitd.toml") {
		t.Errorf("入口脚本应落盘 buildkitd.toml: %s", main.Command[2])
	}
	if !strings.Contains(main.Command[2], "--config /tmp/buildkitd.toml") {
		t.Errorf("应经 BUILDKITD_FLAGS 传 --config: %s", main.Command[2])
	}
	// 参数透传完整：build 参数仍原样出现在 Args
	if main.Args[0] != "build" || main.Args[1] != "--frontend=dockerfile.v0" {
		t.Errorf("buildctl 参数应原样透传: %v", main.Args)
	}
}

// 必填校验：逐项缺失必须拒绝，防止渲染出无法定位/无法推送的 Job
func TestBuildJobSpecValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*BuildInput)
	}{
		{"缺JobName", func(i *BuildInput) { i.JobName = "" }},
		{"非法JobName大写", func(i *BuildInput) { i.JobName = "Build-x" }},
		{"缺RunID", func(i *BuildInput) { i.RunID = "" }},
		{"缺PipelineID", func(i *BuildInput) { i.PipelineID = "" }},
		{"缺GitSecret", func(i *BuildInput) { i.GitSecretName = "" }},
		{"缺RegistrySecret", func(i *BuildInput) { i.RegistrySecretName = "" }},
		{"缺ImageRef", func(i *BuildInput) { i.ImageRef = "" }},
		{"缺DockerfilePath", func(i *BuildInput) { i.DockerfilePath = " " }},
		{"DockerfilePath越界", func(i *BuildInput) { i.DockerfilePath = "../../etc/Dockerfile" }},
		{"ContextDir越界", func(i *BuildInput) { i.ContextDir = "../host-secrets" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validBuildInput()
			tc.mutate(&in)
			if _, err := BuildJobSpec(in); err == nil {
				t.Fatal("应拒绝非法输入")
			}
		})
	}
}

func TestDeriveJobName(t *testing.T) {
	at := time.Unix(1760000000, 0)
	name := DeriveJobName("550E8400-e29b-41d4-a716-446655440000", at)
	if name != "build-550e8400-1760000000" {
		t.Fatalf("Job 名派生不符: %s", name)
	}
	// 全非法字符的 runID 只保留字母数字与连字符
	weird := DeriveJobName("!!ABC$%", at)
	if weird != "build-abc-1760000000" {
		t.Fatalf("非法字符应被清洗并小写: %s", weird)
	}
	if !jobNamePattern.MatchString(name) {
		t.Fatalf("派生名应满足 K8s 命名规范: %s", name)
	}
}

// 向后兼容：不传 BaseImage 与 DependencyMounts 时渲染与既有形态一致
// （无 BUILD_BASE_IMAGE build-arg、卷与挂载数量不增）
func TestBuildJobSpecWithoutBaseImageAndDeps(t *testing.T) {
	in := validBuildInput()
	in.BuildArgs = nil // 排除干扰，聚焦新增字段缺省行为

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	for _, a := range main.Args {
		if strings.Contains(a, buildBaseImageArg) {
			t.Errorf("未配置 BaseImage 时不应出现 %s: %s", buildBaseImageArg, a)
		}
	}
	spec := job.Spec.Template.Spec
	for _, v := range spec.Volumes {
		if v.Name == dependencyVolumeName {
			t.Error("未配置依赖凭证时不应出现 dependency-config 卷")
		}
	}
	for _, m := range main.VolumeMounts {
		if m.Name == dependencyVolumeName {
			t.Errorf("未配置依赖凭证时不应出现依赖挂载: %s", m.MountPath)
		}
	}
	if len(spec.Volumes) != 4 {
		t.Errorf("既有卷应保持 4 个，实际 %d", len(spec.Volumes))
	}
}

// BaseImage 注入：build-arg 与用户参数统一按键排序，渲染确定性不破坏
func TestBuildJobSpecBaseImage(t *testing.T) {
	in := validBuildInput()
	in.BaseImage = "harbor.example.com/base/jdk:17"

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	// 期望尾部：按键排序 A、B、BUILD_BASE_IMAGE（同为 B 前缀时短键在前），
	// 最后为 --output
	want := []string{
		"--opt=build-arg:A=1",
		"--opt=build-arg:B=2",
		"--opt=build-arg:BUILD_BASE_IMAGE=harbor.example.com/base/jdk:17",
		"--output=type=image,name=harbor.example.com/proj/app:v1.0.0,push=true",
	}
	got := main.Args
	if len(got) < len(want) {
		t.Fatalf("参数缺失: %v", got)
	}
	tail := got[len(got)-len(want):]
	for i := range want {
		if tail[i] != want[i] {
			t.Errorf("参数[%d] 应为 %s，实际 %s", len(got)-len(want)+i, want[i], tail[i])
		}
	}

	// 非法 BaseImage（含空白/引号）拒绝
	bad := validBuildInput()
	bad.BaseImage = "harbor.example.com/base/jdk:17 extra"
	if _, err := BuildJobSpec(bad); err == nil {
		t.Fatal("含空白的 BaseImage 应被拒绝")
	}
	bad.BaseImage = `harbor.example.com/base/jdk:17";rm`
	if _, err := BuildJobSpec(bad); err == nil {
		t.Fatal("含引号的 BaseImage 应被拒绝")
	}
}

// 依赖凭证挂载：单 Secret 多 key 经 SubPath 只读挂到 /home/user/ 标准路径
func TestBuildJobSpecDependencyMounts(t *testing.T) {
	in := validBuildInput()
	in.DependencySecretName = "build-550e8400-deps"
	in.DependencyMounts = []DependencyMount{
		{Key: "settings.xml", MountPath: "/home/user/.m2/settings.xml"},
		{Key: ".npmrc", MountPath: "/home/user/.npmrc"},
	}

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	spec := job.Spec.Template.Spec

	// 卷：既有 4 卷之外追加一个引用 deps Secret 的卷（无 Items，整体引用）
	var depVol *corev1.Volume
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == dependencyVolumeName {
			depVol = &spec.Volumes[i]
		}
	}
	if depVol == nil {
		t.Fatal("缺少 dependency-config 卷")
	}
	if depVol.Secret == nil || depVol.Secret.SecretName != "build-550e8400-deps" {
		t.Fatalf("dependency-config 卷应引用 deps Secret: %+v", depVol.Secret)
	}
	if len(depVol.Secret.Items) != 0 {
		t.Errorf("卷不应做 key 映射（SubPath 引用 key）: %+v", depVol.Secret.Items)
	}

	// 挂载：buildkit 容器内两条 SubPath 只读挂载，路径与 key 一一对应
	main := spec.Containers[0]
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range main.VolumeMounts {
		if m.Name == dependencyVolumeName {
			mounts[m.MountPath] = m
		}
	}
	if len(mounts) != 2 {
		t.Fatalf("应追加 2 条依赖挂载，实际 %d: %v", len(mounts), main.VolumeMounts)
	}
	for path, key := range map[string]string{
		"/home/user/.m2/settings.xml": "settings.xml",
		"/home/user/.npmrc":           ".npmrc",
	} {
		m, ok := mounts[path]
		if !ok {
			t.Errorf("缺少 %s 挂载", path)
			continue
		}
		if m.SubPath != key || !m.ReadOnly {
			t.Errorf("%s 挂载应为 SubPath=%s 只读，实际 SubPath=%s ReadOnly=%v", path, key, m.SubPath, m.ReadOnly)
		}
	}

	// 配对校验：只有 Secret 名没有挂载清单（或反之）拒绝渲染
	orphan := validBuildInput()
	orphan.DependencySecretName = "deps-only"
	if _, err := BuildJobSpec(orphan); err == nil {
		t.Fatal("仅配置 DependencySecretName 应被拒绝")
	}
	orphanOnlyMounts := validBuildInput()
	orphanOnlyMounts.DependencyMounts = in.DependencyMounts
	if _, err := BuildJobSpec(orphanOnlyMounts); err == nil {
		t.Fatal("仅配置 DependencyMounts 应被拒绝")
	}

	// 挂载路径越界（不在 /home/user/ 下）拒绝
	escape := validBuildInput()
	escape.DependencySecretName = "deps"
	escape.DependencyMounts = []DependencyMount{{Key: "settings.xml", MountPath: "/root/.m2/settings.xml"}}
	if _, err := BuildJobSpec(escape); err == nil {
		t.Fatal("MountPath 不在 /home/user/ 下应被拒绝")
	}
}

func mountsOf(mounts []corev1.VolumeMount) map[string]string {
	out := map[string]string{}
	for _, m := range mounts {
		out[m.MountPath] = m.Name
	}
	return out
}

func envMap(envs []corev1.EnvVar) map[string]string {
	out := map[string]string{}
	for _, e := range envs {
		out[e.Name] = e.Value
	}
	return out
}

func assertPrivilegedSC(t *testing.T, sc *corev1.SecurityContext, who string) {
	t.Helper()
	if sc == nil {
		t.Fatalf("%s 容器缺少 securityContext", who)
	}
	if sc.Privileged == nil || !*sc.Privileged {
		t.Errorf("%s 容器应为 privileged: true（特权模式实机验证结论）", who)
	}
}

// upstream 模式渲染：init 容器改为下载解包（wget 脚本 + URL 经 env 注入），
// 不再 git clone、不挂 Git 凭证 Secret；主容器与卷不受影响
func TestBuildJobSpecUpstreamSource(t *testing.T) {
	in := validBuildInput()
	in.GitSecretName = ""
	in.SourceArchiveURL = "http://minio:9000/unideploy-workspace/runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz?X-Amz-Signature=abc"
	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	initC := job.Spec.Template.Spec.InitContainers[0]
	script := strings.Join(initC.Args, " ")
	for _, want := range []string{"wget", "tar -xzf", "SOURCE_ARCHIVE_URL"} {
		if !strings.Contains(script, want) {
			t.Errorf("upstream init 脚本缺 %q: %s", want, script)
		}
	}
	if strings.Contains(script, "git clone") {
		t.Errorf("upstream 模式不应出现 git clone: %s", script)
	}
	if len(initC.EnvFrom) != 0 {
		t.Errorf("upstream 模式不应挂 Git 凭证 Secret, got %v", initC.EnvFrom)
	}
	envs := envMap(initC.Env)
	if !strings.Contains(envs["SOURCE_ARCHIVE_URL"], "X-Amz-Signature=abc") {
		t.Errorf("下载 URL 应经 env 完整注入, got %q", envs["SOURCE_ARCHIVE_URL"])
	}
	// 主容器构建逻辑不变
	main := job.Spec.Template.Spec.Containers[0]
	if !strings.Contains(strings.Join(main.Args, " "), "dockerfile.v0") {
		t.Error("upstream 模式主容器构建参数不应变化")
	}
}

// git 模式（SourceArchiveURL 空）渲染保持原状：git clone 脚本 + Secret envFrom
func TestBuildJobSpecGitModeUnchanged(t *testing.T) {
	job, err := BuildJobSpec(validBuildInput())
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	initC := job.Spec.Template.Spec.InitContainers[0]
	script := strings.Join(initC.Args, " ")
	if !strings.Contains(script, "git clone") || strings.Contains(script, "wget") {
		t.Errorf("git 模式 init 脚本应保持克隆逻辑: %s", script)
	}
	if len(initC.EnvFrom) != 1 || initC.EnvFrom[0].SecretRef.Name != "gitcred-test" {
		t.Errorf("git 模式应挂 Git 凭证 Secret, got %v", initC.EnvFrom)
	}
}

// 校验：GitSecretName 与 SourceArchiveURL 双空拒绝；upstream 模式 GitSecretName 可空
func TestBuildJobSpecSourceValidation(t *testing.T) {
	in := validBuildInput()
	in.GitSecretName = ""
	if _, err := BuildJobSpec(in); err == nil || !strings.Contains(err.Error(), "必须配置其一") {
		t.Errorf("双空应拒绝, got %v", err)
	}
	in.SourceArchiveURL = "http://minio:9000/x"
	if _, err := BuildJobSpec(in); err != nil {
		t.Errorf("upstream 模式 GitSecretName 留空应合法, got %v", err)
	}
}
