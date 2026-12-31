package executors

import (
	"context"
	"encoding/json"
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

const murphySecSecretSuffix = "murphysec"

var murphyReportURLRe = regexp.MustCompile(`https?://[^\s"'<>]+`)

// MurphySecExecutor 墨菲安全开源组件 SCA 依赖漏洞扫描执行器：
// 拉起标准化 unideploy-scanner-murphysec:v1 容器，通过短期 Secret 注入 MPS_CLI_SERVER 与 API_TOKEN（不进命令行），
// 执行 dfscan . --no-cache --no-wait 并将报告链接输出至 MURPHYSEC_REPORT_URL。
type MurphySecExecutor struct {
	deps SecurityExecutorDeps
}

var (
	_ pipeline.TaskExecutor     = (*MurphySecExecutor)(nil)
	_ pipeline.ResourceCanceler = (*MurphySecExecutor)(nil)
)

func NewMurphySecExecutor(deps SecurityExecutorDeps) *MurphySecExecutor {
	return &MurphySecExecutor{deps: deps}
}

func (e *MurphySecExecutor) Type() string { return model.NodeTypeMurphySecScan }

func (e *MurphySecExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	client, jobName, err := e.deps.Resolver.Client(ctx, externalRef)
	if err != nil {
		tc.WriteLog("回收墨菲安全扫描 Job 失败（解析构建集群）: " + err.Error())
		return
	}
	deleteJobOnCancel(ctx, client, jobName, tc, "墨菲安全组件扫描")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := client.DeleteJobSecrets(sctx, jobName, murphySecSecretSuffix); err != nil {
		tc.WriteLog("回收墨菲安全临时 Secret 失败: " + err.Error())
	}
}

func (e *MurphySecExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	policy := ResolveScanPolicy(tc.Node.Config)
	if e.deps.WorkspaceStore == nil || !e.deps.WorkspaceStore.Enabled() {
		return fmt.Errorf("平台未配置工作区对象存储（S3_ENDPOINT / S3_BUCKET_WORKSPACE），墨菲安全扫描节点不可用")
	}

	wsRef := strings.TrimSpace(tc.Variables["WORKSPACE_REF"])
	if wsRef == "" {
		wsRef = strings.TrimSpace(tc.Variables["COMPILED_WORKSPACE_REF"])
	}
	if wsRef == "" {
		return fmt.Errorf("缺少上游源码工作区引用 WORKSPACE_REF（请先连接 git_clone 节点）")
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
		serverURL = strings.TrimSpace(secCfg.MurphySec.ServerURL)
	}
	serverURL = strings.TrimRight(serverURL, "/")
	apiToken := configStr(tc.Node.Config, "api_token")
	if apiToken == "" {
		apiToken = strings.TrimSpace(secCfg.MurphySec.APIToken)
	}
	if serverURL == "" || apiToken == "" {
		msg := "平台尚未在「系统设置 → 安全扫描集成」配置墨菲安全服务端地址或 API Token"
		tc.ReportOutput("MURPHYSEC_STATUS", "unconfigured")
		if serverURL != "" {
			tc.ReportOutput("MURPHYSEC_REPORT_URL", serverURL)
		}
		if policy == "enforcing" {
			return fmt.Errorf("%s（当前节点为阻断策略 enforcing，拒绝放行）", msg)
		}
		return pipeline.NewAdvisoryWarning(msg+"，本次按旁路策略记为告警放行", nil)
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
	projectName := configStr(tc.Node.Config, "project_name")
	if projectName == "" {
		projectName = appName
	} else if strings.Contains(projectName, "${") {
		if expanded, eerr := ExpandVars(projectName, tc.Variables); eerr == nil {
			projectName = expanded
		}
	}
	if projectName == "" {
		projectName = "unideploy-app"
	}

	projectsName := configStr(tc.Node.Config, "projects_name")
	if projectsName == "" {
		projectsName = DeriveMurphyProjectsGroup(gitRepo, secCfg.MurphySec.DefaultProjectsName)
	}
	gitRef := pipeline.EffectiveGitRef(tc.Variables)
	if gitRef == "" {
		gitRef = "master"
	}
	extraPayload, _ := json.Marshal(map[string]any{
		"subtask_extra": map[string]string{
			"user":   run.TriggeredBy,
			"tag":    strings.TrimSpace(tc.Variables["TAG"]),
			"commit": strings.TrimSpace(tc.Variables["GIT_COMMIT"]),
			"run_id": run.ID,
		},
	})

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
		return fmt.Errorf("生成源码工作区下载签名失败: %w", err)
	}
	mavenSettingsXML, err := resolveMavenSettingsXML(ctx, e.deps.BuildCreds, tc.Node.Config, run.Pipeline)
	if err != nil {
		return err
	}

	scannerImage := configStr(tc.Node.Config, "scanner_image")
	if scannerImage == "" {
		scannerImage = secCfg.MurphySec.ScannerImage
	}
	timeoutSec := int64(secCfg.MurphySec.TimeoutMinutes * 60)
	if timeoutSec <= 0 {
		timeoutSec = 900
	}

	jobName := "mps-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, murphySecSecretSuffix)
	secretData := map[string][]byte{
		"WS_DOWNLOAD_URL": []byte(wsDownloadURL),
		"MPS_CLI_SERVER":  []byte(serverURL),
		"API_TOKEN":       []byte(apiToken),
	}
	if mavenSettingsXML != "" {
		secretData["settings.xml"] = []byte(mavenSettingsXML)
	}
	if err := client.CreateSecret(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   secretName,
			Labels: native.BuildResourceLabels(tc.Node.PipelineID, tc.RunID.String()),
		},
		Type: corev1.SecretTypeOpaque,
		Data: secretData,
	}); err != nil {
		return fmt.Errorf("创建墨菲安全临时 Secret 失败: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收墨菲安全临时 Secret 失败: " + err.Error())
		}
	}()

	job := buildMurphySecJobSpec(murphySecJobInput{
		name:             jobName,
		namespace:        client.Namespace(),
		pipelineID:       tc.Node.PipelineID,
		runID:            tc.RunID.String(),
		secretName:       secretName,
		image:            scannerImage,
		deadlineSec:      timeoutSec,
		projectName:      projectName,
		projectsName:     projectsName,
		branch:           gitRef,
		extraDataJSON:    string(extraPayload),
		allowInsecureTLS: secCfg.MurphySec.AllowInsecureTLS,
		hasMavenSettings: mavenSettingsXML != "",
		deepScan:         configBoolLoose(tc.Node.Config, "deep_scan", false),
	})
	if err := client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建墨菲安全扫描 Job 失败: %w", err)
	}
	if err := client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("关联墨菲安全 Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(native.Locator(envID, jobName))
	tc.WriteLog(fmt.Sprintf("墨菲安全扫描 Job 已创建: %s（project=%s，group=%s，branch=%s）", jobName, projectName, projectsName, gitRef))

	var (
		urlMu        sync.Mutex
		capturedURL  string
		lastErrLine  string
	)
	onLine := func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lower := strings.ToLower(trimmed)
			if strings.Contains(lower, "error") || strings.Contains(lower, "fail") || strings.Contains(trimmed, "失败") || strings.Contains(trimmed, "错误") {
				urlMu.Lock()
				lastErrLine = trimmed
				urlMu.Unlock()
			}
		}
		for _, match := range murphyReportURLRe.FindAllString(line, -1) {
			if strings.HasPrefix(match, serverURL) {
				urlMu.Lock()
				capturedURL = match
				urlMu.Unlock()
			}
		}
	}
	watchErr := watchJobWithCapture(ctx, client, jobName, tc, "墨菲安全组件扫描", onLine)
	urlMu.Lock()
	reportURL := capturedURL
	errHint := lastErrLine
	urlMu.Unlock()
	if reportURL == "" {
		reportURL = serverURL
	}
	tc.ReportOutput("MURPHYSEC_REPORT_URL", reportURL)
	if watchErr != nil {
		if ctx.Err() != nil {
			return watchErr
		}
		tc.ReportOutput("MURPHYSEC_STATUS", "warning")
		if policy == "enforcing" {
			return watchErr
		}
		warnMsg := "墨菲安全扫描执行异常或检出开源组件风险，请核查节点日志与墨菲安全控制台"
		if errHint != "" {
			warnMsg += "；日志摘录：" + errHint
		}
		return pipeline.NewAdvisoryWarning(warnMsg, watchErr)
	}
	tc.ReportOutput("MURPHYSEC_STATUS", "ok")
	tc.WriteLog("墨菲安全组件扫描完成，看板地址: " + reportURL)
	return nil
}

type murphySecJobInput struct {
	name             string
	namespace        string
	pipelineID       string
	runID            string
	secretName       string
	image            string
	deadlineSec      int64
	projectName      string
	projectsName     string
	branch           string
	extraDataJSON    string
	allowInsecureTLS bool
	hasMavenSettings bool
	deepScan         bool
}

func renderMurphySecScript(in murphySecJobInput) string {
	var args []string
	args = append(args, "/usr/bin/murphysec", "dfscan", "/workspace",
		"--project-name", shQuote(in.projectName),
		"--projects-name", shQuote(in.projectsName),
		"--branch", shQuote(in.branch),
		"--extra-data", shQuote(in.extraDataJSON),
		"--no-cache", "--no-wait")
	if in.deepScan {
		args = append(args, "--deep")
	}
	if in.allowInsecureTLS {
		args = append(args, "-x")
	}
	if in.hasMavenSettings {
		args = append(args, "--maven-settings", "/tmp/ud-m2-settings/settings.xml")
	}

	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("echo '[MurphySec] 正在拉取源码工作区...'\n")
	b.WriteString("/opt/unideploy-tools/ud-transfer get \"$WS_DOWNLOAD_URL\" /tmp/ws.tar.gz\n")
	b.WriteString("mkdir -p /workspace && tar -xzf /tmp/ws.tar.gz -C /workspace && rm -f /tmp/ws.tar.gz\n")
	b.WriteString("cd /workspace\n")
	b.WriteString("echo '[MurphySec] 开始执行开源组件依赖扫描...'\n")
	b.WriteString(strings.Join(args, " ") + "\n")
	return b.String()
}

func buildMurphySecJobSpec(in murphySecJobInput) *batchv1.Job {
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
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
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "m2-settings",
			MountPath: "/tmp/ud-m2-settings",
			ReadOnly:  true,
		})
	}

	envVars := make([]corev1.EnvVar, 0, 3)
	for _, k := range []string{"WS_DOWNLOAD_URL", "MPS_CLI_SERVER", "API_TOKEN"} {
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
			ActiveDeadlineSeconds:   int64Ptr(in.deadlineSec),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					Volumes:                      volumes,
					Containers: []corev1.Container{{
						Name:            shellContainerName,
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", renderMurphySecScript(in)},
						Env:             envVars,
						VolumeMounts:    mounts,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("250m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("1"),
								corev1.ResourceMemory: resource.MustParse("2Gi"),
							},
						},
					}},
				},
			},
		},
	}
}
