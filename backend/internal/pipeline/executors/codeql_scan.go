package executors

import (
	"context"
	"encoding/json"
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

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/storage"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

const (
	codeqlSecretSuffix = "codeql"
	codeqlDeadline     = int64(3600) // 60min 覆盖重型服务深度数据流分析 + OBS 上传
)

var (
	codeqlIssueCountRe   = regexp.MustCompile(`^UD_CODEQL_ISSUE_COUNT=([0-9]+)$`)
	codeqlSummaryJSONRe  = regexp.MustCompile(`^UD_CODEQL_SUMMARY=(\{.+\})$`)
	codeqlSarifSavedRe   = regexp.MustCompile(`^UD_SARIF_UPLOADED=true$`)
	codeqlBytecodeRe     = regexp.MustCompile(`^UD_BYTECODE_UPLOADED=true$`)
	monkeycodeTaskIDRe   = regexp.MustCompile(`^UD_MONKEYCODE_TASK_ID=(.+)$`)
	monkeycodeTaskURLRe  = regexp.MustCompile(`^UD_MONKEYCODE_URL=(.+)$`)
	monkeycodeWarnLineRe = regexp.MustCompile(`^UD_MONKEYCODE_WARN=(.+)$`)
)

const (
	defaultCodeQLSlotsKey      = "unideploy:codeql:slots"
	defaultCodeQLLeaseTTL      = 90 * time.Second
	defaultCodeQLPollInterval  = 400 * time.Millisecond
)

var codeqlAcquireSlotScript = redis.NewScript(`
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', ARGV[1])
local cur = redis.call('ZCARD', KEYS[1])
if cur < tonumber(ARGV[2]) then
  redis.call('ZADD', KEYS[1], ARGV[3], ARGV[4])
  redis.call('PEXPIRE', KEYS[1], ARGV[5])
  return {1, cur + 1}
end
return {0, cur}
`)

var codeqlRenewSlotScript = redis.NewScript(`
if redis.call('ZSCORE', KEYS[1], ARGV[1]) then
  redis.call('ZADD', KEYS[1], ARGV[2], ARGV[1])
  redis.call('PEXPIRE', KEYS[1], ARGV[3])
  return 1
end
return 0
`)

// CodeQLConcurrencyLimiter 可动态伸缩的 CodeQL 扫描并发限流器：
// - 配置 Redis 时基于 ZSET 租约槽位实现多副本全局限流（含心跳续租与崩溃自动过期回收），防止多副本叠加放大集群峰值并发；
// - 未配置 Redis 或 Redis 瞬时不可达时自动平滑降级为进程内互斥槽位限流。
type CodeQLConcurrencyLimiter struct {
	mu           sync.Mutex
	max          int
	running      int
	notify       chan struct{}
	rdb          *redis.Client
	redisKey     string
	leaseTTL     time.Duration
	pollInterval time.Duration
}

func NewCodeQLConcurrencyLimiter(max int) *CodeQLConcurrencyLimiter {
	if max <= 0 {
		max = 2
	}
	return &CodeQLConcurrencyLimiter{
		max:          max,
		notify:       make(chan struct{}),
		redisKey:     defaultCodeQLSlotsKey,
		leaseTTL:     defaultCodeQLLeaseTTL,
		pollInterval: defaultCodeQLPollInterval,
	}
}

// SetRedis 注入 Redis 客户端启用跨副本分布式槽位限流（传 nil 保持进程内模式）
func (l *CodeQLConcurrencyLimiter) SetRedis(rdb *redis.Client) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.rdb = rdb
	l.mu.Unlock()
}

func (l *CodeQLConcurrencyLimiter) UpdateMax(max int) {
	if l == nil || max <= 0 {
		return
	}
	l.mu.Lock()
	old := l.notify
	l.max = max
	l.notify = make(chan struct{})
	close(old)
	l.mu.Unlock()
}

func (l *CodeQLConcurrencyLimiter) Acquire(ctx context.Context, onWait func(running, max int)) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	l.mu.Lock()
	rdb := l.rdb
	l.mu.Unlock()
	if rdb != nil {
		rel, ok, err := l.acquireRedis(ctx, rdb, onWait)
		if err != nil {
			return nil, err
		}
		if ok {
			return rel, nil
		}
	}
	return l.acquireLocal(ctx, onWait)
}

func (l *CodeQLConcurrencyLimiter) acquireRedis(ctx context.Context, rdb *redis.Client, onWait func(running, max int)) (func(), bool, error) {
	token := uuid.NewString()
	logged := false
	for {
		l.mu.Lock()
		curMax := l.max
		waitCh := l.notify
		key := l.redisKey
		leaseTTL := l.leaseTTL
		pollInterval := l.pollInterval
		l.mu.Unlock()

		nowMs := time.Now().UnixMilli()
		expireMs := nowMs + leaseTTL.Milliseconds()
		keyTTLMs := (leaseTTL * 2).Milliseconds()

		res, err := codeqlAcquireSlotScript.Run(ctx, rdb, []string{key}, nowMs, curMax, expireMs, token, keyTTLMs).Int64Slice()
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			logger.WithCtx(ctx).Warn("CodeQL 分布式并发限流器访问 Redis 失败，自动回退进程内限流", zap.Error(err))
			return nil, false, nil
		}
		if len(res) >= 1 && res[0] == 1 {
			stopRenew := make(chan struct{})
			renewInterval := leaseTTL / 3
			if renewInterval < 50*time.Millisecond {
				renewInterval = 50 * time.Millisecond
			}
			go func() {
				ticker := time.NewTicker(renewInterval)
				defer ticker.Stop()
				for {
					select {
					case <-stopRenew:
						return
					case <-ticker.C:
						rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
						nextExpire := time.Now().Add(leaseTTL).UnixMilli()
						_, _ = codeqlRenewSlotScript.Run(rctx, rdb, []string{key}, token, nextExpire, (leaseTTL * 2).Milliseconds()).Result()
						cancel()
					}
				}
			}()
			var once sync.Once
			return func() {
				once.Do(func() {
					close(stopRenew)
					rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					_ = rdb.ZRem(rctx, key, token).Err()
					l.mu.Lock()
					old := l.notify
					l.notify = make(chan struct{})
					close(old)
					l.mu.Unlock()
				})
			}, true, nil
		}

		curRunning := curMax
		if len(res) >= 2 {
			curRunning = int(res[1])
		}
		if !logged && onWait != nil {
			logged = true
			onWait(curRunning, curMax)
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, ctx.Err()
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (l *CodeQLConcurrencyLimiter) acquireLocal(ctx context.Context, onWait func(running, max int)) (func(), error) {
	logged := false
	for {
		l.mu.Lock()
		if l.running < l.max {
			l.running++
			l.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					l.mu.Lock()
					l.running--
					old := l.notify
					l.notify = make(chan struct{})
					close(old)
					l.mu.Unlock()
				})
			}, nil
		}
		curRunning, curMax := l.running, l.max
		waitCh := l.notify
		l.mu.Unlock()

		if !logged && onWait != nil {
			logged = true
			onWait(curRunning, curMax)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}

// CodeQLExecutor CodeQL 深度代码安全扫描 + SARIF 2.1.0 制品归档 + MonkeyCode AI 审计上报执行器：
//  1. 优先复用上游 java_compile 采集的 CODEQL_DB_REF（免二次编译）；若作为投产后独立分支直连 git_clone，
//     则自动在扫描容器内建库并导出 BYTECODE_REF 供下游 SonarQube 复用。
//  2. 扫描完成后先校验 SARIF 2.1.0 结构并归档至持久化制品桶（unideploy-artifacts），立即记录 SARIF_ARTIFACT_KEY 与漏洞摘要。
//  3. 当启用 MonkeyCode AI 审计且凭据就绪时，上传 SARIF 至华为云 OBS 并创建 MonkeyCode 任务（仅使用 API Token 免交互鉴权）。
type CodeQLExecutor struct {
	deps    SecurityExecutorDeps
	limiter *CodeQLConcurrencyLimiter
}

var (
	_ pipeline.TaskExecutor     = (*CodeQLExecutor)(nil)
	_ pipeline.ResourceCanceler = (*CodeQLExecutor)(nil)
)

func NewCodeQLExecutor(deps SecurityExecutorDeps, limiter *CodeQLConcurrencyLimiter) *CodeQLExecutor {
	if limiter == nil {
		limiter = NewCodeQLConcurrencyLimiter(2)
	}
	return &CodeQLExecutor{deps: deps, limiter: limiter}
}

func (e *CodeQLExecutor) Type() string { return model.NodeTypeCodeQLScan }

func (e *CodeQLExecutor) CancelExternal(ctx context.Context, tc *pipeline.TaskContext, externalRef string) {
	client, jobName, err := e.deps.Resolver.Client(ctx, externalRef)
	if err != nil {
		tc.WriteLog("回收 CodeQL 扫描 Job 失败（解析构建集群）: " + err.Error())
		return
	}
	deleteJobOnCancel(ctx, client, jobName, tc, "CodeQL 深度安全扫描")
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	if err := client.DeleteJobSecrets(sctx, jobName, codeqlSecretSuffix); err != nil {
		tc.WriteLog("回收 CodeQL 临时 Secret 失败: " + err.Error())
	}
}

func (e *CodeQLExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	policy := ResolveScanPolicy(tc.Node.Config)
	if e.deps.WorkspaceStore == nil || !e.deps.WorkspaceStore.Enabled() {
		return fmt.Errorf("平台未配置工作区对象存储（S3_ENDPOINT / S3_BUCKET_WORKSPACE），CodeQL 扫描节点不可用")
	}

	dbRef := strings.TrimSpace(tc.Variables["CODEQL_DB_REF"])
	wsRef := strings.TrimSpace(tc.Variables["WORKSPACE_REF"])
	if wsRef == "" {
		wsRef = strings.TrimSpace(tc.Variables["COMPILED_WORKSPACE_REF"])
	}
	if dbRef != "" {
		if err := storage.ValidateObjectKey(dbRef); err != nil {
			return fmt.Errorf("上游 CODEQL_DB_REF 非法: %w", err)
		}
	} else if wsRef != "" {
		if err := storage.ValidateObjectKey(wsRef); err != nil {
			return fmt.Errorf("上游 WORKSPACE_REF 非法: %w", err)
		}
	} else {
		return fmt.Errorf("缺少上游 CodeQL 数据库引用 CODEQL_DB_REF 或源码引用 WORKSPACE_REF（请先连接 java_compile 或 git_clone 节点）")
	}

	releaseSlot, err := e.limiter.Acquire(ctx, func(running, max int) {
		tc.WriteLog(fmt.Sprintf("当前集群有 %d/%d 个 CodeQL 深度扫描任务正在运行，排队等待空闲并发槽位...", running, max))
	})
	if err != nil {
		return err
	}
	defer releaseSlot()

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

	var appName, cleanRepoURL string
	if e.deps.Apps != nil && run.Pipeline.ApplicationID != "" {
		if app, aerr := e.deps.Apps.FindByID(ctx, run.Pipeline.ApplicationID); aerr == nil && app != nil {
			appName = strings.TrimSpace(app.Name)
			cleanRepoURL = cleanGitRepoURL(app.GitRepo)
		}
	}
	if appName == "" {
		appName = strings.TrimSpace(run.ApplicationName)
	}
	if cleanRepoURL == "" {
		cleanRepoURL = cleanGitRepoURL(tc.Variables["GIT_REPO_URL"])
	}

	envID, err := e.deps.Provider.BuildEnvID(ctx, run.Pipeline)
	if err != nil {
		return err
	}
	client, err := e.deps.Resolver.ClientForEnvID(ctx, envID)
	if err != nil {
		return fmt.Errorf("构建集群凭证未就绪: %w", err)
	}

	secretData := map[string][]byte{}
	var bytecodeKey string
	var mavenSettingsXML string
	if dbRef != "" {
		dbURL, derr := e.deps.WorkspaceStore.PresignGetObjectTTL(ctx, dbRef, upstreamDownloadTTL)
		if derr != nil {
			return fmt.Errorf("生成 CodeQL 数据库下载签名失败: %w", derr)
		}
		secretData["CODEQL_DB_DOWNLOAD_URL"] = []byte(dbURL)
	} else {
		wsURL, werr := e.deps.WorkspaceStore.PresignGetObjectTTL(ctx, wsRef, upstreamDownloadTTL)
		if werr != nil {
			return fmt.Errorf("生成源码工作区下载签名失败: %w", werr)
		}
		secretData["WS_DOWNLOAD_URL"] = []byte(wsURL)
		bytecodeKey = pipeline.BytecodeObjectKey(tc.RunID, tc.NodeRunID)
		if bcPutURL, berr := e.deps.WorkspaceStore.PresignPutObject(ctx, bytecodeKey); berr == nil {
			secretData["BYTECODE_UPLOAD_URL"] = []byte(bcPutURL)
		}
		mavenSettingsXML, err = resolveMavenSettingsXML(ctx, e.deps.BuildCreds, tc.Node.Config, run.Pipeline)
		if err != nil {
			return err
		}
		if mavenSettingsXML != "" {
			secretData["settings.xml"] = []byte(mavenSettingsXML)
		}
	}

	sarifKey := pipeline.SarifArtifactObjectKey(tc.RunID, tc.NodeRunID)
	var hasSarifUpload bool
	if e.deps.ReportStore != nil && e.deps.ReportStore.Enabled() {
		sarifPutURL, serr := e.deps.ReportStore.PresignPutObject(ctx, sarifKey)
		if serr != nil {
			return fmt.Errorf("生成 SARIF 报告归档签名失败: %w", serr)
		}
		secretData["SARIF_UPLOAD_URL"] = []byte(sarifPutURL)
		hasSarifUpload = true
	}

	enableMonkeyCode := configBoolLoose(tc.Node.Config, "enable_monkeycode", secCfg.MonkeyCode.Enabled)
	var preMonkeyWarn string
	var runMonkeyCodeInJob bool
	if enableMonkeyCode {
		switch {
		case strings.TrimSpace(secCfg.MonkeyCode.BaseURL) == "":
			preMonkeyWarn = "MonkeyCode 服务端地址未配置，已跳过 AI 审计上报（SARIF 报告正常归档）"
		case strings.TrimSpace(secCfg.MonkeyCode.APIToken) == "":
			preMonkeyWarn = "尚未在「系统设置 → 安全扫描集成」配置 MonkeyCode API Token，已跳过 AI 审计上报（SARIF 报告正常归档）"
		case strings.TrimSpace(secCfg.MonkeyCode.OBSAccessKey) == "" || strings.TrimSpace(secCfg.MonkeyCode.OBSSecretKey) == "":
			preMonkeyWarn = "尚未配置华为云 OBS AK/SK，已跳过 MonkeyCode AI 审计上报（SARIF 报告正常归档）"
		case cleanRepoURL == "":
			preMonkeyWarn = "应用未配置源码仓库地址，无法关联创建 MonkeyCode 审计任务"
		default:
			runMonkeyCodeInJob = true
			secretData["MC_TOKEN"] = []byte(secCfg.MonkeyCode.APIToken)
			secretData["OBS_AK"] = []byte(secCfg.MonkeyCode.OBSAccessKey)
			secretData["OBS_SK"] = []byte(secCfg.MonkeyCode.OBSSecretKey)
		}
	}
	if preMonkeyWarn != "" {
		tc.WriteLog("[提示] " + preMonkeyWarn)
	}

	analyzerImage := configStr(tc.Node.Config, "analyzer_image")
	if analyzerImage == "" {
		analyzerImage = secCfg.CodeQL.AnalyzerImage
	}
	queriesPath := configStr(tc.Node.Config, "queries_path")
	if queriesPath == "" {
		queriesPath = secCfg.CodeQL.QueriesPath
	}
	threads := configIntDefault(tc.Node.Config, "threads", secCfg.CodeQL.DefaultThreads)
	if threads < 1 || threads > 16 {
		threads = 2
	}
	ramMB := configIntDefault(tc.Node.Config, "ram_mb", secCfg.CodeQL.DefaultRAMMB)
	if ramMB < 2048 {
		ramMB = 4096
	}
	maxIssues := configIntDefault(tc.Node.Config, "max_allowed_issues", 0)
	compileCmd := configStr(tc.Node.Config, "compile_cmd")
	if compileCmd == "" {
		compileCmd = "mvn clean compile -Dmaven.test.skip=true -B"
	}
	gitRef := pipeline.EffectiveGitRef(tc.Variables)
	if gitRef == "" {
		gitRef = "master"
	}
	skillIDsJSON, _ := json.Marshal(secCfg.MonkeyCode.SkillIDs)

	jobName := "cql-" + native.DeriveJobName(tc.NodeRunID.String(), time.Now())
	secretName := native.SecretName(jobName, codeqlSecretSuffix)
	if err := client.CreateSecret(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   secretName,
			Labels: native.BuildResourceLabels(tc.Node.PipelineID, tc.RunID.String()),
		},
		Type: corev1.SecretTypeOpaque,
		Data: secretData,
	}); err != nil {
		return fmt.Errorf("创建 CodeQL 临时 Secret 失败: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := client.DeleteSecret(cctx, secretName); err != nil {
			tc.WriteLog("回收 CodeQL 临时 Secret 失败: " + err.Error())
		}
	}()

	job := buildCodeQLJobSpec(codeqlJobInput{
		name:               jobName,
		namespace:          client.Namespace(),
		pipelineID:         tc.Node.PipelineID,
		runID:              tc.RunID.String(),
		secretName:         secretName,
		image:              analyzerImage,
		usePrebuiltDB:      dbRef != "",
		hasBytecodeUpload:  bytecodeKey != "" && len(secretData["BYTECODE_UPLOAD_URL"]) > 0,
		hasSarifUpload:     hasSarifUpload,
		hasMavenSettings:   mavenSettingsXML != "",
		mavenCacheHostPath: secCfg.CodeQL.MavenCacheHostPath,
		compileCmd:         compileCmd,
		queriesPath:        queriesPath,
		threads:            threads,
		ramMB:              ramMB,
		runMonkeyCode:      runMonkeyCodeInJob,
		mcBaseURL:          secCfg.MonkeyCode.BaseURL,
		mcAllowInsecureTLS: secCfg.MonkeyCode.AllowInsecureTLS,
		mcGitIdentityID:    secCfg.MonkeyCode.GitIdentityID,
		mcHostID:           secCfg.MonkeyCode.HostID,
		mcImageID:          secCfg.MonkeyCode.ImageID,
		mcModelID:          secCfg.MonkeyCode.ModelID,
		mcSkillIDsJSON:     string(skillIDsJSON),
		obsEndpoint:        secCfg.MonkeyCode.OBSEndpoint,
		obsBucket:          secCfg.MonkeyCode.OBSBucket,
		obsExpiresSec:      secCfg.MonkeyCode.OBSExpiresSeconds,
		obsObjectKey:       fmt.Sprintf("unideploy/%s/%s-codeql.sarif", sanitizeOBSKeySegment(appName), tc.RunID.String()),
		cleanRepoURL:       cleanRepoURL,
		gitRef:             gitRef,
	})
	if err := client.CreateJob(ctx, job); err != nil {
		return fmt.Errorf("创建 CodeQL 扫描 Job 失败: %w", err)
	}
	if err := client.AttachJobOwner(ctx, jobName, secretName); err != nil {
		tc.WriteLog("关联 CodeQL Secret 级联回收失败（不影响本次执行）: " + err.Error())
	}
	tc.SetExternalRef(native.Locator(envID, jobName))
	modeLabel := "复用上游编译数据库"
	if dbRef == "" {
		modeLabel = "投产后源码独立建库"
	}
	tc.WriteLog(fmt.Sprintf("CodeQL 扫描 Job 已创建: %s（模式=%s，threads=%d，ram=%dMB）", jobName, modeLabel, threads, ramMB))

	var (
		mu             sync.Mutex
		issueCount     = -1
		summaryJSON    string
		sarifUploaded  bool
		bcUploaded     bool
		mcTaskID       string
		mcTaskURL      string
		mcRuntimeWarns []string
	)
	onLine := func(line string) {
		trimmed := strings.TrimSpace(line)
		switch {
		case codeqlSarifSavedRe.MatchString(trimmed):
			mu.Lock()
			sarifUploaded = true
			mu.Unlock()
		case codeqlBytecodeRe.MatchString(trimmed):
			mu.Lock()
			bcUploaded = true
			mu.Unlock()
		default:
			if m := codeqlIssueCountRe.FindStringSubmatch(trimmed); m != nil {
				if n, nerr := strconv.Atoi(m[1]); nerr == nil {
					mu.Lock()
					issueCount = n
					mu.Unlock()
				}
			} else if m := codeqlSummaryJSONRe.FindStringSubmatch(trimmed); m != nil {
				mu.Lock()
				summaryJSON = m[1]
				mu.Unlock()
			} else if m := monkeycodeTaskIDRe.FindStringSubmatch(trimmed); m != nil {
				mu.Lock()
				mcTaskID = strings.TrimSpace(m[1])
				mu.Unlock()
			} else if m := monkeycodeTaskURLRe.FindStringSubmatch(trimmed); m != nil {
				mu.Lock()
				mcTaskURL = strings.TrimSpace(m[1])
				mu.Unlock()
			} else if m := monkeycodeWarnLineRe.FindStringSubmatch(trimmed); m != nil {
				mu.Lock()
				mcRuntimeWarns = append(mcRuntimeWarns, strings.TrimSpace(m[1]))
				mu.Unlock()
			}
		}
	}

	watchErr := watchJobWithCapture(ctx, client, jobName, tc, "CodeQL 深度安全扫描", onLine)

	mu.Lock()
	finalIssues := issueCount
	finalSummary := summaryJSON
	finalSarifUploaded := sarifUploaded
	finalBCUploaded := bcUploaded
	finalMCTaskID := mcTaskID
	finalMCURL := mcTaskURL
	finalMCWarns := append([]string(nil), mcRuntimeWarns...)
	mu.Unlock()

	if finalSarifUploaded {
		tc.ReportOutput("SARIF_ARTIFACT_KEY", sarifKey)
	}
	if finalBCUploaded && bytecodeKey != "" {
		tc.ReportOutput("BYTECODE_REF", bytecodeKey)
	}
	if finalIssues >= 0 {
		tc.ReportOutput("CODEQL_ISSUE_COUNT", strconv.Itoa(finalIssues))
	}
	if finalSummary != "" {
		tc.ReportOutput("ISSUE_SUMMARY_JSON", finalSummary)
	}
	if finalMCTaskID != "" {
		tc.ReportOutput("MONKEYCODE_TASK_ID", finalMCTaskID)
	}
	if finalMCURL != "" {
		tc.ReportOutput("MONKEYCODE_REPORT_URL", finalMCURL)
	} else if secCfg.MonkeyCode.BaseURL != "" && enableMonkeyCode {
		tc.ReportOutput("MONKEYCODE_REPORT_URL", secCfg.MonkeyCode.BaseURL)
	}

	if watchErr != nil {
		if ctx.Err() != nil {
			return watchErr
		}
		if policy == "enforcing" {
			return watchErr
		}
		return pipeline.NewAdvisoryWarning("CodeQL 深度扫描执行异常，本次按旁路策略记为告警放行", watchErr)
	}

	allWarns := make([]string, 0, 3)
	if preMonkeyWarn != "" {
		allWarns = append(allWarns, preMonkeyWarn)
	}
	allWarns = append(allWarns, finalMCWarns...)

	if policy == "enforcing" {
		if finalIssues < 0 {
			return fmt.Errorf("CodeQL 扫描未输出有效的漏洞统计结果（未捕获 UD_CODEQL_ISSUE_COUNT），enforcing 门禁拒绝放行")
		}
		if finalIssues > maxIssues {
			return fmt.Errorf("CodeQL 扫描检出 %d 项安全问题（超过阻断阈值 %d），请下载 SARIF 报告修复后再发布", finalIssues, maxIssues)
		}
	}

	if finalIssues < 0 {
		msg := "CodeQL 扫描完成但未捕获到漏洞统计结果（UD_CODEQL_ISSUE_COUNT 缺失），请检查运行日志与 SARIF 报告"
		if len(allWarns) > 0 {
			msg += "（另：" + strings.Join(allWarns, "；") + "）"
		}
		return pipeline.NewAdvisoryWarning(msg, nil)
	}

	if finalIssues > 0 {
		msg := fmt.Sprintf("CodeQL 深度扫描检出 %d 项代码安全风险，可在运行检查器下载 SARIF 报告查看详情", finalIssues)
		if len(allWarns) > 0 {
			msg += "（另：" + strings.Join(allWarns, "；") + "）"
		}
		return pipeline.NewAdvisoryWarning(msg, nil)
	}
	if len(allWarns) > 0 {
		return pipeline.NewAdvisoryWarning("CodeQL 扫描 0 漏洞，但附属上报存在提示："+strings.Join(allWarns, "；"), nil)
	}
	tc.WriteLog("CodeQL 深度扫描完成：检出 0 项安全漏洞")
	return nil
}

var obsKeyUnsafeRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// sanitizeOBSKeySegment 对 OBS 对象路径中的单段名称做消毒，阻断路径穿越与非法字符。
func sanitizeOBSKeySegment(raw string) string {
	s := strings.TrimSpace(raw)
	s = obsKeyUnsafeRe.ReplaceAllString(s, "-")
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", "-")
	}
	s = strings.Trim(s, ".-")
	if s == "" {
		return "app"
	}
	return s
}

type codeqlJobInput struct {
	name               string
	namespace          string
	pipelineID         string
	runID              string
	secretName         string
	image              string
	usePrebuiltDB      bool
	hasBytecodeUpload  bool
	hasSarifUpload     bool
	hasMavenSettings   bool
	mavenCacheHostPath string
	compileCmd         string
	queriesPath        string
	threads            int
	ramMB              int
	runMonkeyCode      bool
	mcBaseURL          string
	mcAllowInsecureTLS bool
	mcGitIdentityID    string
	mcHostID           string
	mcImageID          string
	mcModelID          string
	mcSkillIDsJSON     string
	obsEndpoint        string
	obsBucket          string
	obsExpiresSec      int
	obsObjectKey       string
	cleanRepoURL       string
	gitRef             string
}

func renderCodeQLScript(in codeqlJobInput) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	if in.usePrebuiltDB {
		b.WriteString("echo '[CodeQL] 正在下载上游已采集的 CodeQL 数据库...'\n")
		b.WriteString("/opt/unideploy-tools/ud-transfer get \"$CODEQL_DB_DOWNLOAD_URL\" /tmp/codeql-db.tar.gz\n")
		b.WriteString("mkdir -p /tmp/codeql-db && tar -xzf /tmp/codeql-db.tar.gz -C /tmp/codeql-db && rm -f /tmp/codeql-db.tar.gz\n")
	} else {
		effectiveCmd := strings.TrimSpace(in.compileCmd)
		if in.hasMavenSettings && strings.HasPrefix(effectiveCmd, "mvn ") &&
			!strings.Contains(effectiveCmd, " -s ") && !strings.Contains(effectiveCmd, "--settings") {
			effectiveCmd = "mvn -s /tmp/ud-m2-settings/settings.xml " + strings.TrimPrefix(effectiveCmd, "mvn ")
		}
		b.WriteString("echo '[CodeQL] 正在下载源码工作区并构建 CodeQL 数据库...'\n")
		b.WriteString("/opt/unideploy-tools/ud-transfer get \"$WS_DOWNLOAD_URL\" /tmp/ws.tar.gz\n")
		b.WriteString("mkdir -p /workspace && tar -xzf /tmp/ws.tar.gz -C /workspace && rm -f /tmp/ws.tar.gz\n")
		b.WriteString("cd /workspace\n")
		b.WriteString("export LGTM_INDEX_XML_MODE=all\n")
		b.WriteString("/opt/codeql/codeql database create /tmp/codeql-db --language=java --source-root=/workspace --overwrite --command=" + shQuote(effectiveCmd) + "\n")
		if in.hasBytecodeUpload {
			b.WriteString(`if find . -maxdepth 5 -type d -path "*/target/classes" 2>/dev/null | grep -q .; then
  find . -maxdepth 5 -type d -path "*/target/classes" | tar -czf /tmp/bytecode.tar.gz -T -
  /opt/unideploy-tools/ud-transfer put /tmp/bytecode.tar.gz "$BYTECODE_UPLOAD_URL"
  rm -f /tmp/bytecode.tar.gz
  echo "UD_BYTECODE_UPLOADED=true"
fi
`)
		}
	}

	b.WriteString("QUERIES_PATH=" + shQuote(in.queriesPath) + "\n")
	b.WriteString(`EFFECTIVE_QUERIES="$QUERIES_PATH"
case "$EFFECTIVE_QUERIES" in
  /opt/codeqlrules|/opt/codeqlrules/*)
    if [ ! -e "$EFFECTIVE_QUERIES" ]; then
      echo "[CodeQL] 未检测到本地规则目录 $EFFECTIVE_QUERIES，自动回退至官方内置规则包 codeql/java-queries"
      EFFECTIVE_QUERIES="codeql/java-queries"
    fi
    ;;
esac
`)
	b.WriteString(fmt.Sprintf("echo \"[CodeQL] 开始执行规则集深度分析 ($EFFECTIVE_QUERIES, threads=%d, ram=%dMB)...\"\n", in.threads, in.ramMB))
	b.WriteString(fmt.Sprintf("/opt/codeql/codeql database analyze /tmp/codeql-db \"$EFFECTIVE_QUERIES\" --format=sarifv2.1.0 --sarif-add-snippets --output=/tmp/codeql-result.sarif --threads=%d --ram=%d\n",
		in.threads, in.ramMB))

	// 严格校验 SARIF 2.1.0 结构并提取规则与严重性统计摘要
	b.WriteString(`python3 - <<'PYEOF'
import json, sys

with open("/tmp/codeql-result.sarif", "r", encoding="utf-8") as f:
    doc = json.load(f)

if doc.get("version") != "2.1.0" or not isinstance(doc.get("runs"), list) or len(doc["runs"]) == 0:
    print("[失败] CodeQL 产出的 SARIF 文件不符合 2.1.0 规范", file=sys.stderr)
    sys.exit(1)

driver = (doc["runs"][0].get("tool") or {}).get("driver") or {}
if not driver.get("name"):
    print("[失败] SARIF 报告缺少 tool.driver.name", file=sys.stderr)
    sys.exit(1)

rule_meta = {}
for r in driver.get("rules") or []:
    rid = r.get("id")
    if rid:
        default_cfg = r.get("defaultConfiguration") or {}
        props = r.get("properties") or {}
        rule_meta[rid] = {
            "level": default_cfg.get("level") or "warning",
            "severity": props.get("security-severity") or "",
            "desc": (r.get("shortDescription") or {}).get("text") or rid,
        }

counts = {"error": 0, "warning": 0, "note": 0}
top_findings = []
total = 0
for run in doc["runs"]:
    for res in run.get("results") or []:
        total += 1
        rid = res.get("ruleId") or "unknown"
        meta = rule_meta.get(rid, {})
        lvl = (res.get("level") or meta.get("level") or "warning").lower()
        if lvl not in counts:
            lvl = "warning"
        counts[lvl] += 1
        if len(top_findings) < 12:
            loc_str = ""
            locs = res.get("locations") or []
            if locs:
                phys = (locs[0].get("physicalLocation") or {})
                uri = (phys.get("artifactLocation") or {}).get("uri") or ""
                line = (phys.get("region") or {}).get("startLine") or 0
                loc_str = f"{uri}:{line}" if line else uri
            top_findings.append({
                "rule_id": rid,
                "level": lvl,
                "title": meta.get("desc") or rid,
                "location": loc_str,
            })

summary = {
    "total": total,
    "error": counts["error"],
    "warning": counts["warning"],
    "note": counts["note"],
    "findings": top_findings,
}
print(f"UD_CODEQL_ISSUE_COUNT={total}")
print("UD_CODEQL_SUMMARY=" + json.dumps(summary, ensure_ascii=False, separators=(",", ":")))
PYEOF
`)

	// 先归档 SARIF 到平台持久化制品桶，确保即使后续 MonkeyCode 上报波动也 100% 保留可下载报告
	if in.hasSarifUpload {
		b.WriteString("/opt/unideploy-tools/ud-transfer put /tmp/codeql-result.sarif \"$SARIF_UPLOAD_URL\"\n")
		b.WriteString("echo 'UD_SARIF_UPLOADED=true'\n")
	}

	if in.runMonkeyCode {
		b.WriteString("export UD_MC_BASE_URL=" + shQuote(in.mcBaseURL) + "\n")
		b.WriteString("export UD_MC_INSECURE=" + shQuote(fmt.Sprintf("%v", in.mcAllowInsecureTLS)) + "\n")
		b.WriteString("export UD_MC_GIT_IDENTITY_ID=" + shQuote(in.mcGitIdentityID) + "\n")
		b.WriteString("export UD_MC_HOST_ID=" + shQuote(in.mcHostID) + "\n")
		b.WriteString("export UD_MC_IMAGE_ID=" + shQuote(in.mcImageID) + "\n")
		b.WriteString("export UD_MC_MODEL_ID=" + shQuote(in.mcModelID) + "\n")
		b.WriteString("export UD_MC_SKILL_IDS=" + shQuote(in.mcSkillIDsJSON) + "\n")
		b.WriteString("export UD_OBS_ENDPOINT=" + shQuote(in.obsEndpoint) + "\n")
		b.WriteString("export UD_OBS_BUCKET=" + shQuote(in.obsBucket) + "\n")
		b.WriteString("export UD_OBS_EXPIRES=" + strconv.Itoa(in.obsExpiresSec) + "\n")
		b.WriteString("export UD_OBS_KEY=" + shQuote(in.obsObjectKey) + "\n")
		b.WriteString("export UD_CLEAN_REPO_URL=" + shQuote(in.cleanRepoURL) + "\n")
		b.WriteString("export UD_GIT_REF=" + shQuote(in.gitRef) + "\n")
		b.WriteString(`python3 - <<'PYEOF'
import json, os, sys
sys.path.insert(0, "/opt/monkeycodescan")

try:
    from monkeycode import MonkeyCodeClient
    from monkeycode.cli import extract_task_id, normalize_repo_url
    from monkeycode.obs_upload import upload_and_sign
    from monkeycode.prompts import render_audit_prompt

    base_url = os.environ["UD_MC_BASE_URL"].rstrip("/")
    verify_tls = os.environ.get("UD_MC_INSECURE", "true").lower() != "true"
    token = os.environ["MC_TOKEN"].strip()
    project_path = normalize_repo_url(os.environ["UD_CLEAN_REPO_URL"])
    branch = os.environ["UD_GIT_REF"]
    skill_ids = json.loads(os.environ.get("UD_MC_SKILL_IDS") or "[]")

    print("[MonkeyCode] 正在上传 SARIF 报告至华为云 OBS 并生成预签名链接...")
    signed_url = upload_and_sign(
        "/tmp/codeql-result.sarif",
        bucket=os.environ["UD_OBS_BUCKET"],
        endpoint=os.environ["UD_OBS_ENDPOINT"],
        key=os.environ["UD_OBS_KEY"],
        expires=int(os.environ.get("UD_OBS_EXPIRES") or "6000"),
        ak=os.environ["OBS_AK"],
        sk=os.environ["OBS_SK"],
    )
    prompt = render_audit_prompt(project_path, signed_url)
    client = MonkeyCodeClient(base_url, token=token, verify=verify_tls, timeout=30)
    resp = client.tasks.create(
        prompt,
        model_id=os.environ.get("UD_MC_MODEL_ID") or None,
        git_identity_id=os.environ.get("UD_MC_GIT_IDENTITY_ID") or None,
        host_id=os.environ.get("UD_MC_HOST_ID") or None,
        image_id=os.environ.get("UD_MC_IMAGE_ID") or None,
        repo_url=project_path,
        branch=branch,
        skill_ids=skill_ids or None,
        task_type="develop",
    )
    task_id = extract_task_id(resp)
    if task_id:
        print(f"UD_MONKEYCODE_TASK_ID={task_id}")
        print(f"UD_MONKEYCODE_URL={base_url}/tasks/{task_id}")
        print(f"[MonkeyCode] AI 深度代码审计任务已创建: {task_id}")
    else:
        print("UD_MONKEYCODE_WARN=MonkeyCode 任务接口未返回 task_id")
except Exception as exc:
    safe_err = str(exc).replace("\n", " ")[:240]
    print(f"[告警] MonkeyCode AI 审计任务创建失败: {safe_err}")
    print(f"UD_MONKEYCODE_WARN=MonkeyCode 任务创建失败 ({safe_err})")
PYEOF
`)
	}
	return b.String()
}

func buildCodeQLJobSpec(in codeqlJobInput) *batchv1.Job {
	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	if !in.usePrebuiltDB {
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
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "m2-cache",
			MountPath: "/home/scanner/.m2/repository",
		})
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
	}

	var secretKeys []string
	if in.usePrebuiltDB {
		secretKeys = append(secretKeys, "CODEQL_DB_DOWNLOAD_URL")
	} else {
		secretKeys = append(secretKeys, "WS_DOWNLOAD_URL")
		if in.hasBytecodeUpload {
			secretKeys = append(secretKeys, "BYTECODE_UPLOAD_URL")
		}
	}
	if in.hasSarifUpload {
		secretKeys = append(secretKeys, "SARIF_UPLOAD_URL")
	}
	if in.runMonkeyCode {
		secretKeys = append(secretKeys, "MC_TOKEN", "OBS_AK", "OBS_SK")
	}
	envVars := make([]corev1.EnvVar, 0, len(secretKeys))
	for _, k := range secretKeys {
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

	limitMemMB := in.ramMB + 2048
	if limitMemMB < 6144 {
		limitMemMB = 6144
	}
	limitMem := fmt.Sprintf("%dMi", limitMemMB)

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.name,
			Namespace: in.namespace,
			Labels:    native.BuildResourceLabels(in.pipelineID, in.runID),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            newInt32(0),
			ActiveDeadlineSeconds:   int64Ptr(codeqlDeadline),
			TTLSecondsAfterFinished: newInt32(3600),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: newBoolPtr(false),
					// scanner-codeql 以非 root UID/GID 10001 运行，FSGroup 确保 EmptyDir 缓存卷可写
					SecurityContext: &corev1.PodSecurityContext{
						FSGroup: int64Ptr(10001),
					},
					Volumes: volumes,
					Containers: []corev1.Container{{
						Name:            shellContainerName,
						Image:           in.image,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-c", renderCodeQLScript(in)},
						Env:             envVars,
						VolumeMounts:    mounts,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:              resource.MustParse("1"),
								corev1.ResourceMemory:           resource.MustParse("3Gi"),
								corev1.ResourceEphemeralStorage: resource.MustParse("4Gi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:              resource.MustParse("2"),
								corev1.ResourceMemory:           resource.MustParse(limitMem),
								corev1.ResourceEphemeralStorage: resource.MustParse("20Gi"),
							},
						},
					}},
				},
			},
		},
	}
}
