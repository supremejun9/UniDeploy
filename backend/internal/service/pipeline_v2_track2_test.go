package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/webhook"
)

func TestMatchesTagFilterAndWatchPaths(t *testing.T) {
	// Tag filter glob matching
	if !MatchesTagFilter("", "v1.0.0") || !MatchesTagFilter("   ", "anything") {
		t.Fatal("空 TagFilter 应匹配所有 Tag")
	}
	if !MatchesTagFilter("v*, RC_*", "v2.1.0") || !MatchesTagFilter("v*, RC_*", "RC_202612") {
		t.Fatal("逗号分隔 TagFilter 应命中匹配的 glob")
	}
	if MatchesTagFilter("v*, RC_*", "snapshot-1") {
		t.Fatal("不匹配的 Tag 应被过滤")
	}

	// Monorepo watch_paths matching
	watch := []string{"services/order/", "proto/**/*.proto", "Makefile"}
	if !MatchesWatchPaths(watch, []string{"docs/README.md", "services/order/cmd/main.go"}) {
		t.Fatal("目录前缀 services/order/ 应命中子文件")
	}
	if !MatchesWatchPaths(watch, []string{"proto/v1/order/service.proto"}) {
		t.Fatal("递归通配 proto/**/*.proto 应命中多级子文件")
	}
	if !MatchesWatchPaths(watch, []string{"Makefile"}) {
		t.Fatal("根文件精确匹配应命中")
	}
	if MatchesWatchPaths(watch, []string{"services/payment/main.go", "docs/guide.md"}) {
		t.Fatal("无关子目录修改不应触发该服务构建")
	}
}

func TestAutoSleepScheduleMatchingAndDedup(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	// 2026-12-28 是周一，2026-12-26 是周六
	mondayMorning := time.Date(2026, 12, 28, 8, 30, 15, 0, loc)
	saturdayMorning := time.Date(2026, 12, 26, 8, 30, 15, 0, loc)
	saturdayNight := time.Date(2026, 12, 26, 20, 0, 5, 0, loc)

	if ok, err := MatchesAutoSleepSchedule("08:30", "wake", mondayMorning); err != nil || !ok {
		t.Fatalf("周一 08:30 wake 应触发: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchesAutoSleepSchedule("08:30", "wake", saturdayMorning); err != nil || ok {
		t.Fatalf("周六 08:30 HH:MM wake 不应触发: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchesAutoSleepSchedule("20:00", "sleep", saturdayNight); err != nil || !ok {
		t.Fatalf("周六 20:00 HH:MM sleep 应每日触发: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchesAutoSleepSchedule("30 8 * * 1-5", "wake", mondayMorning); err != nil || !ok {
		t.Fatalf("5 段 Cron 工作日 08:30 应触发: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchesAutoSleepSchedule("30 8 * * 1-5", "wake", saturdayMorning); err != nil || ok {
		t.Fatalf("5 段 Cron 周六不应触发 1-5: ok=%v err=%v", ok, err)
	}
	sun := time.Date(2026, 12, 27, 22, 0, 0, 0, loc)
	if ok, err := MatchesAutoSleepSchedule("0 22 * * 7", "sleep", sun); err != nil || !ok {
		t.Fatalf("5 段 Cron dow=7 应匹配周日: ok=%v err=%v", ok, err)
	}
	if _, err := MatchesAutoSleepSchedule("99:99", "sleep", mondayMorning); err == nil {
		t.Fatal("非法 HH:MM 应报错")
	}
}

type fakeAppScaler struct {
	mu    sync.Mutex
	calls []struct {
		appID    string
		envID    string
		action   string
		operator string
	}
}

func (f *fakeAppScaler) ScaleApplication(_ context.Context, appID string, in ScaleApplicationInput, user middleware.CurrentUser) (*ConfigChangeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, struct {
		appID    string
		envID    string
		action   string
		operator string
	}{appID: appID, envID: in.EnvironmentID, action: in.Action, operator: user.Username})
	return &ConfigChangeResult{CommitSHA: "fake-sha"}, nil
}

func TestNativeProviderBuildKitWiringAndQuotaBackoff(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:8]

	app := &model.Application{
		Name:            "bk-quota-" + suffix,
		GitRepo:         "https://gitlab.quota.test/team/app.git",
		DockerfilePath:  "/Dockerfile",
		RegistryType:    model.CredentialTypeHuaweiCloudSWR,
		RegistryURL:     "https://custom-swr.internal.corp",
		RegistryProject: "org1",
		CreatedBy:       "ut",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(app) })

	cred := &model.RegistryCredential{
		Name:        "swr-cred-" + suffix,
		Type:        model.CredentialTypeHuaweiCloudSWR,
		Region:      "cn-north-4",
		Username:    "ak-demo",
		Secret:      "sk-demo",
		RegistryURL: "https://custom-swr.internal.corp",
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })
	app.RegistryCredentialID = cred.ID
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}

	glRepo := &model.GitLabRepo{
		Name:    "gl-quota-" + suffix,
		URL:     "https://gitlab.quota.test",
		Purpose: model.GitLabRepoPurposeClone,
		Token:   "glpat-quota",
	}
	if err := db.Create(glRepo).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(glRepo) })

	cs := fake.NewSimpleClientset()
	var attempts atomic.Int32
	cs.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		n := attempts.Add(1)
		if n <= 2 {
			return true, nil, k8serrors.NewForbidden(
				schema.GroupResource{Group: "batch", Resource: "jobs"},
				"build-job",
				fmt.Errorf("exceeded quota: build-pool-quota, requested: count/jobs.batch=1, used: count/jobs.batch=8, limited: count/jobs.batch=8"),
			)
		}
		return false, nil, nil
	})

	cacheEnabled := true
	provider := NewNativeProvider(
		native.NewClientWithClientset("unideploy-builds", cs),
		repository.NewApplicationRepository(db),
		repository.NewRegistryCredentialRepository(db),
		repository.NewGitLabRepoRepository(db),
		NativeProviderConfig{
			ResourceProfile:    "small",
			CacheEnabled:       &cacheEnabled,
			BuildkitMode:       "daemon",
			BuildkitDaemonAddr: "tcp://buildkitd.pool:1234",
		},
	)
	provider.SetQuotaBackoff(500*time.Millisecond, 15*time.Millisecond)

	p := &model.Pipeline{
		ID:            model.NewUUID(),
		ApplicationID: app.ID,
		Provider:      model.PipelineProviderDAG,
		NativeConfig: model.ParamMap{
			"resource_profile": "large",
			"node_selector":    `{"pool":"ci-highmem"}`,
		},
	}
	var liveLogs []string
	res, err := provider.TriggerDAGBuildWithLog(
		ctx,
		p,
		"550e8400-e29b-41d4-a716-446655440099",
		map[string]string{"TAG": "v1.0.0"},
		"",
		func(req string) (string, error) { return req, nil },
		func(line string) { liveLogs = append(liveLogs, line) },
	)
	if err != nil {
		t.Fatalf("配额释放后重试应成功创建构建 Job: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("期望经历 2 次配额满 + 第 3 次成功，实际尝试 %d 次", attempts.Load())
	}
	if len(liveLogs) == 0 || !strings.Contains(liveLogs[0], "构建池配额已满，排队等待空闲槽位") {
		t.Fatalf("排队等待提示应写入节点实时日志，实际 %+v", liveLogs)
	}
	logText, err := provider.GetBuildLog(ctx, res.ExternalRef, 0)
	if err != nil || !strings.Contains(logText, "构建池配额已满，排队等待空闲槽位") {
		t.Fatalf("排队等待提示应保留在构建日志前缀中，实际 %q err=%v", logText, err)
	}

	jobs, err := cs.BatchV1().Jobs("unideploy-builds").List(ctx, metav1.ListOptions{})
	if err != nil || len(jobs.Items) != 1 {
		t.Fatalf("期望创建 1 个构建 Job: len=%d err=%v", len(jobs.Items), err)
	}
	createdJob := &jobs.Items[0]
	validateCreatedBuildKitJob(t, createdJob)
}

func validateCreatedBuildKitJob(t *testing.T, createdJob *batchv1.Job) {
	t.Helper()
	if createdJob.Spec.Template.Spec.NodeSelector["pool"] != "ci-highmem" {
		t.Fatalf("NodeSelector 未生效: %+v", createdJob.Spec.Template.Spec.NodeSelector)
	}
	mainC := createdJob.Spec.Template.Spec.Containers[0]
	// large 档位 limit memory = 8Gi，且 daemon 模式主容器运行 buildctl + SWR inline 缓存
	memLim := mainC.Resources.Limits.Memory().String()
	if memLim != "8Gi" {
		t.Fatalf("ResourceProfile=large 应映射 8Gi 内存上限，实际 %s", memLim)
	}
	joinedArgs := strings.Join(mainC.Args, " ")
	if !strings.Contains(joinedArgs, "tcp://buildkitd.pool:1234") {
		t.Fatalf("全局 BUILDKIT_MODE=daemon 回退未生效，args=%s", joinedArgs)
	}
	if !strings.Contains(joinedArgs, "--export-cache=type=inline") {
		t.Fatalf("RegistryType=huaweicloud_swr 应激活 inline 缓存，args=%s", joinedArgs)
	}
}

type stubRecordingProvider struct {
	mu     sync.Mutex
	calls  []map[string]string
}

func (s *stubRecordingProvider) ProviderName() string { return model.PipelineProviderJenkins }
func (s *stubRecordingProvider) Configured() bool     { return true }
func (s *stubRecordingProvider) TriggerBuild(_ context.Context, _ *model.Pipeline, _ string, params map[string]string, _ string) (*TriggerResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make(map[string]string, len(params))
	for k, v := range params {
		cp[k] = v
	}
	s.calls = append(s.calls, cp)
	return &TriggerResult{BuildID: len(s.calls)}, nil
}
func (s *stubRecordingProvider) GetBuildStatus(context.Context, string, int) (string, error) {
	return model.PipelineRunStatusSuccess, nil
}
func (s *stubRecordingProvider) GetBuildLogs(context.Context, string, int, int) ([]string, int, error) {
	return nil, 0, nil
}
func (s *stubRecordingProvider) GetBuildLog(context.Context, string, int) (string, error) {
	return "", nil
}
func (s *stubRecordingProvider) GetLastBuild(context.Context, string) (int, int64, error) {
	return 0, 0, nil
}

func TestPipelineWebhookTagPushAndMonorepoTrigger(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:8]

	appRepo := repository.NewApplicationRepository(db)
	pipeRepo := repository.NewPipelineRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	stubProv := &stubRecordingProvider{}
	pipeSvc := NewPipelineService(appRepo, pipeRepo, stubProv)
	pipeSvc.SetEnvironments(envRepo)

	repoURL := "https://gitlab.example.com/mono/repo-" + suffix + ".git"
	appOrder := &model.Application{Name: "mono-order-" + suffix, GitRepo: repoURL, CreatedBy: "ut"}
	appRelease := &model.Application{Name: "tag-release-" + suffix, GitRepo: repoURL, CreatedBy: "ut"}
	for _, a := range []*model.Application{appOrder, appRelease} {
		if err := db.Create(a).Error; err != nil {
			t.Fatal(err)
		}
		aCopy := a
		t.Cleanup(func() { db.Unscoped().Delete(aCopy) })
	}

	// appOrder：仅分支 push 且命中 services/order/** 触发
	pOrder, _, err := pipeSvc.UpsertForApplication(ctx, appOrder.ID, UpsertPipelineInput{
		Provider:    model.PipelineProviderJenkins,
		JenkinsJob:  "mono-order-job",
		AutoTrigger: true,
		WatchPaths:  []string{"services/order/**"},
	})
	if err != nil {
		t.Fatalf("Upsert appOrder pipeline failed: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pOrder.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Delete(pOrder)
	})

	// appRelease：关闭普通分支触发，仅开启 tag_push 且过滤 v*
	pRelease, _, err := pipeSvc.UpsertForApplication(ctx, appRelease.ID, UpsertPipelineInput{
		Provider:       model.PipelineProviderJenkins,
		JenkinsJob:     "tag-release-job",
		AutoTrigger:    false,
		AutoTriggerTag: true,
		TagFilter:      "v*,RC_*",
	})
	if err != nil {
		t.Fatalf("Upsert appRelease pipeline failed: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pRelease.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Delete(pRelease)
	})

	// 1) 分支推送仅改了 services/payment/a.go -> 0 触发
	runs, err := pipeSvc.HandleGitWebhook(ctx, webhook.GitPushEvent{
		RepoURLs:     []string{repoURL},
		Branch:       "main",
		ChangedFiles: []string{"services/payment/a.go"},
	})
	if err != nil || len(runs) != 0 {
		t.Fatalf("未命中 watch_paths 不应触发，实际 len=%d err=%v", len(runs), err)
	}

	// 2) 分支推送改了 services/order/handler.go -> 仅触发 appOrder
	runs, err = pipeSvc.HandleGitWebhook(ctx, webhook.GitPushEvent{
		RepoURLs:     []string{repoURL},
		Branch:       "main",
		ChangedFiles: []string{"services/order/handler.go"},
	})
	if err != nil || len(runs) != 1 || runs[0].PipelineID != pOrder.ID {
		t.Fatalf("命中 watch_paths 应仅触发 pOrder，实际 runs=%+v err=%v", runs, err)
	}
	pipeSvc.stopPolling(runs[0].ID)
	_, _ = pipeRepo.UpdateRunStatusIfActive(ctx, runs[0].ID, model.PipelineRunStatusSuccess, nil, nil, nil)

	// 3) Tag 推送 test-123（不匹配 v*,RC_*）-> 0 触发
	runs, err = pipeSvc.HandleGitWebhook(ctx, webhook.GitPushEvent{
		RepoURLs: []string{repoURL},
		Tag:      "test-123",
		IsTag:    true,
	})
	if err != nil || len(runs) != 0 {
		t.Fatalf("未命中 TagFilter 不应触发，实际 len=%d err=%v", len(runs), err)
	}

	// 4) Tag 推送 v1.4.0 -> 触发 pRelease，且注入 GIT_REF=v1.4.0, TAG=v1.4.0
	runs, err = pipeSvc.HandleGitWebhook(ctx, webhook.GitPushEvent{
		RepoURLs: []string{repoURL},
		Tag:      "v1.4.0",
		IsTag:    true,
	})
	if err != nil || len(runs) != 1 || runs[0].PipelineID != pRelease.ID {
		t.Fatalf("Tag v1.4.0 应触发 pRelease，实际 runs=%+v err=%v", runs, err)
	}
	pipeSvc.stopPolling(runs[0].ID)
	if runs[0].Parameters["GIT_REF"] != "v1.4.0" || runs[0].Parameters["TAG"] != "v1.4.0" {
		t.Fatalf("Tag 触发参数应携带 GIT_REF 与 TAG，实际 %+v", runs[0].Parameters)
	}
}

func TestCredentialExpiryScannerAndOutboxDispatch(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:8]

	if err := netguard.SetAllowlist([]string{"127.0.0.1/8", "::1/128"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = netguard.SetAllowlist(nil) })

	credRepo := repository.NewRegistryCredentialRepository(db)
	glRepo := repository.NewGitLabRepoRepository(db)
	buildCredRepo := repository.NewBuildCredentialRepository(db)
	envRepo := repository.NewEnvironmentRepository(db)
	settingRepo := repository.NewSystemSettingRepository(db)
	outboxRepo := repository.NewOutboxRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)

	var receivedPayloads []string
	var mu sync.Mutex
	imSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		mu.Lock()
		receivedPayloads = append(receivedPayloads, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	t.Cleanup(imSrv.Close)

	wecom := notification.NewWecomNotifier(imSrv.URL)
	settingSvc := NewSettingService(settingRepo, notification.NewDynamicNotifier(wecom), nil)
	settingSvc.SetExpiringCredentialRepos(credRepo, glRepo, buildCredRepo, envRepo)

	expAt := time.Now().Add(3 * 24 * time.Hour)
	cred := &model.RegistryCredential{
		Name:        "expiring-harbor-" + suffix,
		Type:        model.CredentialTypeHarbor,
		Username:    "admin",
		Secret:      "secret",
		RegistryURL: "https://harbor.local",
		ExpiresAt:   &expAt,
	}
	if err := db.Create(cred).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("topic = ? AND deployment_id LIKE ?", model.OutboxTopicCredentialExpiry, "cred_expiry:registry_credential:"+cred.ID+":%").
			Delete(&model.NotificationOutbox{})
		db.Unscoped().Delete(cred)
	})

	scanner := NewCredentialExpiryScanner(db, settingSvc)
	day1 := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	scanner.SetNowFn(func() time.Time { return day1 })

	n1, err := scanner.ScanOnce(ctx)
	if err != nil || n1 < 1 {
		t.Fatalf("首轮扫描应至少入队 1 条预警: n=%d err=%v", n1, err)
	}
	// 同一天再次扫描幂等去重：该凭证不再重复入队
	n2, err := scanner.ScanOnce(ctx)
	if err != nil || n2 != 0 {
		t.Fatalf("同日重复扫描应 0 新增入队，实际 n=%d err=%v", n2, err)
	}

	idemKey := fmt.Sprintf("cred_expiry:registry_credential:%s:2026-12-29", cred.ID)
	var row model.NotificationOutbox
	if err := db.Where("topic = ? AND deployment_id = ?", model.OutboxTopicCredentialExpiry, idemKey).First(&row).Error; err != nil {
		t.Fatalf("未找到按幂等键落库的凭证预警记录: %v", err)
	}

	// OutboxDispatcher 派发：跳过非 UUID DeploymentRecord 预载，成功投递企业微信卡片并置 sent
	dispatcher := NewOutboxDispatcher(outboxRepo, deployRepo, wecom)
	dispatcher.ProcessOnce(ctx)

	var updated model.NotificationOutbox
	if err := db.First(&updated, "id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Status != model.OutboxStatusSent {
		t.Fatalf("凭证预警派发后状态应为 sent，实际 %s (last_error=%s)", updated.Status, updated.LastError)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(receivedPayloads) == 0 || !strings.Contains(strings.Join(receivedPayloads, "\n"), cred.Name) {
		t.Fatalf("IM 机器人应收到包含凭证名称 %s 的预警卡片，实际 %+v", cred.Name, receivedPayloads)
	}
}

func TestReleaseTrainAutoAdvancePauseAndSafeRollback(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:8]

	envRepo := repository.NewEnvironmentRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)
	trainRepo := repository.NewReleaseTrainRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	deploySvc := NewDeploymentService(appRepo, envRepo, deployRepo, DefaultArgoCDClientFactory, approvalRepo, nil, time.Hour)
	trainSvc := NewReleaseTrainService(trainRepo, envRepo, appRepo, deployRepo, deploySvc)

	argoSrv, argoState := newFakeArgoWriter(t, "v1.0.0", "Healthy", "Synced")
	env := &model.Environment{
		Name:                    "rt-auto-env-" + suffix,
		EnvType:                 model.EnvTypeGitOps,
		IsActive:                true,
		K8sClusterURL:           "https://kubernetes.default.svc",
		ArgoCDURL:               argoSrv.URL,
		ArgoCDToken:             "tok",
		RollbackRequireApproval: true,
		DefaultApprovers:        model.StringList{"admin"},
	}
	appA := &model.Application{Name: "rt-auto-a-" + suffix, GitRepo: "https://git.local/a.git", CreatedBy: "admin"}
	appB := &model.Application{Name: "rt-auto-b-" + suffix, GitRepo: "https://git.local/b.git", CreatedBy: "admin"}
	for _, r := range []any{env, appA, appB} {
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("environment_id = ?", env.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("environment_id = ?", env.ID).Delete(&model.ReleaseTrain{})
		db.Unscoped().Delete(appA)
		db.Unscoped().Delete(appB)
		db.Unscoped().Delete(env)
	})

	// 为 appA 与 appB 预先造一条具备完整 ArgoUID 核验标识的历史成功部署，供联动回滚验证
	now := time.Now().UTC()
	prevA := &model.DeploymentRecord{
		ApplicationID:         appA.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v1.0.0",
		Status:                model.DeploymentStatusSuccess,
		Operator:              "admin",
		Namespace:             appA.Name,
		ArgoCDApplicationName: ArgoCDApplicationName(appA.Name, env.Name),
		FinishedAt:            &now,
	}
	prevB := &model.DeploymentRecord{
		ApplicationID:         appB.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v1.0.0",
		Status:                model.DeploymentStatusSuccess,
		Operator:              "admin",
		Namespace:             appB.Name,
		ArgoCDApplicationName: ArgoCDApplicationName(appB.Name, env.Name),
		FinishedAt:            &now,
	}
	if err := db.Create(prevA).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(prevB).Error; err != nil {
		t.Fatal(err)
	}
	uidA := argoState.seedDeployment(t, db, prevA, "v1.0.0", true)
	pinExistingDeploymentFixture(t, db, prevA, uidA, true)
	uidB := argoState.seedDeployment(t, db, prevB, "v1.0.0", true)
	pinExistingDeploymentFixture(t, db, prevB, uidB, true)

	adminUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin, Roles: []string{model.RoleAdmin}}
	train, err := trainSvc.Create(ctx, CreateReleaseTrainInput{
		Name:          "auto-train-" + suffix,
		EnvironmentID: env.ID,
		AutoAdvance:   true,
		Items: []CreateReleaseTrainItemInput{
			{ApplicationID: appA.ID, ImageTag: "v2.0.0", WaveOrder: 1},
			{ApplicationID: appB.ID, ImageTag: "v2.0.0", WaveOrder: 2},
		},
	}, adminUser)
	if err != nil || !train.AutoAdvance {
		t.Fatalf("Create with AutoAdvance=true failed: train=%+v err=%v", train, err)
	}

	started, err := trainSvc.Start(ctx, train.ID, adminUser)
	if err != nil || started.CurrentWave != 1 {
		t.Fatalf("Start failed: %+v err=%v", started, err)
	}

	// 验证 Pause (running -> paused) 与恢复 Start (paused -> running)
	paused, err := trainSvc.Pause(ctx, train.ID, adminUser)
	if err != nil || paused.Status != model.ReleaseTrainStatusPaused {
		t.Fatalf("Pause failed: %+v err=%v", paused, err)
	}
	if _, err := trainSvc.Start(ctx, train.ID, adminUser); err != nil {
		t.Fatalf("Resume from paused failed: %v", err)
	}

	// 将 Wave 1 部署置为 success，运行 ReconcileRunningTrains 验证自动推进到 Wave 2
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", *started.Items[0].DeploymentID).
		Updates(map[string]any{"status": model.DeploymentStatusSuccess, "finished_at": &now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := trainSvc.ReconcileRunningTrains(ctx); err != nil {
		t.Fatalf("ReconcileRunningTrains error: %v", err)
	}
	afterReconcile, err := trainSvc.Get(ctx, train.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterReconcile.CurrentWave != 2 || afterReconcile.Items[1].DeploymentID == nil {
		t.Fatalf("AutoAdvance 应自动推进到 Wave 2 并拉起 appB 部署，实际 wave=%d items=%+v", afterReconcile.CurrentWave, afterReconcile.Items)
	}

	// 此时 Wave 2 的 appB 处于在途状态（pending/running 或 pending_approval）：
	// 将其置为 pending_approval 模拟待审阻塞，直接执行发版单 Rollback，必须先自动撤回在途单而不报 409！
	wave2DepID := *afterReconcile.Items[1].DeploymentID
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", wave2DepID).
		Update("status", model.DeploymentStatusPendingApproval).Error; err != nil {
		t.Fatal(err)
	}
	rolled, err := trainSvc.Rollback(ctx, train.ID, "verify safe rollback with active item", adminUser)
	if err != nil {
		t.Fatalf("含在途子项的联动回滚不应报 409，实际失败: %v", err)
	}
	if rolled.Status != model.ReleaseTrainStatusRolledBack {
		t.Fatalf("联动回滚后状态应为 rolled_back，实际 %s", rolled.Status)
	}
	var wave2Dep model.DeploymentRecord
	if err := db.First(&wave2Dep, "id = ?", wave2DepID).Error; err != nil {
		t.Fatal(err)
	}
	if isActiveTrainDeploymentStatus(wave2Dep.Status) {
		t.Fatalf("回滚前在途部署必须已被撤回/中止，实际仍处于 %s", wave2Dep.Status)
	}
}

func TestEnvAutoSleepSchedulerEndToEnd(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	suffix := model.NewUUID()[:8]

	envRepo := repository.NewEnvironmentRepository(db)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	deployRepo := repository.NewDeploymentRepository(db)

	devEnv := &model.Environment{
		Name:             "finops-dev-" + suffix,
		EnvType:          model.EnvTypeGitOps,
		IsActive:         true,
		IsProduction:     false,
		AutoSleepEnabled: true,
		AutoSleepCron:    "20:00",
		AutoWakeCron:     "08:30",
	}
	prodEnv := &model.Environment{
		Name:             "finops-prod-" + suffix,
		EnvType:          model.EnvTypeGitOps,
		IsActive:         true,
		IsProduction:     true,
		AutoSleepEnabled: true,
		AutoSleepCron:    "20:00",
	}
	appRunning := &model.Application{Name: "finops-run-" + suffix, CreatedBy: "ut"}
	appSleeping := &model.Application{Name: "finops-sleep-" + suffix, CreatedBy: "ut"}
	appCron := &model.Application{Name: "finops-cron-" + suffix, CreatedBy: "ut"}
	for _, row := range []any{devEnv, prodEnv, appRunning, appSleeping, appCron} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	bRun := &model.ApplicationGitOpsBinding{ApplicationID: appRunning.ID, EnvironmentID: devEnv.ID, WorkloadKind: model.WorkloadKindDeployment}
	bSleep := &model.ApplicationGitOpsBinding{ApplicationID: appSleeping.ID, EnvironmentID: devEnv.ID, WorkloadKind: model.WorkloadKindStatefulSet}
	bCron := &model.ApplicationGitOpsBinding{ApplicationID: appCron.ID, EnvironmentID: devEnv.ID, WorkloadKind: model.WorkloadKindCronJob}
	bProd := &model.ApplicationGitOpsBinding{ApplicationID: appRunning.ID, EnvironmentID: prodEnv.ID, WorkloadKind: model.WorkloadKindDeployment}
	for _, b := range []*model.ApplicationGitOpsBinding{bRun, bSleep, bCron, bProd} {
		if err := db.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, b := range []*model.ApplicationGitOpsBinding{bRun, bSleep, bCron, bProd} {
			db.Unscoped().Delete(b)
		}
		for _, a := range []*model.Application{appRunning, appSleeping, appCron} {
			db.Unscoped().Delete(a)
		}
		db.Unscoped().Delete(devEnv)
		db.Unscoped().Delete(prodEnv)
	})

	scaler := &fakeAppScaler{}
	sched := NewEnvAutoSleepScheduler(envRepo, bindingRepo, deployRepo, nil)
	sched.SetScaler(scaler)
	sleepingState := map[string]bool{
		appRunning.ID:  false,
		appSleeping.ID: true,
	}
	sched.SetIsSleepingFn(func(_ context.Context, _ *model.Environment, b *model.ApplicationGitOpsBinding) (bool, error) {
		return sleepingState[b.ApplicationID], nil
	})

	loc := time.FixedZone("CST", 8*3600)
	// 1) 20:00 触发休眠：仅非生产 devEnv 的非休眠 Deployment(appRunning) 触发 sleep，跳过已休眠、CronJob 与生产环境
	nightTime := time.Date(2026, 12, 28, 20, 0, 10, 0, loc)
	sched.SetClock(func() time.Time { return nightTime }, loc)
	if err := sched.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// 同一分钟第 2 次 tick 去重不重入
	if err := sched.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(scaler.calls) != 1 || scaler.calls[0].appID != appRunning.ID || scaler.calls[0].action != "sleep" || scaler.calls[0].operator != "system:auto-sleep" {
		t.Fatalf("20:00 自动休眠调用不符: %+v", scaler.calls)
	}

	// 2) 周二 08:30 触发唤醒：仅已休眠 StatefulSet(appSleeping) 触发 wake
	morningTime := time.Date(2026, 12, 29, 8, 30, 5, 0, loc)
	sched.SetClock(func() time.Time { return morningTime }, loc)
	if err := sched.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(scaler.calls) != 2 || scaler.calls[1].appID != appSleeping.ID || scaler.calls[1].action != "wake" || scaler.calls[1].operator != "system:auto-wake" {
		t.Fatalf("08:30 自动唤醒调用不符: %+v", scaler.calls)
	}
}
