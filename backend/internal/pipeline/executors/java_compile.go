package executors

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/storage"
)

const (
	javaCompileSecretSuffix = "javacompile"
	javaCompileDeadline     = int64(2700) // 45min 覆盖大型多模块 Maven 编译 + CodeQL 采集
)

var (
	javaResolvedJarPathRe = regexp.MustCompile(`^UD_RESOLVED_JAR_PATH=(.+)$`)
	javaCodeQLUploadedRe  = regexp.MustCompile(`^UD_CODEQL_DB_UPLOADED=true$`)
	javaCodeQLFallbackRe  = regexp.MustCompile(`^UD_CODEQL_DB_FALLBACK=1$`)
)

// JavaCompileExecutor Java 编译与无侵入 CodeQL 数据库采集节点：
// 通过 initContainer（unideploy-codeql-bundle）将静态 ud-transfer 与 CodeQL CLI 注入 EmptyDir，
// 主容器可自由选用任意 JDK8/11/17/21 Maven 编译镜像而无需在镜像中预装 CodeQL。
// 产出 COMPILED_WORKSPACE_REF（供下游 BuildKit / SonarQube 直接复用，免二次编译）、
// JAR_PATH（供 SonarQube 定位字节码）及按需产出的 CODEQL_DB_REF（供下游 codeql_scan 分析）。
type JavaCompileExecutor struct {
	deps SecurityExecutorDeps
}

var (
	_ pipeline.TaskExecutor     = (*JavaCompileExecutor)(nil)
	_ pipeline.ResourceCanceler = (*JavaCompileExecutor)(nil)
)

func NewJavaCompileExecutor(deps SecurityExecutorDeps) *JavaCompileExecutor {
	return &JavaCompileExecutor{deps: deps}
}

func (e *JavaCompileExecutor) Type() string { return model.NodeTypeJavaCompile }

func (e *JavaCompileExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	client, jobName, err := e.deps.Resolver.Client(ctx, externalRef)
	if err != nil {
		tc.WriteLog("回收 Java 编译 Job 失败（解析构建集群）: " + err.Error())
		return
	}
	deleteJobOnCancel(ctx, client, jobName, tc, "Java 编译")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := client.DeleteJobSecrets(sctx, jobName, javaCompileSecretSuffix); err != nil {
		tc.WriteLog("回收 Java 编译临时 Secret 失败: " + err.Error())
	}
}

func (e *JavaCompileExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	if e.deps.WorkspaceStore == nil || !e.deps.WorkspaceStore.Enabled() {
		return fmt.Errorf("平台未配置工作区对象存储（S3_ENDPOINT / S3_BUCKET_WORKSPACE），java_compile 节点不可用")
	}
	wsRef := strings.TrimSpace(tc.Variables["WORKSPACE_REF"])
	if wsRef == "" {
		return fmt.Errorf("缺少上游源码工作区 WORKSPACE_REF（请先连接 git_clone 节点）")
	}
	if err := storage.ValidateObjectKey(wsRef); err != nil {
		return fmt.Errorf("上游 WORKSPACE_REF 非法: %w", err)
	}

	run, err := e.deps.Runs.FindRunByID(ctx, tc.RunID.String())
	if err != nil {
		return fmt.Errorf("加载运行记录失败: %w", err)
	}
	if run.Pipeline == nil {
		return fmt.Errorf("运行记录缺失流水线配置")
	}
	secCfg, err := e.deps.Settings.LoadSecurityScannersSettings(ctx)
	if err != nil {
		return fmt.Errorf("加载全局安全扫描配置失败: %w", err)
	}
	envID, err := e.deps.Provider.BuildEnvID(ctx, run.Pipeline)
	if err != nil {
		return err
	}
	client, err := e.deps.Resolver.ClientForEnvID(ctx, envID)
	if err != nil {
		return fmt.Errorf("构建集群凭证未就绪: %w", err)
	}

	mavenImage := configStr(tc.Node.Config, "maven_image")
	if mavenImage == "" {
		mavenImage = secCfg.CodeQL.DefaultMavenImage
	}
	compileCmd := configStr(tc.Node.Config, "compile_cmd")
	if compileCmd == "" {
		compileCmd = "mvn clean package -Dmaven.test.skip=true -B"
	} else if strings.Contains(compileCmd, "${") {
		expanded, eerr := ExpandVars(compileCmd, tc.Variables)
		if eerr != nil {
			return eerr
		}
		compileCmd = expanded
	}
	jarPath := configStr(tc.Node.Config, "jar_path")
	jarName := configStr(tc.Node.Config, "jar_name")
	jarPattern := configStr(tc.Node.Config, "jar_pattern")
	policy := ResolveScanPolicy(tc.Node.Config)

	enableCodeQL, codeqlReason := pipeline.ShouldEnableCodeQL(tc.Node.Config, tc.Variables)
	if !configBoolLoose(tc.Node.Config, "collect_codeql_db", true) {
		enableCodeQL = false
		codeqlReason = "节点显式关闭了编译期 CodeQL 数据库采集 (collect_codeql_db=false)"
	}
	tc.WriteLog("CodeQL 编译采集策略: " + codeqlReason)

	wsDownloadURL, err := e.deps.WorkspaceStore.PresignGetObjectTTL(ctx, wsRef, upstreamDownloadTTL)
	if err != nil {
		return fmt.Errorf("生成源码工作区下载签名失败: %w", err)
	}
	compiledKey := pipeline.CompiledWorkspaceObjectKey(tc.RunID, tc.NodeRunID)
	compiledUploadURL, err := e.deps.WorkspaceStore.PresignPutObject(ctx, compiledKey)
	if err != nil {
		return fmt.Errorf("生成编译工作区上传签名失败: %w", err)
	}
	var codeqlDBKey, codeqlDBUploadURL string
	if enableCodeQL {
		codeqlDBKey = pipeline.CodeQLDatabaseObjectKey(tc.RunID, tc.NodeRunID)
		codeqlDBUploadURL, err = e.deps.WorkspaceStore.PresignPutObject(ctx, codeqlDBKey)
		if err != nil {
			return fmt.Errorf("生成 CodeQL 数据库上传签名失败: %w", err)
		}
	}

	mavenSettingsXML, err := resolveMavenSettingsXML(ctx, e.deps.BuildCreds, tc.Node.Config, run.Pipeline)
	if err != nil {
		return err
	}

	jobName := "javac-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, javaCompileSecretSuffix)
	secretData := map[string][]byte{
		"WS_DOWNLOAD_URL":     []byte(wsDownloadURL),
		"COMPILED_UPLOAD_URL": []byte(compiledUploadURL),
	}
	if codeqlDBUploadURL != "" {
		secretData["CODEQL_DB_UPLOAD_URL"] = []byte(codeqlDBUploadURL)
	}
	if mavenSettingsXML != "" {
		secretData["settings.xml"] = []byte(mavenSettingsXML)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   secretName,
			Labels: native.BuildResourceLabels(tc.Node.PipelineID, tc.RunID.String()),
		},
		Type: corev1.SecretTypeOpaque,
		Data: secretData,
	}
	if err := client.CreateSecret(ctx, secret); err != nil {
		return fmt.Errorf("创建 Java 编译临时 Secret 失败: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收 Java 编译临时 Secret 失败: " + err.Error())
		}
	}()

	job := buildJavaCompileJobSpec(javaCompileJobInput{
		name:               jobName,
		namespace:          client.Namespace(),
		pipelineID:         tc.Node.PipelineID,
		runID:              tc.RunID.String(),
		secretName:         secretName,
		bundleImage:        secCfg.CodeQL.BundleImage,
		mavenImage:         mavenImage,
		compileCmd:         compileCmd,
		hasMavenSettings:   mavenSettingsXML != "",
		mavenCacheHostPath: secCfg.CodeQL.MavenCacheHostPath,
		enableCodeQL:       enableCodeQL,
		policy:             policy,
		jarPath:            jarPath,
		jarName:            jarName,
		jarPattern:         jarPattern,
		variables:          tc.Variables,
	})
	if err := client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建 Java 编译 Job 失败: %w", err)
	}
	if err := client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("关联 Java 编译 Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(native.Locator(envID, jobName))
	tc.WriteLog(fmt.Sprintf("Java 编译 Job 已创建: %s（maven_image=%s，codeql=%v）", jobName, mavenImage, enableCodeQL))

	var (
		mu              sync.Mutex
		resolvedJarPath string
		dbUploaded      bool
		dbFallback      bool
	)
	onLine := func(line string) {
		trimmed := strings.TrimSpace(line)
		if m := javaResolvedJarPathRe.FindStringSubmatch(trimmed); m != nil {
			mu.Lock()
			resolvedJarPath = strings.TrimSpace(m[1])
			mu.Unlock()
		} else if javaCodeQLUploadedRe.MatchString(trimmed) {
			mu.Lock()
			dbUploaded = true
			mu.Unlock()
		} else if javaCodeQLFallbackRe.MatchString(trimmed) {
			mu.Lock()
			dbFallback = true
			mu.Unlock()
		}
	}
	if err := watchJobWithCapture(ctx, client, jobName, tc, "Java 编译", onLine); err != nil {
		return err
	}

	mu.Lock()
	finalJarPath := resolvedJarPath
	finalDBUploaded := dbUploaded
	finalDBFallback := dbFallback
	mu.Unlock()

	if finalJarPath == "" {
		if jarPath != "" {
			finalJarPath = jarPath
		} else {
			finalJarPath = "target"
		}
	}
	tc.ReportOutput("COMPILED_WORKSPACE_REF", compiledKey)
	tc.ReportOutput("JAR_PATH", finalJarPath)
	if finalDBUploaded && codeqlDBKey != "" {
		tc.ReportOutput("CODEQL_DB_REF", codeqlDBKey)
		tc.ReportOutput("CODEQL_ENABLED", "true")
		tc.WriteLog("CodeQL 数据库已打包归档: " + codeqlDBKey)
	} else {
		tc.ReportOutput("CODEQL_ENABLED", "false")
	}

	if finalDBFallback && policy == "advisory" {
		return pipeline.NewAdvisoryWarning("CodeQL 编译期数据库采集异常，已自动降级完成普通 Maven 编译（后续镜像构建与部署不受影响）", nil)
	}
	return nil
}

type javaCompileJobInput struct {
	name               string
	namespace          string
	pipelineID         string
	runID              string
	secretName         string
	bundleImage        string
	mavenImage         string
	compileCmd         string
	hasMavenSettings   bool
	mavenCacheHostPath string
	enableCodeQL       bool
	policy             string
	jarPath            string
	jarName            string
	jarPattern         string
	variables          map[string]string
}

func renderJavaCompileInitScript(enableCodeQL bool) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("cp /opt/unideploy-tools/ud-transfer /ud-tools/ud-transfer\n")
	b.WriteString("chmod +x /ud-tools/ud-transfer\n")
	if enableCodeQL {
		b.WriteString("echo '[init] 正在注入无侵入 CodeQL CLI 工具链...'\n")
		b.WriteString("cp -a /opt/codeql /ud-tools/codeql\n")
		b.WriteString("chmod +x /ud-tools/codeql/codeql\n")
	}
	b.WriteString("echo '[init] 正在拉取源码工作区...'\n")
	b.WriteString("/ud-tools/ud-transfer get \"$WS_DOWNLOAD_URL\" /tmp/ws.tar.gz\n")
	b.WriteString("tar -xzf /tmp/ws.tar.gz -C /workspace\n")
	b.WriteString("rm -f /tmp/ws.tar.gz\n")
	return b.String()
}

func renderJavaCompileMainScript(in javaCompileJobInput) string {
	effectiveCmd := strings.TrimSpace(in.compileCmd)
	if in.hasMavenSettings && strings.HasPrefix(effectiveCmd, "mvn ") &&
		!strings.Contains(effectiveCmd, " -s ") && !strings.Contains(effectiveCmd, "--settings") {
		effectiveCmd = "mvn -s /tmp/ud-m2-settings/settings.xml " + strings.TrimPrefix(effectiveCmd, "mvn ")
	}
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("cd /workspace\n")
	b.WriteString("COMPILE_CMD=" + shQuote(effectiveCmd) + "\n")
	if in.enableCodeQL {
		b.WriteString("export LGTM_INDEX_XML_MODE=all\n")
		b.WriteString("echo '[Java 编译] 启动 CodeQL 无侵入编译数据库采集...'\n")
		b.WriteString("if /ud-tools/codeql/codeql database create /tmp/codeql-db --language=java --source-root=/workspace --overwrite --command=\"$COMPILE_CMD\"; then\n")
		b.WriteString("  tar -czf /tmp/codeql-db.tar.gz -C /tmp/codeql-db .\n")
		b.WriteString("  /ud-tools/ud-transfer put /tmp/codeql-db.tar.gz \"$CODEQL_DB_UPLOAD_URL\"\n")
		b.WriteString("  rm -rf /tmp/codeql-db /tmp/codeql-db.tar.gz\n")
		b.WriteString("  echo 'UD_CODEQL_DB_UPLOADED=true'\n")
		if in.policy == "enforcing" {
			b.WriteString("else\n")
			b.WriteString("  echo '[失败] 阻断策略下 CodeQL 编译数据库采集失败' >&2\n")
			b.WriteString("  exit 1\n")
			b.WriteString("fi\n")
		} else {
			b.WriteString("else\n")
			b.WriteString("  echo '[告警] CodeQL 编译数据库采集失败，自动降级执行标准 Maven 编译以确保正常发版'\n")
			b.WriteString("  rm -rf /tmp/codeql-db\n")
			b.WriteString("  echo 'UD_CODEQL_DB_FALLBACK=1'\n")
			b.WriteString("  sh -c \"$COMPILE_CMD\"\n")
			b.WriteString("fi\n")
		}
	} else {
		b.WriteString("echo '[Java 编译] 执行 Maven 构建...'\n")
		b.WriteString("sh -c \"$COMPILE_CMD\"\n")
	}

	// 解析产物目录（兼容单模块 target 与多模块 module/target）及可选 app.jar 归集
	b.WriteString("JAR_PATH_CFG=" + shQuote(strings.TrimSpace(in.jarPath)) + "\n")
	b.WriteString("JAR_NAME_CFG=" + shQuote(strings.TrimSpace(in.jarName)) + "\n")
	b.WriteString("JAR_PATTERN_CFG=" + shQuote(strings.TrimSpace(in.jarPattern)) + "\n")
	b.WriteString(`if [ -n "$JAR_PATH_CFG" ]; then
  RESOLVED_JAR_PATH="$JAR_PATH_CFG"
elif [ -d "target/classes" ]; then
  RESOLVED_JAR_PATH="target"
else
  FIRST_CLASSES=$(find . -maxdepth 4 -type d -path "*/target/classes" 2>/dev/null | head -n 1 | sed 's#^\./##; s#/classes$##')
  RESOLVED_JAR_PATH="${FIRST_CLASSES:-target}"
fi
echo "UD_RESOLVED_JAR_PATH=$RESOLVED_JAR_PATH"
if [ -n "$JAR_NAME_CFG" ] && [ -f "$RESOLVED_JAR_PATH/$JAR_NAME_CFG" ]; then
  cp -f "$RESOLVED_JAR_PATH/$JAR_NAME_CFG" /workspace/app.jar
elif [ -n "$JAR_PATTERN_CFG" ]; then
  MATCHED_JAR=$(find "$RESOLVED_JAR_PATH" -maxdepth 1 -type f -name "$JAR_PATTERN_CFG" ! -name "*-sources.jar" ! -name "*-javadoc.jar" ! -name "*.original" 2>/dev/null | head -n 1)
  if [ -n "$MATCHED_JAR" ]; then cp -f "$MATCHED_JAR" /workspace/app.jar; fi
fi
chmod -R u+rwX,go+rX /workspace
tar -czf /tmp/compiled-ws.tar.gz --exclude=.git --exclude=.codeql-db --exclude=.m2 -C /workspace .
/ud-tools/ud-transfer put /tmp/compiled-ws.tar.gz "$COMPILED_UPLOAD_URL"
rm -f /tmp/compiled-ws.tar.gz
`)
	return b.String()
}

func buildJavaCompileJobSpec(in javaCompileJobInput) *batchv1.Job {
	volumes := []corev1.Volume{
		{Name: "workspace", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "ud-tools", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	if in.mavenCacheHostPath != "" {
		hpType := corev1.HostPathDirectoryOrCreate
		volumes = append(volumes, corev1.Volume{
			Name: "m2-cache",
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: in.mavenCacheHostPath,
					Type: &hpType,
				},
			},
		})
	} else {
		volumes = append(volumes, corev1.Volume{
			Name:         "m2-cache",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
	}

	mainMounts := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/workspace"},
		{Name: "ud-tools", MountPath: "/ud-tools", ReadOnly: true},
		{Name: "m2-cache", MountPath: "/root/.m2/repository"},
	}
	if in.hasMavenSettings {
		volumes = append(volumes, corev1.Volume{
			Name: "m2-settings",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: in.secretName,
					Items:      []corev1.KeyToPath{{Key: "settings.xml", Path: "settings.xml"}},
				},
			},
		})
		mainMounts = append(mainMounts, corev1.VolumeMount{
			Name:      "m2-settings",
			MountPath: "/tmp/ud-m2-settings",
			ReadOnly:  true,
		})
	}

	reqCPU, reqMem, limCPU, limMem := "500m", "1Gi", "2", "4Gi"
	var reqEph, limEph string
	if in.enableCodeQL {
		reqCPU, reqMem, limCPU, limMem = "1", "2Gi", "2", "6Gi"
		reqEph, limEph = "2Gi", "16Gi"
	}
	res := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(reqCPU),
			corev1.ResourceMemory: resource.MustParse(reqMem),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(limCPU),
			corev1.ResourceMemory: resource.MustParse(limMem),
		},
	}
	if reqEph != "" {
		res.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse(reqEph)
		res.Limits[corev1.ResourceEphemeralStorage] = resource.MustParse(limEph)
	}

	secretEnvKeys := []string{"COMPILED_UPLOAD_URL"}
	if in.enableCodeQL {
		secretEnvKeys = append(secretEnvKeys, "CODEQL_DB_UPLOAD_URL")
	}
	mainEnv := buildEnv(in.variables)
	for _, k := range secretEnvKeys {
		mainEnv = append(mainEnv, corev1.EnvVar{
			Name: k,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: in.secretName},
					Key:                  k,
				},
			},
		})
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.name,
			Namespace: in.namespace,
			Labels:    native.BuildResourceLabels(in.pipelineID, in.runID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   int64Ptr(javaCompileDeadline),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					// initContainer（codeql-bundle）以非 root UID/GID 10001 运行，需设置 FSGroup 使 EmptyDir（/workspace、/ud-tools）对其可写
					SecurityContext: &corev1.PodSecurityContext{
						FSGroup: int64Ptr(10001),
					},
					Volumes: volumes,
					InitContainers: []corev1.Container{{
						Name:            "prepare-tools",
						Image:           in.bundleImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", renderJavaCompileInitScript(in.enableCodeQL)},
						Env: []corev1.EnvVar{{
							Name: "WS_DOWNLOAD_URL",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: in.secretName},
									Key:                  "WS_DOWNLOAD_URL",
								},
							},
						}},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "workspace", MountPath: "/workspace"},
							{Name: "ud-tools", MountPath: "/ud-tools"},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("200m"),
								corev1.ResourceMemory: resource.MustParse("256Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("1"),
								corev1.ResourceMemory: resource.MustParse("2Gi"),
							},
						},
					}},
					Containers: []corev1.Container{{
						Name:            shellContainerName,
						Image:           in.mavenImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						WorkingDir:      "/workspace",
						Command:         []string{"/bin/sh", "-c", renderJavaCompileMainScript(in)},
						Env:             mainEnv,
						VolumeMounts:    mainMounts,
						Resources:       res,
					}},
				},
			},
		},
	}
}
