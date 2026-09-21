package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// retention 测试的 fixture 标记：audit 按 action 前缀、outbox 按固定 deployment_id 定位
const (
	retentionAuditActionOld = "retention-it.old"
	retentionAuditActionNew = "retention-it.new"
	retentionOutboxDeployID = "00000000-0000-0000-0000-0000000e7e57"
)

func cleanupRetentionFixture() {
	testDB.Exec(`DELETE FROM audit_logs WHERE action IN (?, ?)`, retentionAuditActionOld, retentionAuditActionNew)
	testDB.Exec(`DELETE FROM notification_outbox WHERE deployment_id = ?`, retentionOutboxDeployID)
}

func createRetentionAudit(t *testing.T, action string, age time.Duration) {
	t.Helper()
	entry := &model.AuditLog{
		ActorUsername: "retention-it-user",
		Action:        action,
		ResourceType:  "test",
		CreatedAt:     time.Now().Add(-age),
	}
	if err := testDB.Create(entry).Error; err != nil {
		t.Fatalf("造审计 fixture 失败: %v", err)
	}
}

func createRetentionOutbox(t *testing.T, status string, age time.Duration) string {
	t.Helper()
	past := time.Now().Add(-age)
	row := &model.NotificationOutbox{
		Topic:         model.OutboxTopicDeploymentStatus,
		DeploymentID:  retentionOutboxDeployID,
		Status:        status,
		NextAttemptAt: past,
		CreatedAt:     past,
		UpdatedAt:     past,
	}
	if status == model.OutboxStatusSent {
		now := time.Now()
		row.SentAt = &now
	}
	if err := testDB.Create(row).Error; err != nil {
		t.Fatalf("造 outbox fixture 失败: %v", err)
	}
	return row.ID
}

func countRetentionAudit(t *testing.T, action string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.AuditLog{}).Where("action = ?", action).Count(&n).Error; err != nil {
		t.Fatalf("查询审计行失败: %v", err)
	}
	return n
}

func countRetentionOutbox(t *testing.T, status string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("deployment_id = ? AND status = ?", retentionOutboxDeployID, status).
		Count(&n).Error; err != nil {
		t.Fatalf("查询 outbox 行失败: %v", err)
	}
	return n
}

// TestRetention R07 保留策略：分批清理只删超过保留期的行——
// audit_logs 按 created_at 全量过期即删；outbox 仅删终态（sent/failed），pending 不动
func TestRetention(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRetentionFixture()
	defer cleanupRetentionFixture()

	// 造数：audit 旧（200 天，超 180 天保留期）/ 新（1 天）；
	// outbox sent 旧（40 天，超 30 天保留期）/ pending 旧（40 天，在途不清理）
	createRetentionAudit(t, retentionAuditActionOld, 200*24*time.Hour)
	createRetentionAudit(t, retentionAuditActionNew, 24*time.Hour)
	sentID := createRetentionOutbox(t, model.OutboxStatusSent, 40*24*time.Hour)
	createRetentionOutbox(t, model.OutboxStatusPending, 40*24*time.Hour)

	retentionSvc := service.NewRetentionService(
		repository.NewAuditRepository(testDB),
		repository.NewOutboxRepository(testDB),
		repository.NewArtifactRepository(testDB),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("audit_logs 只删超期行", func(t *testing.T) {
		deleted, err := retentionSvc.CleanAuditLogs(ctx, 180*24*time.Hour)
		if err != nil {
			t.Fatalf("清理审计日志失败: %v", err)
		}
		if deleted < 1 {
			t.Fatalf("应至少删除 1 条过期审计，实际 %d", deleted)
		}
		if n := countRetentionAudit(t, retentionAuditActionOld); n != 0 {
			t.Fatalf("超期审计应被删除，剩余 %d", n)
		}
		if n := countRetentionAudit(t, retentionAuditActionNew); n != 1 {
			t.Fatalf("未超期审计应保留，实际 %d", n)
		}
	})

	t.Run("outbox 只删终态行", func(t *testing.T) {
		deleted, err := retentionSvc.CleanOutbox(ctx, 30*24*time.Hour)
		if err != nil {
			t.Fatalf("清理 outbox 失败: %v", err)
		}
		if deleted < 1 {
			t.Fatalf("应至少删除 1 条终态通知，实际 %d", deleted)
		}
		var left int64
		if err := testDB.Model(&model.NotificationOutbox{}).Where("id = ?", sentID).Count(&left).Error; err != nil {
			t.Fatalf("查询已删行失败: %v", err)
		}
		if left != 0 {
			t.Fatal("超期 sent 记录应被删除")
		}
		if n := countRetentionOutbox(t, model.OutboxStatusPending); n != 1 {
			t.Fatalf("pending 在途记录不得清理，实际 %d", n)
		}
	})
}

// TestAuditLoginFailure R06：登录失败同样落审计——操作人取请求体 username，
// 密码命中打码词表不得明文出现，成败以 status_code 区分
func TestAuditLoginFailure(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	const actor = "audit-login-fail-user"
	defer testDB.Exec(`DELETE FROM audit_logs WHERE actor_username = ? AND action = 'login'`, actor)

	for i := 0; i < 5; i++ {
		w := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": actor,
			"password": "wrong-plain-password",
		})
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次登录失败应返回 401，实际 %d，响应: %s", i+1, w.Code, w.Body.String())
		}
	}

	// 审计写入为异步，轮询等待 5 条 login 失败记录
	deadline := time.Now().Add(5 * time.Second)
	var entries []model.AuditLog
	for time.Now().Before(deadline) {
		if err := testDB.Where("action = ? AND actor_username = ?", "login", actor).
			Order("created_at").Find(&entries).Error; err != nil {
			t.Fatalf("查询登录审计失败: %v", err)
		}
		if len(entries) >= 5 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(entries) < 5 {
		t.Fatalf("5 秒内应查到 5 条 login 失败审计，实际 %d", len(entries))
	}
	for _, entry := range entries {
		if entry.StatusCode == nil || *entry.StatusCode != http.StatusUnauthorized {
			t.Fatalf("登录失败审计应记录 401: %+v", entry.StatusCode)
		}
		detail, _ := json.Marshal(entry.Detail)
		if strings.Contains(string(detail), "wrong-plain-password") {
			t.Fatal("审计详情不得包含明文密码")
		}
		if !strings.Contains(string(detail), "[REDACTED]") {
			t.Fatalf("密码字段应被打码: %s", detail)
		}
	}
}
