package executors

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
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
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/storage"
)

// git_clone 节点执行参数：浅克隆深度上限与对象键约定
const (
	gitCloneMaxDepth     = 1000
	cloneSecretSuffix    = "gitclone"
	workspaceObjectTarNm = "ws.tar.gz"
	gitCloneDeadline     = int64(1800) // 与其余 Job 超时对齐（30min）
)

// gitRefPattern ref 白名单：分支/Tag 常见字符集，杜绝 ref 进 shell
// （含空白、$、;、--upload-pack= 等注入载荷；脚本内另有引号包裹双保险）
var gitRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// gitCommitLine 脚本固定输出行（stdout 日志）→ GIT_COMMIT 捕获
var gitCommitLine = regexp.MustCompile(`^GIT_COMMIT=([0-9a-f]{7,64})$`)

// GitCloneExecutor 源码克隆节点：集群内拉起 alpine/git 单容器 Job，
// git clone（凭证经 GIT_URL Secret 注入）→ tar 打包（排除 .git）→
// 经 presigned PUT URL 上传对象存储 runs/<runID>/ws.tar.gz。
// 产出 WORKSPACE_REF/GIT_COMMIT/GIT_REF 供下游 buildkit(source=upstream)、
// 安全扫描等节点消费。标准输出/错误实时上报 WriteLog。
// config: git_ref（可选，缺省走触发参数 BRANCH/TAG）、depth（默认 1）、
// submodules（默认 false）
type GitCloneExecutor struct {
	// resolver 按应用绑定环境解析构建集群：克隆 Job 与凭证 Secret
	// 与下游构建节点同集群（ExternalRef 携带环境前缀，取消/日志回源一致）
	resolver *native.Resolver
	runs     *repository.PipelineRepository
	apps     *repository.ApplicationRepository
	provider *service.NativeProvider
	store    *storage.Client
}

// 编译期接口满足性检查
var _ pipeline.TaskExecutor = (*GitCloneExecutor)(nil)

func NewGitCloneExecutor(resolver *native.Resolver, runs *repository.PipelineRepository, provider *service.NativeProvider, store *storage.Client) *GitCloneExecutor {
	return &GitCloneExecutor{resolver: resolver, runs: runs, provider: provider, store: store}
}

// SetApplications 注入应用仓储，用于输出脱敏源码仓地址 GIT_REPO_URL 与应用名 APP_NAME（以及 include_git_dir 清洗 .git/config 远程 URL）
func (e *GitCloneExecutor) SetApplications(apps *repository.ApplicationRepository) {
	e.apps = apps
}

func (e *GitCloneExecutor) Type() string { return "git_clone" }

// CancelExternal 恢复重放路径回收孤儿克隆 Job（统一 Cancel 接口）：
// 重启后 Execute 的 defer 回收已消亡，Job 与凭证 Secret 都要按名补删
func (e *GitCloneExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	client, jobName, err := e.resolver.Client(ctx, externalRef)
	if err != nil {
		tc.WriteLog("回收源码克隆 Job 失败（解析构建集群）: " + err.Error())
		return
	}
	deleteJobOnCancel(ctx, client, jobName, tc, "源码克隆")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := client.DeleteJobSecrets(sctx, jobName, cloneSecretSuffix); err != nil {
		tc.WriteLog("回收克隆凭证 Secret 失败: " + err.Error())
	}
}

// cloneConfig 校验后的节点配置
type cloneConfig struct {
	ref           string // 空 = 仓库默认分支
	depth         int
	submodules    bool
	includeGitDir bool // 保留脱敏后的 .git 目录（供 SonarQube SCM blame 使用，打包前强制剥离 remote OAuth token）
}

func (e *GitCloneExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	if !e.store.Enabled() {
		return fmt.Errorf("平台未配置对象存储（S3_ENDPOINT / S3_ACCESS_KEY / S3_SECRET_KEY / S3_BUCKET_WORKSPACE），git_clone 节点不可用")
	}
	cfg, err := parseCloneConfig(tc.Node.Config, tc.Variables)
	if err != nil {
		return err
	}
	run, err := e.runs.FindRunByID(ctx, tc.RunID.String())
	if err != nil {
		return fmt.Errorf("加载运行记录失败: %w", err)
	}
	if run.Pipeline == nil {
		return fmt.Errorf("运行记录缺失流水线配置")
	}
	envID, err := e.provider.BuildEnvID(ctx, run.Pipeline)
	if err != nil {
		return err
	}
	client, err := e.resolver.ClientForEnvID(ctx, envID)
	if err != nil {
		return fmt.Errorf("构建集群凭证未就绪: %w", err)
	}
	// 与 native 构建同源：仅平台接入 GitLab，URL 含 token 重写
	gitURL, err := e.provider.ResolveGitURL(ctx, run.Pipeline)
	if err != nil {
		return err
	}
	var appName, cleanRepoURL string
	if e.apps != nil && run.Pipeline.ApplicationID != "" {
		if app, aerr := e.apps.FindByID(ctx, run.Pipeline.ApplicationID); aerr == nil && app != nil {
			appName = strings.TrimSpace(app.Name)
			cleanRepoURL = cleanGitRepoURL(app.GitRepo)
		}
	}

	objectKey := pipeline.WorkspaceObjectKey(tc.RunID, tc.NodeRunID)
	uploadURL, err := e.store.PresignPutObject(ctx, objectKey)
	if err != nil {
		return fmt.Errorf("生成工作区上传签名失败: %w", err)
	}

	jobName := "clone-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, cloneSecretSuffix)
	secret := cloneSecretSpec(secretName, tc.Node.PipelineID, tc.RunID.String(), gitURL, uploadURL, cleanRepoURL)
	if err := client.CreateSecret(ctx, secret); err != nil {
		return fmt.Errorf("创建克隆凭证 Secret 失败: %w", err)
	}
	// 终态后回收：ctx 可能已取消，回收走独立 ctx；按名删除避免连带同 run 其他 Secret
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收克隆凭证 Secret 失败: " + err.Error())
		}
	}()

	job := gitCloneJobSpec(gitCloneJobInput{
		name:       jobName,
		namespace:  client.Namespace(),
		pipelineID: tc.Node.PipelineID,
		runID:      tc.RunID.String(),
		secretName: secretName,
		image:      e.provider.GitCloneImage(),
		cfg:        cfg,
	})
	if err := client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建源码克隆 Job 失败: %w", err)
	}
	if err := client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("设置克隆凭证 Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(native.Locator(envID, jobName))
	refDesc := cfg.ref
	if refDesc == "" {
		refDesc = "默认分支"
	}
	tc.WriteLog(fmt.Sprintf("源码克隆 Job 已创建: %s（ref=%s，depth=%d）", jobName, refDesc, cfg.depth))

	// 轮询终态；日志 goroutine 捕获 GIT_COMMIT 行（commitMu 消除日志排空超时时的并发读写竞态）
	var (
		commitMu sync.Mutex
		commit   string
	)
	onLine := func(line string) {
		if m := gitCommitLine.FindStringSubmatch(line); m != nil {
			commitMu.Lock()
			commit = m[1]
			commitMu.Unlock()
		}
	}
	if err := watchJobWithCapture(ctx, client, jobName, tc, "源码克隆", onLine); err != nil {
		return err
	}
	tc.ReportOutput("WORKSPACE_REF", objectKey)
	commitMu.Lock()
	capturedCommit := commit
	commitMu.Unlock()
	if capturedCommit != "" {
		tc.ReportOutput("GIT_COMMIT", capturedCommit)
		tc.WriteLog("源码定版: " + capturedCommit)
	} else {
		tc.WriteLog("未捕获 GIT_COMMIT（日志流缺失），下游节点将无法审计定版")
	}
	tc.ReportOutput("GIT_REF", cfg.ref)
	if cleanRepoURL != "" {
		tc.ReportOutput("GIT_REPO_URL", cleanRepoURL)
	}
	if appName != "" {
		tc.ReportOutput("APP_NAME", appName)
	}
	return nil
}

// parseCloneConfig 读取并校验配置：ref 白名单、depth 范围、submodules 布尔
func parseCloneConfig(cfg model.JSONMap, vars map[string]string) (*cloneConfig, error) {
	c := &cloneConfig{depth: 1}
	if ref := configStr(cfg, "git_ref"); ref != "" {
		if !gitRefPattern.MatchString(ref) {
			return nil, fmt.Errorf("git_ref 非法（仅允许字母、数字与 . _ / -）: %s", ref)
		}
		c.ref = ref
	} else {
		// 缺省走触发参数：GIT_REF 显式源码引用最优先，其次 TAG（发版语义），最后回退 BRANCH
		if v := strings.TrimSpace(vars["GIT_REF"]); v != "" {
			c.ref = v
		} else if v := strings.TrimSpace(vars["TAG"]); v != "" {
			c.ref = v
		} else {
			c.ref = strings.TrimSpace(vars["BRANCH"])
		}
		if c.ref != "" && !gitRefPattern.MatchString(c.ref) {
			return nil, fmt.Errorf("触发参数中的 ref 非法: %s", c.ref)
		}
	}
	if d := configStr(cfg, "depth"); d != "" {
		v, err := strconv.Atoi(d)
		if err != nil || v < 1 || v > gitCloneMaxDepth {
			return nil, fmt.Errorf("depth 非法（应为 1-%d 的数字）: %s", gitCloneMaxDepth, d)
		}
		c.depth = v
	}
	switch v := cfg["submodules"].(type) {
	case bool:
		c.submodules = v
	case string:
		c.submodules = strings.EqualFold(strings.TrimSpace(v), "true")
	}
	switch v := cfg["include_git_dir"].(type) {
	case bool:
		c.includeGitDir = v
	case string:
		c.includeGitDir = strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return c, nil
}

// cloneScript 渲染主容器脚本：GIT_URL/UPLOAD_URL 经 envFrom Secret 注入，
// 脚本仅按变量引用（含 token 的 URL 与签名不进命令行、不落日志）。
// 镜像自带 git+curl（脚本不 apk 装包——集群 Pod 解析不了外网软件源）；
// git clone 带 3 次重试吸收集群上游 DNS 的瞬时抖动；
// 打包排除 .git 目录减小体积；curl -T 走 presigned PUT，失败即退出
func cloneScript(cfg *cloneConfig) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	b.WriteString("clone_once() { git clone --depth " + strconv.Itoa(cfg.depth))
	if cfg.ref != "" {
		b.WriteString(" --branch " + shQuote(cfg.ref))
	}
	b.WriteString(" \"$GIT_URL\" /workspace; }\n")
	b.WriteString("clone_once || (sleep 2 && rm -rf /workspace && clone_once) || (sleep 5 && rm -rf /workspace && clone_once)\n")
	if cfg.submodules {
		b.WriteString("git -C /workspace submodule update --init --recursive\n")
	}
	b.WriteString("echo \"GIT_COMMIT=$(git -C /workspace rev-parse HEAD)\"\n")
	if cfg.includeGitDir {
		b.WriteString("if [ -n \"${CLEAN_GIT_URL:-}\" ]; then git -C /workspace remote set-url origin \"$CLEAN_GIT_URL\" || true; else git -C /workspace remote remove origin || true; fi\n")
		b.WriteString("rm -f /workspace/.git/credentials\n")
		b.WriteString("tar -czf /tmp/" + workspaceObjectTarNm + " -C /workspace .\n")
	} else {
		b.WriteString("tar -czf /tmp/" + workspaceObjectTarNm + " --exclude=.git -C /workspace .\n")
	}
	b.WriteString("curl -fsS --retry 3 --retry-delay 2 --connect-timeout 15 --max-time 1800" +
		" -T /tmp/" + workspaceObjectTarNm + " \"$UPLOAD_URL\"\n")
	return b.String()
}

type gitCloneJobInput struct {
	name       string
	namespace  string
	pipelineID string
	runID      string
	secretName string
	image      string
	cfg        *cloneConfig
}

// gitCloneJobSpec 单容器 Job：凭证 Secret envFrom 注入（GIT_URL/UPLOAD_URL），
// 失败不重试、完成 TTL 自清理、ActiveDeadlineSeconds 兜底
func gitCloneJobSpec(in gitCloneJobInput) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.name,
			Namespace: in.namespace,
			Labels:    native.BuildResourceLabels(in.pipelineID, in.runID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   int64Ptr(gitCloneDeadline),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					Containers: []corev1.Container{{
						Name:            shellContainerName, // main：日志 WS 按该名跟读
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", cloneScript(in.cfg)},
						EnvFrom: []corev1.EnvFromSource{{
							SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: in.secretName}},
						}},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("250m"),
								corev1.ResourceMemory: resource.MustParse("256Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("1"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
						},
					}},
				},
			},
		},
	}
}

// cloneSecretSpec 克隆凭证 Secret：含 token 的 GIT_URL + presigned 上传 URL，
// 打 run 标签（审计/排查），短时效凭据不落平台库
func cloneSecretSpec(name, pipelineID, runID, gitURL, uploadURL string, cleanGitURL ...string) *corev1.Secret {
	data := map[string][]byte{
		"GIT_URL":    []byte(gitURL),
		"UPLOAD_URL": []byte(uploadURL),
	}
	if len(cleanGitURL) > 0 && cleanGitURL[0] != "" {
		data["CLEAN_GIT_URL"] = []byte(cleanGitURL[0])
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: native.BuildResourceLabels(pipelineID, runID),
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
}

// watchJobWithCapture 轮询 Job 终态（成功/失败/中止文案前缀可配）；
// 日志独立 goroutine 绑定子 logCtx 流式跟读，onLine 回调逐行消费（如 GIT_COMMIT 捕获），
// 终态排空后取消 logCtx 防止 goroutine 泄漏
func watchJobWithCapture(ctx context.Context, client *native.Client, jobName string, tc *pipeline.TaskContext, stagePrefix string, onLine func(string)) error {
	logCtx, logCancel := context.WithCancel(ctx)
	defer logCancel()
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		streamPodLogs(logCtx, client, jobName, tc, onLine)
	}()

	ticker := time.NewTicker(executorPollEvery)
	defer ticker.Stop()
	guard := &jobPollGuard{target: jobName}
	for {
		select {
		case <-ctx.Done():
			logCancel()
			waitLogDrain(logDone)
			deleteJobOnCancel(ctx, client, jobName, tc, stagePrefix)
			return ctx.Err()
		case <-ticker.C:
			job, err := client.GetJob(ctx, jobName)
			if err != nil {
				// 瞬时抖动/传播延迟继续等；连续失败超阈值判死，防节点无限悬挂
				if ferr := guard.onErr(err); ferr != nil {
					return fmt.Errorf("%s Job 状态查询失败: %w", stagePrefix, ferr)
				}
				continue
			}
			guard.ok()
			switch native.MapJobStatus(job) {
			case native.BuildStatusSuccess:
				waitLogDrain(logDone)
				tc.WriteLog(stagePrefix + "完成")
				return nil
			case native.BuildStatusFailure:
				waitLogDrain(logDone)
				return fmt.Errorf("%s失败（Job %s），详情见节点日志", stagePrefix, jobName)
			case native.BuildStatusAborted:
				waitLogDrain(logDone)
				return fmt.Errorf("%s Job 被中止（%s）", stagePrefix, jobName)
			}
		}
	}
}

// deleteJobOnCancel 取消路径删除已提交的 Job：ctx 已取消，删除走独立短超时 ctx；
// Job 可能尚未创建成功（CreateJob 前 ctx 已 Done），DeleteJob 幂等容 NotFound。
// 失败仅写节点日志不报错——节点终态归 aborted，Job 由 TTLSecondsAfterFinished 兜底回收
func deleteJobOnCancel(ctx context.Context, client *native.Client, jobName string, tc *pipeline.TaskContext, stagePrefix string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := client.DeleteJob(cctx, jobName, metav1.DeletePropagationBackground); err != nil {
		tc.WriteLog("回收" + stagePrefix + " Job 失败（等待 TTL 兜底回收）: " + err.Error())
		return
	}
	tc.WriteLog(stagePrefix + "已取消，已删除 Job: " + jobName)
}

// streamPodLogs 跟读主容器日志逐行上报并回调 onLine（GIT_COMMIT 捕获），
// 统一走 followPodLogs（带容器 waiting 重试）
func streamPodLogs(ctx context.Context, client *native.Client, jobName string, tc *pipeline.TaskContext, onLine func(string)) {
	followPodLogs(ctx, client, jobName, shellContainerName, tc, onLine)
}
