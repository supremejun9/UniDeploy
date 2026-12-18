package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

const outboxOperator = "outbox-it-user"

// cleanupOutboxFixture 清理本文件 fixture 数据
func cleanupOutboxFixture() {
	testDB.Exec(`DELETE FROM notification_outbox WHERE deployment_id IN (SELECT id FROM deployment_records WHERE operator = ?)`, outboxOperator)
	testDB.Exec(`DELETE FROM deployment_records WHERE operator = ?`, outboxOperator)
	testDB.Exec(`DELETE FROM environments WHERE name = ?`, "outbox-it-env")
	testDB.Exec(`DELETE FROM applications WHERE name = ?`, "outbox-it-app")
}

// createOutboxFixture 造「应用 + 环境 + 部署记录」，返回部署记录 ID
func createOutboxFixture(t *testing.T) string {
	t.Helper()
	app := &model.Application{
		Name:      "outbox-it-app",
		GitRepo:   "https://git.example.com/team/outbox-it.git",
		CreatedBy: outboxOperator,
	}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:          "outbox-it-env",
		K8sClusterURL: "https://k8s-outbox.example.com:6443",
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		ArgoCDURL:     "https://argocd-outbox.example.com",
		ArgoCDToken:   "outbox-it-argocd-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	record := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v2.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      outboxOperator,
	}
	if err := testDB.Create(record).Error; err != nil {
		t.Fatalf("创建部署记录失败: %v", err)
	}
	return record.ID
}

// enqueueOutbox 针对部署记录入队一条部署终态通知，返回 outbox 行 ID
func enqueueOutbox(t *testing.T, recordID string) string {
	t.Helper()
	outbox := repository.NewOutboxRepository(testDB)
	if err := outbox.EnqueueDeploymentStatus(context.Background(), recordID); err != nil {
		t.Fatalf("入队通知失败: %v", err)
	}
	var row model.NotificationOutbox
	if err := testDB.Where("deployment_id = ? AND topic = ?", recordID, model.OutboxTopicDeploymentStatus).
		Order("created_at DESC").First(&row).Error; err != nil {
		t.Fatalf("查询 outbox 行失败: %v", err)
	}
	return row.ID
}

func getOutboxRow(t *testing.T, id string) model.NotificationOutbox {
	t.Helper()
	var row model.NotificationOutbox
	if err := testDB.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("查询 outbox 行失败: %v", err)
	}
	return row
}

// TestOutboxDispatchFailsThenRetries 通知派发失败链路端到端验证（F-02）：
// 下游 Webhook 持续 500 时，outbox 记录不得被误标已发，
// 而应保持待重试（pending + 指数退避），到达上限后标记 failed
func TestOutboxDispatchFailsThenRetries(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupOutboxFixture()
	t.Cleanup(cleanupOutboxFixture)

	// Mock 下游 IM Webhook：模拟持续 500 报错
	var upstreamCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`upstream exploded`))
	}))
	defer server.Close()

	recordID := createOutboxFixture(t)
	outboxID := enqueueOutbox(t, recordID)

	// 派发器下游为恒 500 的钉钉 Webhook：Send 必须返回 error 并触发 MarkFailed
	dispatcher := service.NewOutboxDispatcher(
		repository.NewOutboxRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		notification.NewDingTalkNotifier(server.URL, ""),
	)
	dispatcher.ProcessOnce(context.Background())

	row := getOutboxRow(t, outboxID)
	if row.Status != model.OutboxStatusPending {
		t.Fatalf("首次派发失败后应保持 pending 待重试，实际 %s", row.Status)
	}
	if row.Attempts != 1 {
		t.Fatalf("首次派发失败后 attempts 应为 1，实际 %d", row.Attempts)
	}
	if row.SentAt != nil {
		t.Fatal("派发失败不得标记 sent_at（此前缺陷：失败误标已发）")
	}
	if row.LastError == "" {
		t.Fatal("派发失败应记录 last_error")
	}

	// 驱动重试到达上限：attempts 推到 4（下一轮失败即为第 5 次 → failed）
	if err := testDB.Model(&model.NotificationOutbox{}).Where("id = ?", outboxID).
		Updates(map[string]any{"attempts": 4, "next_attempt_at": time.Now().Add(-time.Minute)}).Error; err != nil {
		t.Fatalf("推进 attempts 失败: %v", err)
	}
	dispatcher.ProcessOnce(context.Background())

	row = getOutboxRow(t, outboxID)
	if row.Status != model.OutboxStatusFailed {
		t.Fatalf("达到重试上限后应标记 failed，实际 %s (attempts=%d)", row.Status, row.Attempts)
	}
	if row.Attempts != repository.OutboxMaxAttempts() {
		t.Fatalf("attempts 应为上限 %d，实际 %d", repository.OutboxMaxAttempts(), row.Attempts)
	}
	if atomic.LoadInt32(&upstreamCalls) == 0 {
		t.Fatal("下游应至少收到一次请求")
	}

	// failed 记录不再被领取重试
	before := atomic.LoadInt32(&upstreamCalls)
	dispatcher.ProcessOnce(context.Background())
	if got := atomic.LoadInt32(&upstreamCalls) - before; got != 0 {
		t.Fatalf("failed 记录不应再派发，实际新增请求 %d 次", got)
	}
}

// TestOutboxDispatchRecoversAfterFailure 失败后下游恢复：重新入队的通知应成功派发并标记 sent
func TestOutboxDispatchRecoversAfterFailure(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupOutboxFixture()
	t.Cleanup(cleanupOutboxFixture)

	// Mock 下游：先 500 一次，之后恢复正常（模拟下游抖动后自愈）
	var mode int32 = 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&mode) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok"})
	}))
	defer server.Close()

	recordID := createOutboxFixture(t)
	outboxID := enqueueOutbox(t, recordID)

	dispatcher := service.NewOutboxDispatcher(
		repository.NewOutboxRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		notification.NewDingTalkNotifier(server.URL, ""),
	)

	// 第一轮派发失败：不得标记 sent，须保留重试状态
	dispatcher.ProcessOnce(context.Background())
	row := getOutboxRow(t, outboxID)
	if row.Status != model.OutboxStatusPending || row.SentAt != nil {
		t.Fatalf("下游 500 时应保持 pending 且无 sent_at，实际 status=%s sent_at=%v", row.Status, row.SentAt)
	}

	// 下游恢复：将重试时间拨回过去，让派发器可重新领取
	atomic.StoreInt32(&mode, 2)
	if err := testDB.Model(&model.NotificationOutbox{}).Where("id = ?", outboxID).
		Update("next_attempt_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatalf("重置重试时间失败: %v", err)
	}
	dispatcher.ProcessOnce(context.Background())

	row = getOutboxRow(t, outboxID)
	if row.Status != model.OutboxStatusSent {
		t.Fatalf("下游恢复后应派发成功标记 sent，实际 %s (last_error=%s)", row.Status, row.LastError)
	}
	if row.SentAt == nil {
		t.Fatal("派发成功应写入 sent_at")
	}
	if row.LastError != "" {
		t.Fatalf("派发成功应清空 last_error，实际 %q", row.LastError)
	}
}

// TestOutboxDispatchUnknownTopicMarkedFailed 未知主题应立即标记失败而非误标已发
func TestOutboxDispatchUnknownTopicMarkedFailed(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupOutboxFixture()
	t.Cleanup(cleanupOutboxFixture)

	recordID := createOutboxFixture(t)
	row := &model.NotificationOutbox{
		Topic:        "bogus-topic",
		DeploymentID: recordID,
	}
	if err := testDB.Create(row).Error; err != nil {
		t.Fatalf("创建 outbox 行失败: %v", err)
	}

	dispatcher := service.NewOutboxDispatcher(
		repository.NewOutboxRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		&notification.NoopNotifier{},
	)
	dispatcher.ProcessOnce(context.Background())

	got := getOutboxRow(t, row.ID)
	if got.Status != model.OutboxStatusPending && got.Status != model.OutboxStatusFailed {
		t.Fatalf("未知主题不得标记 sent，实际 %s", got.Status)
	}
	if got.SentAt != nil {
		t.Fatal("未知主题不得写入 sent_at")
	}
	if got.Attempts < 1 {
		t.Fatal("未知主题应计一次失败尝试")
	}
}

// TestOutboxDispatchApprovalRequestPayload 审批申请通知派发：
// payload 无审批人时从环境默认审批人回读，且成功派发后标记 sent
func TestOutboxDispatchApprovalRequestPayload(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupOutboxFixture()
	t.Cleanup(cleanupOutboxFixture)

	var gotPayload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer server.Close()

	recordID := createOutboxFixture(t)
	// payload 不带 approvers：应从环境 DefaultApprovers 回读
	outbox := repository.NewOutboxRepository(testDB)
	if err := outbox.EnqueueApprovalRequest(context.Background(), recordID, nil); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	var row model.NotificationOutbox
	if err := testDB.Where("deployment_id = ? AND topic = ?", recordID, model.OutboxTopicApprovalRequest).
		Order("created_at DESC").First(&row).Error; err != nil {
		t.Fatalf("查询 outbox 行失败: %v", err)
	}
	if err := testDB.Model(&model.Environment{}).Where("name = ?", "outbox-it-env").
		Update("default_approvers", model.StringList{"admin-user"}).Error; err != nil {
		t.Fatalf("设置环境默认审批人失败: %v", err)
	}

	dispatcher := service.NewOutboxDispatcher(
		repository.NewOutboxRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		notification.NewDingTalkNotifier(server.URL, ""),
	)
	dispatcher.ProcessOnce(context.Background())

	got := getOutboxRow(t, row.ID)
	if got.Status != model.OutboxStatusSent {
		t.Fatalf("审批申请通知应派发成功，实际 %s (last_error=%s)", got.Status, got.LastError)
	}
	markdown, _ := gotPayload["markdown"].(map[string]any)
	text, _ := markdown["text"].(string)
	if !strings.Contains(text, "@admin-user") {
		t.Fatalf("消息应包含从环境回读的审批人: %s", text)
	}
}
