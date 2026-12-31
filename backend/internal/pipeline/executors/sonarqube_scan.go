package executors

import (
	"context"
	"fmt"
	"net/url"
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
	sonarQubeSecretSuffix = "sonarqube"
	sonarQubeDeadline     = int64(1800) // 30min
)

var sonarQualityGateLineRe = regexp.MustCompile(`QUALITY GATE STATUS:\s*([A-Z_]+)`)

// SonarQubeExecutor SonarQube 代码质量与技术债扫描执行器：
// 支持 Java（自动关联 COMPILED_WORKSPACE_REF / BYTECODE_REF 与 JAR_PATH 字节码）与前端项目，
// 当上游存在 CodeQL 产出的 SARIF_ARTIFACT_KEY 时自动拉取并挂载 -Dsonar.sarifReportPaths，
// 并按原 Jenkins 公式自动派生 ProjectKey 以无缝延续历史质量趋势线。
type SonarQubeExecutor struct {
	deps SecurityExecutorDeps
}

var (
	_ pipeline.TaskExecutor     = (*SonarQubeExecutor)(nil)
	_ pipeline.ResourceCanceler = (*SonarQubeExecutor)(nil)
)

func NewSonarQubeExecutor(deps SecurityExecutorDeps) *SonarQubeExecutor {
	return &SonarQubeExecutor{deps: deps}
}

func (e *SonarQubeExecutor) Type() string { return model.NodeTypeSonarQubeScan }

func (e *SonarQubeExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	client, jobName, err := e.deps.Resolver.Client(ctx, externalRef)
	if err != nil {
		tc.WriteLog("回收 SonarQube 扫描 Job 失败（解析构建集群）: " + err.Error())
		return
	}
	deleteJobOnCancel(ctx, client, jobName, tc, "SonarQube 代码质量扫描")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := client.DeleteJobSecrets(sctx, jobName, sonarQubeSecretSuffix); err != nil {
		tc.WriteLog("回收 SonarQube 临时 Secret 失败: " + err.Error())
	}
}

func (e *SonarQubeExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	policy := ResolveScanPolicy(tc.Node.Config)
	if e.deps.WorkspaceStore == nil || !e.deps.WorkspaceStore.Enabled() {
		return fmt.Errorf("平台未配置工作区对象存储（S3_ENDPOINT / S3_BUCKET_WORKSPACE），SonarQube 扫描节点不可用")
	}

	wsRef := strings.TrimSpace(tc.Variables["COMPILED_WORKSPACE_REF"])
	if wsRef == "" {
		wsRef = strings.TrimSpace(tc.Variables["WORKSPACE_REF"])
	}
	if wsRef == "" {
		return fmt.Errorf("缺少上游工作区引用 COMPILED_WORKSPACE_REF / WORKSPACE_REF（请先连接 git_clone 或 java_compile 节点）")
	}
	if err := storage.ValidateObjectKey(wsRef); err != nil {
		return fmt.Errorf("上游工作区引用非法: %w", err)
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

	serverURL := configStr(tc.Node.Config, "server_url")
	if serverURL == "" {
		serverURL = strings.TrimSpace(secCfg.SonarQube.ServerURL)
	}
	serverURL = strings.TrimRight(serverURL, "/")
	sonarToken := configStr(tc.Node.Config, "token")
	if sonarToken == "" {
		sonarToken = strings.TrimSpace(secCfg.SonarQube.Token)
	}

	var appName, gitRepo string
	if e.deps.Apps != nil && run.Pipeline.ApplicationID != "" {
		if app, aerr := e.deps.Apps.FindByID(ctx, run.Pipeline.ApplicationID); aerr == nil && app != nil {
			appName = strings.TrimSpace(app.Name)
			gitRepo = strings.TrimSpace(app.GitRepo)
		}
	}
	if appName == "" {
		appName = strings.TrimSpace(run.ApplicationName)
	}

	projectKey := configStr(tc.Node.Config, "project_key")
	if projectKey != "" && strings.Contains(projectKey, "${") {
		expanded, eerr := ExpandVars(projectKey, tc.Variables)
		if eerr != nil {
			return eerr
		}
		projectKey = expanded
	}
	if projectKey == "" {
		projectKey = DeriveSonarProjectKey(gitRepo, appName)
	}
	projectName := configStr(tc.Node.Config, "project_name")
	if projectName == "" {
		projectName = appName
	}
	if projectName == "" {
		projectName = projectKey
	}

	dashboardURL := ""
	if serverURL != "" {
		dashboardURL = serverURL + "/dashboard?id=" + url.QueryEscape(projectKey)
	}
	tc.ReportOutput("SONAR_PROJECT_KEY", projectKey)
	if dashboardURL != "" {
		tc.ReportOutput("SONAR_DASHBOARD_URL", dashboardURL)
	}

	if serverURL == "" || sonarToken == "" {
		msg := "平台尚未在「系统设置 → 安全扫描集成」配置 SonarQube 服务端地址或 Token"
		tc.ReportOutput("SONAR_QUALITY_GATE", "UNCONFIGURED")
		if policy == "enforcing" {
			return fmt.Errorf("%s（当前节点为阻断策略 enforcing，拒绝放行）", msg)
		}
		return pipeline.NewAdvisoryWarning(msg+"，本次按旁路策略记为告警放行", nil)
	}

	envID, err := e.deps.Provider.BuildEnvID(ctx, run.Pipeline)
	if err != nil {
		return err
	}
	client, err := e.deps.Resolver.ClientForEnvID(ctx, envID)
	if err != nil {
		return fmt.Errorf("构建集群凭证未就绪: %w", err)
	}

	wsDownloadURL, err := e.deps.WorkspaceStore.PresignGetObjectTTL(ctx, wsRef, upstreamDownloadTTL)
	if err != nil {
		return fmt.Errorf("生成工作区下载签名失败: %w", err)
	}

	var bytecodeDownloadURL string
	if strings.TrimSpace(tc.Variables["COMPILED_WORKSPACE_REF"]) == "" {
		if bcKey := strings.TrimSpace(tc.Variables["BYTECODE_REF"]); bcKey != "" && storage.ValidateObjectKey(bcKey) == nil {
			if bcURL, berr := e.deps.WorkspaceStore.PresignGetObjectTTL(ctx, bcKey, upstreamDownloadTTL); berr == nil {
				bytecodeDownloadURL = bcURL
			}
		}
	}

	var sarifDownloadURL string
	if sarifKey := strings.TrimSpace(tc.Variables["SARIF_ARTIFACT_KEY"]); sarifKey != "" &&
		e.deps.ReportStore != nil && e.deps.ReportStore.Enabled() && storage.ValidateObjectKey(sarifKey) == nil {
		if sURL, serr := e.deps.ReportStore.PresignGetObjectTTL(ctx, sarifKey, upstreamDownloadTTL); serr == nil {
			sarifDownloadURL = sURL
			tc.WriteLog("检测到上游 CodeQL SARIF 报告，将自动挂载至 SonarQube: " + sarifKey)
		}
	}

	projectType := strings.ToLower(configStr(tc.Node.Config, "project_type"))
	if projectType != "java" && projectType != "frontend" {
		projectType = "auto"
	}
	jarPath := configStr(tc.Node.Config, "jar_path")
	if jarPath == "" {
		jarPath = strings.TrimSpace(tc.Variables["JAR_PATH"])
	}
	waitQualityGate := configBoolLoose(tc.Node.Config, "wait_quality_gate", policy == "enforcing")
	scannerImage := configStr(tc.Node.Config, "scanner_image")
	if scannerImage == "" {
		scannerImage = secCfg.SonarQube.ScannerImage
	}

	jobName := "sonar-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, sonarQubeSecretSuffix)
	secretData := map[string][]byte{
		"WS_DOWNLOAD_URL": []byte(wsDownloadURL),
		"SONAR_HOST_URL":  []byte(serverURL),
		"SONAR_TOKEN":     []byte(sonarToken),
	}
	if bytecodeDownloadURL != "" {
		secretData["BYTECODE_DOWNLOAD_URL"] = []byte(bytecodeDownloadURL)
	}
	if sarifDownloadURL != "" {
		secretData["SARIF_DOWNLOAD_URL"] = []byte(sarifDownloadURL)
	}
	if err := client.CreateSecret(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   secretName,
			Labels: native.BuildResourceLabels(tc.Node.PipelineID, tc.RunID.String()),
		},
		Type: corev1.SecretTypeOpaque,
		Data: secretData,
	}); err != nil {
		return fmt.Errorf("创建 SonarQube 临时 Secret 失败: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收 SonarQube 临时 Secret 失败: " + err.Error())
		}
	}()

	extraArgs, err := parseSafeSonarExtraArgs(configStr(tc.Node.Config, "extra_args"))
	if err != nil {
		return err
	}

	job := buildSonarQubeJobSpec(sonarQubeJobInput{
		name:            jobName,
		namespace:       client.Namespace(),
		pipelineID:      tc.Node.PipelineID,
		runID:           tc.RunID.String(),
		secretName:      secretName,
		image:           scannerImage,
		projectKey:      projectKey,
		projectName:     projectName,
		projectType:     projectType,
		sources:         configStr(tc.Node.Config, "sources"),
		exclusions:      configStr(tc.Node.Config, "exclusions"),
		jarPath:         jarPath,
		extraArgs:       extraArgs,
		waitQualityGate: waitQualityGate,
		hasBytecodeURL:  bytecodeDownloadURL != "",
		hasSarifURL:     sarifDownloadURL != "",
	})
	if err := client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建 SonarQube 扫描 Job 失败: %w", err)
	}
	if err := client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("关联 SonarQube Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(native.Locator(envID, jobName))
	tc.WriteLog(fmt.Sprintf("SonarQube 扫描 Job 已创建: %s（projectKey=%s，type=%s）", jobName, projectKey, projectType))

	var (
		qgMu        sync.Mutex
		qualityGate string
		lastErrLine string
	)
	onLine := func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lower := strings.ToLower(trimmed)
			if strings.Contains(lower, "error:") || strings.Contains(lower, "failed") || strings.Contains(trimmed, "失败") {
				qgMu.Lock()
				lastErrLine = trimmed
				qgMu.Unlock()
			}
		}
		if m := sonarQualityGateLineRe.FindStringSubmatch(line); m != nil {
			qgMu.Lock()
			qualityGate = m[1]
			qgMu.Unlock()
		}
	}
	watchErr := watchJobWithCapture(ctx, client, jobName, tc, "SonarQube 代码质量扫描", onLine)
	qgMu.Lock()
	qg := qualityGate
	errHint := lastErrLine
	qgMu.Unlock()
	if watchErr != nil {
		if ctx.Err() != nil {
			return watchErr
		}
		if qg == "" {
			qg = "WARN"
		}
		tc.ReportOutput("SONAR_QUALITY_GATE", qg)
		if policy == "enforcing" {
			return watchErr
		}
		warnMsg := "SonarQube 扫描异常或质量门禁未通过（ProjectKey=" + projectKey + "），请前往 Sonar 看板核查"
		if errHint != "" {
			warnMsg += "；日志摘录：" + errHint
		}
		return pipeline.NewAdvisoryWarning(warnMsg, watchErr)
	}
	if qg == "" {
		if waitQualityGate {
			qg = "OK"
		} else {
			// advisory 等未等待质量门禁模式不误报 OK，明确标示未等待门禁
			qg = "NOT_WAITED"
		}
	}
	tc.ReportOutput("SONAR_QUALITY_GATE", qg)
	tc.WriteLog("SonarQube 扫描完成，看板地址: " + dashboardURL)
	return nil
}

type sonarQubeJobInput struct {
	name            string
	namespace       string
	pipelineID      string
	runID           string
	secretName      string
	image           string
	projectKey      string
	projectName     string
	projectType     string
	sources         string
	exclusions      string
	jarPath         string
	extraArgs       []string
	waitQualityGate bool
	hasBytecodeURL  bool
	hasSarifURL     bool
}

var sonarExtraDPropRe = regexp.MustCompile(`^-D[A-Za-z0-9_.-]+=[A-Za-z0-9_./:,@*+-]*$`)

// parseSafeSonarExtraArgs 校验并切分 SonarScanner 附加参数：
// 仅允许安全白名单（-Dkey=value 与 -X/-e/--debug），杜绝参数注入与覆盖敏感鉴权项。
func parseSafeSonarExtraArgs(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	tokens := strings.Fields(trimmed)
	args := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if tok == "-X" || tok == "-e" || tok == "--debug" {
			args = append(args, tok)
			continue
		}
		if !sonarExtraDPropRe.MatchString(tok) {
			return nil, fmt.Errorf("SonarQube extra_args 包含非法参数 %q（仅支持 -Dkey=value 或 -X/-e/--debug）", tok)
		}
		lower := strings.ToLower(tok)
		if strings.HasPrefix(lower, "-dsonar.token=") || strings.HasPrefix(lower, "-dsonar.login=") || strings.HasPrefix(lower, "-dsonar.password=") {
			return nil, fmt.Errorf("SonarQube extra_args 禁止覆写敏感认证参数 %q，请改用安全扫描设置或节点凭据", tok)
		}
		args = append(args, tok)
	}
	return args, nil
}

func renderSonarQubeScript(in sonarQubeJobInput) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("echo '[SonarQube] 正在拉取源码工作区...'\n")
	b.WriteString("/opt/unideploy-tools/ud-transfer get \"$WS_DOWNLOAD_URL\" /tmp/ws.tar.gz\n")
	b.WriteString("mkdir -p /workspace && tar -xzf /tmp/ws.tar.gz -C /workspace && rm -f /tmp/ws.tar.gz\n")
	if in.hasBytecodeURL {
		b.WriteString("/opt/unideploy-tools/ud-transfer get \"$BYTECODE_DOWNLOAD_URL\" /tmp/bc.tar.gz\n")
		b.WriteString("tar -xzf /tmp/bc.tar.gz -C /workspace && rm -f /tmp/bc.tar.gz\n")
	}
	if in.hasSarifURL {
		b.WriteString("/opt/unideploy-tools/ud-transfer get \"$SARIF_DOWNLOAD_URL\" /tmp/codeql.sarif\n")
	}
	b.WriteString("cd /workspace\n")
	b.WriteString("PTYPE=" + shQuote(in.projectType) + "\n")
	b.WriteString(`if [ "$PTYPE" = "auto" ]; then
  if [ -f "pom.xml" ] || [ -f "build.gradle" ]; then
    PTYPE="java"
  else
    PTYPE="frontend"
  fi
fi
echo "[SonarQube] 识别工程类型: $PTYPE"
`)
	b.WriteString("SOURCES_CFG=" + shQuote(in.sources) + "\n")
	b.WriteString("EXCLUSIONS_CFG=" + shQuote(in.exclusions) + "\n")
	b.WriteString("JAR_PATH_CFG=" + shQuote(in.jarPath) + "\n")
	b.WriteString("WAIT_QG=" + shQuote(fmt.Sprintf("%v", in.waitQualityGate)) + "\n")
	b.WriteString("HAS_SARIF=" + shQuote(fmt.Sprintf("%v", in.hasSarifURL)) + "\n")
	b.WriteString("PKEY=" + shQuote(in.projectKey) + "\n")
	b.WriteString("PNAME=" + shQuote(in.projectName) + "\n")

	b.WriteString(`set -- sonar-scanner \
  "-Dsonar.projectKey=$PKEY" \
  "-Dsonar.projectName=$PNAME" \
  "-Dsonar.sourceEncoding=UTF-8" \
  "-Dsonar.qualitygate.wait=$WAIT_QG"

if [ "$HAS_SARIF" = "true" ] && [ -s "/tmp/codeql.sarif" ]; then
  set -- "$@" "-Dsonar.sarifReportPaths=/tmp/codeql.sarif"
fi

if [ "$PTYPE" = "java" ]; then
  if [ -n "$JAR_PATH_CFG" ] && [ -d "$JAR_PATH_CFG/classes" ]; then
    BIN_DIR="$JAR_PATH_CFG/classes"
    MOD_DIR=$(dirname "$JAR_PATH_CFG")
  elif [ -d "target/classes" ]; then
    BIN_DIR="target/classes"
    MOD_DIR="."
  else
    ALL_BINS=$(find . -maxdepth 5 -type d -path "*/target/classes" 2>/dev/null | sed 's#^\./##' | paste -sd, -)
    BIN_DIR="$ALL_BINS"
    MOD_DIR="."
  fi
  if [ -n "$SOURCES_CFG" ]; then
    SRC_ARG="$SOURCES_CFG"
  elif [ "$MOD_DIR" != "." ] && [ -d "$MOD_DIR/src/main" ]; then
    SRC_ARG="$MOD_DIR/src/main"
  elif [ -d "src/main" ]; then
    SRC_ARG="src/main"
  else
    ALL_SRCS=$(find . -maxdepth 5 -type d -path "*/src/main" 2>/dev/null | sed 's#^\./##' | paste -sd, -)
    SRC_ARG="${ALL_SRCS:-.}"
  fi
  set -- "$@" "-Dsonar.sources=$SRC_ARG"
  if [ -n "$BIN_DIR" ]; then
    set -- "$@" "-Dsonar.java.binaries=$BIN_DIR"
  else
    mkdir -p /tmp/ud-empty-classes
    set -- "$@" "-Dsonar.java.binaries=/tmp/ud-empty-classes"
    echo "[提示] 未在工作区中发现已编译的 target/classes 目录，已降级为源码级扫描（连接 java_compile 节点可解锁完整字节码规则）"
  fi
  if [ -n "$EXCLUSIONS_CFG" ]; then
    set -- "$@" "-Dsonar.exclusions=$EXCLUSIONS_CFG"
  fi
else
  SRC_ARG="${SOURCES_CFG:-.}"
  EXCL_ARG="${EXCLUSIONS_CFG:-**/node_modules/**,**/dist/**,**/build/**,**/coverage/**,**/.docker-build/**,**/.scannerwork/**}"
  set -- "$@" "-Dsonar.sources=$SRC_ARG" "-Dsonar.exclusions=$EXCL_ARG"
fi
`)
	if len(in.extraArgs) > 0 {
		b.WriteString("set -- \"$@\"")
		for _, arg := range in.extraArgs {
			b.WriteString(" " + shQuote(arg))
		}
		b.WriteString("\n")
	}
	b.WriteString("exec \"$@\"\n")
	return b.String()
}

func buildSonarQubeJobSpec(in sonarQubeJobInput) *batchv1.Job {
	keys := []string{"WS_DOWNLOAD_URL", "SONAR_HOST_URL", "SONAR_TOKEN"}
	if in.hasBytecodeURL {
		keys = append(keys, "BYTECODE_DOWNLOAD_URL")
	}
	if in.hasSarifURL {
		keys = append(keys, "SARIF_DOWNLOAD_URL")
	}
	envVars := make([]corev1.EnvVar, 0, len(keys))
	for _, k := range keys {
		envVars = append(envVars, corev1.EnvVar{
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
			ActiveDeadlineSeconds:   int64Ptr(sonarQubeDeadline),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					Containers: []corev1.Container{{
						Name:            shellContainerName,
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", renderSonarQubeScript(in)},
						Env:             envVars,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("2"),
								corev1.ResourceMemory: resource.MustParse("3Gi"),
							},
						},
					}},
				},
			},
		},
	}
}
