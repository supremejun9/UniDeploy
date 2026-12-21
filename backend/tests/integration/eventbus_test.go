package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// webhookRecorder 出站 Webhook 接收器：记录请求头与原始请求体（并发安全）
type webhookRecorder struct {
	mu     sync.Mutex
	bodies [][]byte
	sigs   []string
}

func (r *webhookRecorder) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sigs = append(r.sigs, req.Header.Get("X-UniDeploy-Signature"))
		r.bodies = append(r.bodies, body)
		w.WriteHeader(http.StatusOK)
	}
}

func (r *webhookRecorder) snapshot() ([][]byte, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.bodies))
	copy(out, r.bodies)
	return out, append([]string(nil), r.sigs...)
}

func verifyWebhookSignature(t *testing.T, secret string, body []byte, sig string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		t.Fatalf("HMAC 签名校验失败：got=%s want=%s", sig, want)
	}
}

func waitForPlatformEvent(t *testing.T, topic, recordID string) model.PlatformEvent {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var evt model.PlatformEvent
		if err := testDB.Where("topic = ? AND aggregate_id = ?", topic, recordID).First(&evt).Error; err == nil {
			return evt
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("30 秒内未出现部署 %s 的 %s 事件", recordID, topic)
	return model.PlatformEvent{}
}

// runEventDispatch 手动驱动一轮事件分发（集成测试不启动后台分发循环）
func runEventDispatch(t *testing.T, dispatcher *eventbus.Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dispatcher.ProcessOnce(ctx)
}

// cleanEventBusTables 清理事件总线相关表：测试共享同一数据库，
// 前序测试的事件残留会让「最新事件」断言与分发状态断言失真
func cleanEventBusTables(t *testing.T) {
	t.Helper()
	if err := testDB.Exec("TRUNCATE TABLE platform_events").Error; err != nil {
		t.Fatalf("清理 platform_events 失败: %v", err)
	}
	if err := testDB.Exec("TRUNCATE TABLE notification_outbox").Error; err != nil {
		t.Fatalf("清理 notification_outbox 失败: %v", err)
	}
}

// TestEventBusDeploymentToWebhook 验收链路（任务包 09 R27）：
// 部署成功 → platform_events 有记录（created/succeeded）→ 分发后
// webhook 订阅者收到带正确 HMAC-SHA256 签名的 POST，通知订阅者转写 outbox
func TestEventBusDeploymentToWebhook(t *testing.T) {
	cleanEventBusTables(t)
	recorder := &webhookRecorder{}
	webhookSrv := httptest.NewServer(recorder.handler())
	t.Cleanup(webhookSrv.Close)
	secret := "it-webhook-secret"

	server := newTestServer(t)
	// 配置出站 Webhook（保存即生效，secret 加密落库）
	requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/settings/webhooks", adminTok, map[string]any{
		"enabled": true,
		"urls":    []string{webhookSrv.URL},
		"secret":  secret,
	}), http.StatusOK, 0)

	// 免审批部署走完整流程（假 ArgoCD 前两次 Progressing 后立即 Healthy/Synced）
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID, envID := createAppAndEnv(t, server, "eventbus-svc", "staging-events-webhook", argocdSrv.URL)
	recordID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.0.0")

	// deployment.created 事件随业务写入落库（payload 携带应用归属，不含密钥）
	created := waitForPlatformEvent(t, model.TopicDeploymentCreated, recordID)
	if created.AggregateType != model.AggregateDeployment || created.AggregateID != recordID {
		t.Fatalf("deployment.created 事件不合法: %+v", created)
	}
	if created.Payload["application_id"] != appID {
		t.Fatalf("deployment.created payload 缺少 application_id: %v", created.Payload)
	}

	// 等待部署收敛 success（轮询终态路径发布 deployment.succeeded）
	succeeded := waitForPlatformEvent(t, model.TopicDeploymentSucceeded, recordID)
	if succeeded.Payload["status"] != model.DeploymentStatusSuccess {
		t.Fatalf("deployment.succeeded payload 状态不正确: %v", succeeded.Payload)
	}

	// 手动驱动事件分发：通知转写 + 出站 Webhook
	dispatcher := eventbus.NewDispatcher(
		repository.NewPlatformEventRepository(testDB),
		eventbus.NewNotificationBridge(repository.NewOutboxRepository(testDB)),
		eventbus.NewWebhookSubscriber(repository.NewSystemSettingRepository(testDB)),
	)
	runEventDispatch(t, dispatcher)

	// 事件标记为已分发
	var after model.PlatformEvent
	if err := testDB.Where("id = ?", succeeded.ID).First(&after).Error; err != nil {
		t.Fatalf("查询事件失败: %v", err)
	}
	if after.Status != model.EventStatusSent {
		t.Fatalf("事件应标记为 sent，实际 %s（last_error=%s）", after.Status, after.LastError)
	}

	// Webhook 收到 created+succeeded 两次投递，签名均可用同一密钥验证
	bodies, sigs := recorder.snapshot()
	if len(bodies) < 2 {
		t.Fatalf("Webhook 应收到两次投递，实际 %d 次", len(bodies))
	}
	topics := map[string]bool{}
	for i, body := range bodies {
		verifyWebhookSignature(t, secret, body, sigs[i])
		var parsed struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("解析 Webhook 请求体失败: %v", err)
		}
		topics[parsed.Topic] = true
	}
	if !topics[model.TopicDeploymentCreated] || !topics[model.TopicDeploymentSucceeded] {
		t.Fatalf("Webhook 收到的主题不完整: %v", topics)
	}

	// 通知订阅者已把终态事件转写进通知 outbox（outbox 表保留给通知）
	var notified int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("topic = ? AND deployment_id = ?", model.OutboxTopicDeploymentStatus, succeeded.AggregateID).
		Count(&notified).Error; err != nil {
		t.Fatalf("查询通知 outbox 失败: %v", err)
	}
	if notified == 0 {
		t.Fatal("部署终态事件应被通知订阅者转写进 outbox")
	}
}

// TestEventBusApprovalEvents 审批路径事件（任务包 09 R27）：
// requested/approved 在 approval_repository 业务事务内落库
func TestEventBusApprovalEvents(t *testing.T) {
	cleanEventBusTables(t)
	server := newTestServer(t)
	argocdSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "eventbus-approval-svc", "staging-eventbus", argocdSrv.URL)
	envID := createApprovalEnv(t, server, "prod-eventbus", argocdSrv.URL)

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v2.0.0")
	if recordID == "" {
		t.Fatal("应创建部署记录")
	}

	// approval.requested 与部署/审批单同事务落库，payload 携带审批人列表
	requested := waitForPlatformEvent(t, model.TopicApprovalRequested, recordID)
	if requested.AggregateID != recordID {
		t.Fatalf("approval.requested 聚合 ID 应为部署 ID，实际 %s", requested.AggregateID)
	}
	if multi, _ := requested.Payload["multi_step"].(bool); multi {
		t.Fatalf("单级审批 approval.requested 不应带 multi_step 标记: %v", requested.Payload)
	}
	approvers, _ := requested.Payload["approvers"].([]any)
	if len(approvers) == 0 || approvers[0] != "admin-user" {
		t.Fatalf("approval.requested 应携带审批人列表: %v", requested.Payload)
	}
	var createdEvt model.PlatformEvent
	if err := testDB.Where("topic = ? AND aggregate_id = ?", model.TopicDeploymentCreated, recordID).
		First(&createdEvt).Error; err != nil {
		t.Fatal("deployment.created 事件应与审批路径同事务落库")
	}
	// 审批路径 payload 与免审批路径对齐（D9）：携带环境名/命名空间/应用名
	if createdEvt.Payload["environment_name"] != "prod-eventbus" ||
		createdEvt.Payload["application_name"] != "eventbus-approval-svc" ||
		createdEvt.Payload["namespace"] != "eventbus-approval-svc" {
		t.Fatalf("审批路径 deployment.created payload 缺少可读字段: %v", createdEvt.Payload)
	}
	// 单级审批申请通知：分发后转写一条 approval_request（无多级步骤事件，不得重复/遗漏）
	dispatcher := eventbus.NewDispatcher(
		repository.NewPlatformEventRepository(testDB),
		eventbus.NewNotificationBridge(repository.NewOutboxRepository(testDB)),
	)
	runEventDispatch(t, dispatcher)
	var requestOutbox int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("deployment_id = ? AND topic = ?", recordID, model.OutboxTopicApprovalRequest).
		Count(&requestOutbox).Error; err != nil {
		t.Fatal(err)
	}
	if requestOutbox != 1 {
		t.Fatalf("单级审批申请应转写 1 条通知，实际 %d", requestOutbox)
	}

	// 审批通过：approval.approved 事务内落库
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)
	approved := waitForPlatformEvent(t, model.TopicApprovalApproved, recordID)
	if approved.Payload["status"] != model.ApprovalStatusApproved {
		t.Fatalf("approval.approved 事件不正确: %+v", approved)
	}

	executedEvt := waitForPlatformEvent(t, model.TopicDeploymentStarted, recordID)
	if executedEvt.Payload["status"] != model.DeploymentStatusPending || deploymentStatusByID(t, recordID).AppliedAt == nil {
		t.Fatalf("deployment.started 必须在外部写入确认后发布: %v", executedEvt.Payload)
	}
	_ = waitForPlatformEvent(t, model.TopicDeploymentSucceeded, recordID)
	var createdCount int64
	if err := testDB.Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_id = ?", model.TopicDeploymentCreated, recordID).Count(&createdCount).Error; err != nil || createdCount != 1 {
		t.Fatalf("审批受理必须只有一条 deployment.created: count=%d err=%v", createdCount, err)
	}
}

// TestDeploymentEventPayloadEnv 部署事件 payload 可读性（D9）：
// created 事件必须携带环境名/命名空间/应用名，webhook 订阅方无需反查平台即可识别目标；
// 环境名含「-」（staging-2）用于覆盖 EnvName 拆分类降级场景
func TestDeploymentEventPayloadEnv(t *testing.T) {
	cleanEventBusTables(t)
	server := newTestServer(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID, envID := createAppAndEnv(t, server, "eventbus-envname-svc", "staging-2", argocdSrv.URL)

	recordID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.0.0")
	created := waitForPlatformEvent(t, model.TopicDeploymentCreated, recordID)
	if created.Payload["environment_name"] != "staging-2" {
		t.Fatalf("deployment.created payload environment_name 应为环境名: %v", created.Payload)
	}
	if created.Payload["namespace"] != "eventbus-envname-svc" {
		t.Fatalf("deployment.created payload namespace 应为记录 namespace（应用名）: %v", created.Payload)
	}
	if created.Payload["application_name"] != "eventbus-envname-svc" {
		t.Fatalf("deployment.created payload application_name 应为应用名: %v", created.Payload)
	}

	// 终态事件同样携带可读字段（Terminal 路径经 Preload 加载记录）
	succeeded := waitForPlatformEvent(t, model.TopicDeploymentSucceeded, recordID)
	if succeeded.Payload["environment_name"] != "staging-2" ||
		succeeded.Payload["application_name"] != "eventbus-envname-svc" ||
		succeeded.Payload["namespace"] != "eventbus-envname-svc" {
		t.Fatalf("deployment.succeeded payload 缺少可读字段: %v", succeeded.Payload)
	}
}
