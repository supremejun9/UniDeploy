package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// 生产就绪第 15 项：审计发件箱派发器——请求内即时投递失败/进程崩溃遗留的
// pending 事件由 ProcessOnce 补派；失败按退避重试，达上限转 failed 可观测

func newAuditDispatcherFixture(t *testing.T) *AuditOutboxDispatcher {
	t.Helper()
	db := testServiceDB(t)
	t.Cleanup(func() {
		db.Exec("DELETE FROM audit_outbox WHERE dedupe_key LIKE 'ut-aobd-%'")
		db.Exec("DELETE FROM audit_logs WHERE action LIKE 'ut.aobd.%'")
	})
	return NewAuditOutboxDispatcher(repository.NewAuditOutboxRepository(db))
}

func seedAuditOutboxPayload(t *testing.T, payload model.JSONValue) string {
	t.Helper()
	db := testServiceDB(t)
	key := "ut-aobd-" + uuid.NewString()
	row := &model.AuditOutbox{ID: model.NewUUID(), DedupeKey: key, Payload: payload}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("种子发件箱行失败: %v", err)
	}
	return key
}

func auditOutboxStatus(t *testing.T, key string) *model.AuditOutbox {
	t.Helper()
	db := testServiceDB(t)
	var row model.AuditOutbox
	if err := db.Where("dedupe_key = ?", key).First(&row).Error; err != nil {
		t.Fatalf("读取发件箱行失败: %v", err)
	}
	return &row
}

// 补派成功：pending 行经 ProcessOnce 投递到 audit_logs 并标记 sent
func TestAuditDispatcherDeliversPending(t *testing.T) {
	dispatcher := newAuditDispatcherFixture(t)
	key := seedAuditOutboxPayload(t, model.JSONValue{
		"id": model.NewUUID(), "action": "ut.aobd.ok", "resource_type": "ut", "actor_username": "ut",
	})

	dispatcher.ProcessOnce(context.Background())

	row := auditOutboxStatus(t, key)
	if row.Status != model.OutboxStatusSent {
		t.Fatalf("补派后状态 = %s, want sent", row.Status)
	}
	db := testServiceDB(t)
	var count int64
	db.Model(&model.AuditLog{}).Where("id = ?", row.ID).Count(&count)
	if count != 1 {
		t.Fatalf("补派后审计应恰好 1 条，实际 %d", count)
	}
}

// 投递失败：attempts 递增、保持 pending 待退避重试；下次到期可再派成功
func TestAuditDispatcherRetriesThenSucceeds(t *testing.T) {
	dispatcher := newAuditDispatcherFixture(t)
	key := seedAuditOutboxPayload(t, model.JSONValue{
		"id": 123, "action": "ut.aobd.bad", "resource_type": "ut", "actor_username": "ut",
	})

	dispatcher.ProcessOnce(context.Background())
	row := auditOutboxStatus(t, key)
	if row.Status != model.OutboxStatusPending || row.Attempts != 1 {
		t.Fatalf("首轮失败应 pending+attempts=1，实际 status=%s attempts=%d", row.Status, row.Attempts)
	}

	// 修复快照并到期，下一轮派发成功
	db := testServiceDB(t)
	payload := model.JSONValue{"id": model.NewUUID(), "action": "ut.aobd.bad", "resource_type": "ut", "actor_username": "ut"}
	db.Model(&model.AuditOutbox{}).Where("dedupe_key = ?", key).Updates(map[string]any{
		"payload": payload, "next_attempt_at": time.Now().Add(-time.Minute),
	})
	dispatcher.ProcessOnce(context.Background())
	row = auditOutboxStatus(t, key)
	if row.Status != model.OutboxStatusSent {
		t.Fatalf("修复后应补派成功，实际 status=%s attempts=%d", row.Status, row.Attempts)
	}
}
