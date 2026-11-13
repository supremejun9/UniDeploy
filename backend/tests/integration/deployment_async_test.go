package integration

// 批次 3.1（spec 3.1）部署触发异步化集成测试：
// 无审批部署受理即返回 pending（started_at 为空），ArgoCD 写入转后台补偿链，
// 失败收敛 failed 并落 deployment.failed 事件；重启恢复对未开始执行的
// 受理记录重建 spec 重新执行，而非误拉起轮询。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
)

// respond 写入延迟与故障状态；返回 true 表示已写响应状态（调用方不再重复写）
func (h slowArgoResponder) respond(w http.ResponseWriter) bool {
	time.Sleep(h.delay)
	if h.failStatus != 0 {
		w.WriteHeader(h.failStatus)
		return true
	}
	return false
}

type slowArgoResponder struct {
	delay      time.Duration
	failStatus int
}

// startSlowFakeArgoCD 每个请求先 sleep delay 再响应（模拟慢 ArgoCD）：
// failStatus 为 0 时 POST 建应用返回 201（manifest 存入 live 存储，GET 返回其
// spec 含 image.tag——部署轮询比对目标镜像收敛 success，T2 语义）；
// 否则全部请求返回 failStatus（故障注入）
func startSlowFakeArgoCD(t *testing.T, delay time.Duration, failStatus int) *httptest.Server {
	t.Helper()
	r := slowArgoResponder{delay: delay, failStatus: failStatus}
	store := newFakeArgoAppStore()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			r.respond(w)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var manifest map[string]any
		_ = json.NewDecoder(req.Body).Decode(&manifest)
		if failStatus == 0 {
			store.put(manifest)
		}
		if !r.respond(w) {
			w.WriteHeader(http.StatusCreated)
		}
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, req *http.Request) {
		r.respond(w)
		w.Header().Set("Content-Type", "application/json")
		name := strings.TrimPrefix(req.URL.Path, "/api/v1/applications/")
		status := map[string]any{
			"health": map[string]string{"status": "Healthy"},
			"sync":   map[string]string{"status": "Synced"},
		}
		_ = json.NewEncoder(w).Encode(store.response(name, status))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// waitDeploymentConverged 轮询 DB 等待记录到达期望终态
func waitDeploymentConverged(t *testing.T, id string, want string) model.DeploymentRecord {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var rec model.DeploymentRecord
		if err := testDB.Where("id = ?", id).First(&rec).Error; err != nil {
			t.Fatalf("查询部署记录失败: %v", err)
		}
		if rec.Status == want {
			return rec
		}
		time.Sleep(10 * time.Millisecond)
	}
	var rec model.DeploymentRecord
	_ = testDB.Where("id = ?", id).First(&rec).Error
	t.Fatalf("30 秒内未收敛为 %s，当前 %s", want, rec.Status)
	return rec
}

// waitDeploymentFailedEvent 轮询等待失败收敛的终态事件落库
// （finish 内事件发布紧随状态落库，存在先后窗口）
func waitDeploymentFailedEvent(t *testing.T, recordID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var events int64
		if err := testDB.Model(&model.PlatformEvent{}).
			Where("aggregate_id = ? AND topic = ?", recordID, model.TopicDeploymentFailed).
			Count(&events).Error; err != nil {
			t.Fatalf("查询平台事件失败: %v", err)
		}
		if events == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("10 秒内未落 deployment.failed 事件")
}

// cleanupDeploymentRecord 测试结束清理部署记录与事件，
// 避免污染共享测试库上的 DORA/仪表盘统计类用例
func cleanupDeploymentRecord(t *testing.T, recordID string) {
	t.Helper()
	t.Cleanup(func() {
		_ = testDB.Unscoped().Where("aggregate_id = ?", recordID).Delete(&model.PlatformEvent{}).Error
		_ = testDB.Unscoped().Where("deployment_id = ?", recordID).Delete(&model.NotificationOutbox{}).Error
		_ = testDB.Unscoped().Where("id = ?", recordID).Delete(&model.DeploymentRecord{}).Error
	})
}

// TestCreateDeploymentAsyncSlowArgo 慢 ArgoCD（每请求 2s）下：
// CreateDeployment 受理即返回（<500ms，pending 且 started_at 为空），
// 后台链完成后由轮询收敛 success
func TestCreateDeploymentAsyncSlowArgo(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startSlowFakeArgoCD(t, 2*time.Second, 0)
	appID, envID := createAppAndEnv(t, server, "async-slow-svc", "staging-async-slow", argoSrv.URL)

	start := time.Now()
	created := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v1.0.0",
	}), http.StatusCreated, 0)
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("受理应在 500ms 内返回，实际 %s", elapsed)
	}
	var record struct {
		ID        string     `json:"id"`
		Status    string     `json:"status"`
		StartedAt *time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(created.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	cleanupDeploymentRecord(t, record.ID)
	if record.Status != model.DeploymentStatusPending {
		t.Fatalf("受理返回状态应为 pending，实际 %s", record.Status)
	}
	if record.StartedAt != nil {
		t.Fatalf("受理时 started_at 应为空（排队待执行），实际 %v", record.StartedAt)
	}

	// 轮询等待后台链 + 状态轮询收敛 success（ensure 2s + 首个轮询 tick 5s + 状态读取 2s；
	// 20s 上限为 CI 慢环境留余量）
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var rec model.DeploymentRecord
		if err := testDB.Where("id = ?", record.ID).First(&rec).Error; err != nil {
			t.Fatalf("查询部署记录失败: %v", err)
		}
		if rec.Status == model.DeploymentStatusSuccess {
			if rec.FinishedAt == nil {
				t.Fatal("success 终态应写入 finished_at")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	var rec model.DeploymentRecord
	_ = testDB.Where("id = ?", record.ID).First(&rec).Error
	t.Fatalf("10 秒内未达到 success，当前 %s", rec.Status)
}

// TestCreateDeploymentAsyncFailureConverged ArgoCD 全 500：
// 受理仍返回 201，后台链失败后收敛 failed 并落 deployment.failed 事件
func TestCreateDeploymentAsyncFailureConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startSlowFakeArgoCD(t, 0, http.StatusInternalServerError)
	appID, envID := createAppAndEnv(t, server, "async-fail-svc", "staging-async-fail", argoSrv.URL)

	created := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v2.0.0",
	}), http.StatusCreated, 0)
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	cleanupDeploymentRecord(t, record.ID)

	rec := waitDeploymentConverged(t, record.ID, model.DeploymentStatusFailed)
	if rec.FinishedAt == nil {
		t.Fatal("失败收敛应写入 finished_at")
	}
	waitDeploymentFailedEvent(t, rec.ID)
}

// mutateFakeDeployment 修改假 K8s 内存中的 Deployment（模拟绑定后集群被外部改动）
func mutateFakeDeployment(t *testing.T, f *fakeK8s, name string, mutate func(*appsv1.Deployment)) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.deployments {
		if f.deployments[i].Name == name {
			mutate(&f.deployments[i])
			return
		}
	}
	t.Fatalf("fake K8s 中不存在 Deployment %s", name)
}

// TestCreateDeploymentAsyncTakeoverConflict 接管迁移首部署干跑发现工作负载差异（40901）：
// 受理后后台链拒绝写入（ArgoCD 无 patch），记录收敛 failed，用户改走强制执行重发
func TestCreateDeploymentAsyncTakeoverConflict(t *testing.T) {
	// 环境名带运行内唯一后缀：fixture 不清理环境记录，固定名在共享测试库
	// 上 -count=2 重跑会撞 idx_environments_name_active 唯一约束
	fx := newTakeoverFixture(t, fmt.Sprintf("tk-async-%d", time.Now().UnixNano()),
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	// 完成接管绑定：ArgoCD Application 已创建（无 image.tag 参数）
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	waitTaskDone(t, fx.server, taskID)
	// 清理接管任务残留：DORA 部署频率统计会计入
	// status=success 且 argocd_app_name 非空的 item（共享测试库污染仪表盘用例）
	t.Cleanup(func() {
		_ = testDB.Unscoped().Where("task_id = ?", taskID).Delete(&model.TakeoverItem{}).Error
		_ = testDB.Unscoped().Where("id = ?", taskID).Delete(&model.TakeoverTask{}).Error
	})

	// 绑定后集群 live 被外部修改：注入模板渲染外的容器环境变量 → 干跑必出非预期差异
	mutateFakeDeployment(t, fx.k8s, "office-bpm", func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Containers[0].Env = append(d.Spec.Template.Spec.Containers[0].Env,
			corev1.EnvVar{Name: "EXTRA", Value: "external-edit"})
	})

	var app model.Application
	if err := testDB.Where("name = ? AND takeover->>'environment_id' = ?", "office-bpm", fx.envID).
		First(&app).Error; err != nil {
		t.Fatalf("查询接管应用失败: %v", err)
	}

	created := requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/deployments", adminTok, map[string]any{
		"application_id": app.ID,
		"environment_id": fx.envID,
		"image_tag":      "v1.0.1",
	}), http.StatusCreated, 0)
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	cleanupDeploymentRecord(t, record.ID)

	rec := waitDeploymentConverged(t, record.ID, model.DeploymentStatusFailed)
	if rec.FinishedAt == nil {
		t.Fatal("失败收敛应写入 finished_at")
	}
	// 干跑拦截：ArgoCD Application 不得被 patch/重建（create 仍为接管时的 1 次）
	if fx.argo.putCount != 0 || fx.argo.createCount != 1 {
		t.Fatalf("40901 拦截后不应写入 ArgoCD：create=%d put=%d", fx.argo.createCount, fx.argo.putCount)
	}
	waitDeploymentFailedEvent(t, rec.ID)
}

// startArgoCDNotFoundUntilCreated 证伪 startPolling 回归的假 ArgoCD：
// 应用创建（POST）前 GET 一律 404（ErrApplicationNotFound 语义，轮询拿不到状态
// 无法误收敛），创建后 GET 返回 Healthy/Synced。createCount 供断言执行链真的
// 走 EnsureApplicationSafe 写入
func startArgoCDNotFoundUntilCreated(t *testing.T) (*httptest.Server, func() int64) {
	t.Helper()
	var created atomic.Bool
	var createCount atomic.Int64
	// 创建（POST）后的 manifest 存入 live 存储，GET 返回其 spec 含 image.tag
	store := newFakeArgoAppStore()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var manifest map[string]any
		_ = json.NewDecoder(r.Body).Decode(&manifest)
		store.put(manifest)
		created.Store(true)
		createCount.Add(1)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !created.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"application not found"}`))
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		status := map[string]any{
			"health": map[string]string{"status": "Healthy"},
			"sync":   map[string]string{"status": "Synced"},
		}
		_ = json.NewEncoder(w).Encode(store.response(name, status))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, createCount.Load
}

// TestRecoverQueuedDeploymentReexecutes 重启恢复：pending 且 started_at 为空的
// 受理记录（ArgoCD 未写入）应重建 spec 重新走后台执行链并收敛 success，
// 而不是被 startPolling 拿 ArgoCD 旧状态误收敛
func TestRecoverQueuedDeploymentReexecutes(t *testing.T) {
	server := newTestServer(t)
	// fake ArgoCD：创建前 GET 404——若恢复错误地直接 startPolling，
	// 轮询拿不到任何状态，30s 内必然无法收敛 success（证伪回归）
	argoSrv, createCount := startArgoCDNotFoundUntilCreated(t)
	appID, envID := createAppAndEnv(t, server, "recover-queued-svc", "staging-recover-queued", argoSrv.URL)

	sweepInFlightRecords(t)

	// 世界状态：受理后（ArgoCD 写入前）进程重启，记录停留 pending 且 started_at 为空
	record := &model.DeploymentRecord{
		ApplicationID:         appID,
		EnvironmentID:         envID,
		ImageTag:              "v9.9.9",
		Status:                model.DeploymentStatusPending,
		Operator:              "recover-queued",
		ArgoCDApplicationName: "recover-queued-svc-staging-recover-queued",
		TargetRevision:        strPtr("main"),
		Path:                  strPtr("k8s/staging-recover-queued"),
		Namespace:             "recover-queued-svc",
	}
	if err := testDB.Create(record).Error; err != nil {
		t.Fatalf("造受理记录 fixture 失败: %v", err)
	}
	cleanupDeploymentRecord(t, record.ID)

	deploySvc, _ := newRecoveryServices()
	recovered, expired, err := deploySvc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}
	if recovered != 1 || expired != 0 {
		t.Fatalf("应重建执行 1 条排队记录，实际 recovered=%d expired=%d", recovered, expired)
	}

	// 重新执行后由轮询收敛到 success（创建应用后 fake ArgoCD 返回 Healthy+Synced），
	// 且执行链真的写入过 ArgoCD（create 计数 ≥1）
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if deploymentStatusByID(t, record.ID).Status == model.DeploymentStatusSuccess {
			if got := createCount(); got < 1 {
				t.Fatalf("恢复执行应写入 ArgoCD Application，实际 create=%d 次", got)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("恢复执行后 30 秒内未达到 success，实际 %s", deploymentStatusByID(t, record.ID).Status)
}

func strPtr(s string) *string { return &s }

// TestQueuedDeploymentIgnoresArgoCDWebhook 排队中受理记录（pending 且 started_at
// 为空）不消费 ArgoCD Webhook：等待执行槽位的窗口内同应用外部 sync 触发的
// 状态推送不代表本次部署——旧终态不得误收敛排队记录，非终态不得把 started_at
// 仍为空的记录误推 running；放行执行位后记录照常执行并收敛 success
func TestQueuedDeploymentIgnoresArgoCDWebhook(t *testing.T) {
	gate := newQueueGate()
	argoSrv := startBlockingFakeArgoCD(t, gate)
	t.Cleanup(gate.releaseAll)

	var deploySvc *service.DeploymentService
	server := newTestServer(t,
		withWebhookToken("whs-secret"),
		withDeploySvcHook(func(s *service.DeploymentService) { deploySvc = s }))
	deploySvc.SetMaxInflight(1)

	nameSuffix := fmt.Sprintf("%d", time.Now().UnixNano())
	appID, envID := createAppAndEnv(t, server,
		fmt.Sprintf("queue-wh-hold-%s", nameSuffix),
		fmt.Sprintf("staging-queue-wh-hold-%s", nameSuffix), argoSrv.URL)
	queuedAppID, queuedEnvID := createAppAndEnv(t, server,
		fmt.Sprintf("queue-wh-queued-%s", nameSuffix),
		fmt.Sprintf("staging-queue-wh-queued-%s", nameSuffix), argoSrv.URL)

	// 第一个受理占满唯一执行位（ensure 阻塞在闸门，started_at 已落库）
	hold := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v1.0.0",
	}), http.StatusCreated, 0)
	var holdRec struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(hold.Data, &holdRec)
	cleanupDeploymentRecord(t, holdRec.ID)
	waitDeploymentStarted(t, holdRec.ID)

	// 第二个受理进入排队（pending 且 started_at 为空）
	queued := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": queuedAppID,
		"environment_id": queuedEnvID,
		"image_tag":      "v2.0.0",
	}), http.StatusCreated, 0)
	var queuedRec struct {
		ID   string `json:"id"`
		Name string `json:"argocd_application_name"`
	}
	if err := json.Unmarshal(queued.Data, &queuedRec); err != nil {
		t.Fatalf("解析排队记录失败: %v", err)
	}
	cleanupDeploymentRecord(t, queuedRec.ID)
	assertStillQueued(t, queuedRec.ID)

	postArgoWebhook := func(health string, sync string) {
		t.Helper()
		w := doRawRequest(t, server, httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"type": "ApplicationStatusChanged",
			"application": map[string]any{
				"metadata": map[string]any{"name": queuedRec.Name},
				"status": map[string]any{
					"health": map[string]any{"status": health},
					"sync":   map[string]any{"status": sync},
				},
			},
		}, "whs-secret"))
		if w.Code != http.StatusOK {
			t.Fatalf("Webhook 应返回 200，实际 %d，响应: %s", w.Code, w.Body.String())
		}
	}

	// 旧终态事件（外部 sync 已达 Healthy/Synced）不得收敛排队记录
	postArgoWebhook("Healthy", "Synced")
	assertStillQueued(t, queuedRec.ID)
	// 非终态事件不得把排队记录误推 running
	postArgoWebhook("Progressing", "Progressing")
	assertStillQueued(t, queuedRec.ID)

	// 放行全部闸门：排队记录获得执行位，照常写入 ArgoCD 并经轮询收敛 success
	gate.releaseAll()
	waitDeploymentConverged(t, queuedRec.ID, model.DeploymentStatusSuccess)
}

// assertStillQueued 断言记录停留排队态：status=pending 且 started_at 为空
func assertStillQueued(t *testing.T, id string) {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Where("id = ?", id).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if rec.Status != model.DeploymentStatusPending {
		t.Fatalf("排队记录不应被 Webhook 推进，期望仍 pending，实际 %s", rec.Status)
	}
	if rec.StartedAt != nil {
		t.Fatalf("排队记录 started_at 应为空，实际 %v", rec.StartedAt)
	}
}
