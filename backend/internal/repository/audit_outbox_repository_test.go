package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// 生产就绪第 15 项：审计发件箱——入队幂等、即时投递、重试与终态清理

func newAuditOutboxFixture(t *testing.T) (*AuditOutboxRepository, *AuditRepository) {
	t.Helper()
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.AuditLog{}, &model.AuditOutbox{}); err != nil {
		t.Fatalf("迁移审计表失败: %v", err)
	}
	t.Cleanup(func() {
		db.Exec("DELETE FROM audit_outbox WHERE dedupe_key LIKE 'ut-aob-%'")
		db.Exec("DELETE FROM audit_logs WHERE action LIKE 'ut.aob.%'")
	})
	return NewAuditOutboxRepository(db), NewAuditRepository(db)
}

func newAuditEntry(action string) *model.AuditLog {
	return &model.AuditLog{
		Action:        action,
		ResourceType:  "ut",
		ActorUsername: "ut",
	}
}

// RecordAudit：同步入队并在常态下即时投递，审计查询立即可见；
// 同一 dedupe_key 重放不产生重复审计（主键与去重键双重幂等）
func TestRecordAuditDeliversImmediatelyAndDedupes(t *testing.T) {
	outbox, _ := newAuditOutboxFixture(t)
	db := outbox.db
	ctx := context.Background()
	key := "ut-aob-" + uuid.NewString()

	entry := newAuditEntry("ut.aob.immediate")
	if err := outbox.RecordAudit(ctx, key, entry); err != nil {
		t.Fatalf("RecordAudit 失败: %v", err)
	}
	var got model.AuditLog
	if err := db.Where("id = ?", entry.ID).First(&got).Error; err != nil {
		t.Fatalf("即时投递后审计应立即可见: %v", err)
	}
	if got.Action != "ut.aob.immediate" || got.ActorUsername != "ut" {
		t.Fatalf("审计内容不符: %+v", got)
	}
	var row model.AuditOutbox
	if err := db.Where("dedupe_key = ?", key).First(&row).Error; err != nil {
		t.Fatalf("发件箱行应存在: %v", err)
	}
	if row.Status != model.OutboxStatusSent || row.ID != entry.ID {
		t.Fatalf("发件箱状态不符: status=%s id=%s", row.Status, row.ID)
	}

	// 同键重放（新 ID、新内容）：静默跳过，不产生第二条审计
	replay := newAuditEntry("ut.aob.immediate")
	if err := outbox.RecordAudit(ctx, key, replay); err != nil {
		t.Fatalf("重放入队应幂等成功: %v", err)
	}
	var count int64
	db.Model(&model.AuditLog{}).Where("action = ?", "ut.aob.immediate").Count(&count)
	if count != 1 {
		t.Fatalf("同去重键重放产生了重复审计，count=%d", count)
	}
}

// 即时投递失败的行保持 pending 可重试：投递成功幂等，永久失败可观测
func TestAuditOutboxRetryAndFailureVisibility(t *testing.T) {
	outbox, _ := newAuditOutboxFixture(t)
	db := outbox.db
	ctx := context.Background()

	// 快照字段类型非法（id 非字符串）→ 投递必然失败
	bad := &model.AuditOutbox{
		ID:        model.NewUUID(),
		DedupeKey: "ut-aob-bad-" + uuid.NewString(),
		Payload:   model.JSONValue{"id": 123, "action": "ut.aob.bad", "actor_username": "ut", "resource_type": "ut"},
	}
	if err := db.Create(bad).Error; err != nil {
		t.Fatalf("种子失败行失败: %v", err)
	}
	rows, err := outbox.ClaimPending(ctx, 50)
	if err != nil {
		t.Fatalf("领取待投递行失败: %v", err)
	}
	var claimed *model.AuditOutbox
	for i := range rows {
		if rows[i].ID == bad.ID {
			claimed = &rows[i]
		}
	}
	if claimed == nil {
		t.Fatal("本测试种子行未被领取")
	}
	if err := outbox.Deliver(ctx, claimed); err == nil {
		t.Fatal("非法主键投递应失败")
	}
	if err := outbox.MarkFailed(ctx, claimed.ID, claimed.Attempts, "invalid uuid"); err != nil {
		t.Fatalf("MarkFailed 失败: %v", err)
	}
	var retried model.AuditOutbox
	db.Where("id = ?", bad.ID).First(&retried)
	if retried.Status != model.OutboxStatusPending || retried.Attempts != 1 {
		t.Fatalf("未达上限应保持 pending 待重试: status=%s attempts=%d", retried.Status, retried.Attempts)
	}
	if retried.LastError == "" || !retried.NextAttemptAt.After(time.Now()) {
		t.Fatalf("失败信息/退避时间未落库: %+v", retried)
	}
	if count, _, err := outbox.Backlog(ctx); err != nil || count < 1 {
		t.Fatalf("积压统计应包含待重试行: count=%d err=%v", count, err)
	}

	// 达上限 → failed 终态，FailedCount 反映永久丢失
	if err := outbox.MarkFailed(ctx, bad.ID, auditOutboxMaxAttempts-1, "invalid uuid"); err != nil {
		t.Fatalf("MarkFailed 失败: %v", err)
	}
	db.Where("id = ?", bad.ID).First(&retried)
	if retried.Status != model.OutboxStatusFailed {
		t.Fatalf("重试耗尽应标记 failed: %s", retried.Status)
	}
	if failed, err := outbox.FailedCount(ctx); err != nil || failed < 1 {
		t.Fatalf("终态失败计数异常: failed=%d err=%v", failed, err)
	}

	// 有效快照的重复投递幂等：手动把 sent 行重投，audit_logs 不重复
	valid := newAuditEntry("ut.aob.retry-ok")
	key := "ut-aob-ok-" + uuid.NewString()
	if err := outbox.RecordAudit(ctx, key, valid); err != nil {
		t.Fatalf("RecordAudit 失败: %v", err)
	}
	var sentRow model.AuditOutbox
	db.Where("dedupe_key = ?", key).First(&sentRow)
	if err := outbox.Deliver(ctx, &sentRow); err != nil {
		t.Fatalf("重复投递应幂等成功: %v", err)
	}
	var count int64
	db.Model(&model.AuditLog{}).Where("id = ?", sentRow.ID).Count(&count)
	if count != 1 {
		t.Fatalf("重复投递产生了重复审计，count=%d", count)
	}
}

// CleanAuditOutbox 只清理终态旧行：pending 在途保留
func TestAuditOutboxCleanupTerminalOnly(t *testing.T) {
	outbox, _ := newAuditOutboxFixture(t)
	db := outbox.db
	requested := newAuditEntry("ut.aob.clean")
	key := "ut-aob-clean-" + uuid.NewString()
	if err := outbox.RecordAudit(context.Background(), key, requested); err != nil {
		t.Fatalf("RecordAudit 失败: %v", err)
	}
	pendingKey := "ut-aob-pending-" + uuid.NewString()
	if err := db.Create(&model.AuditOutbox{ID: model.NewUUID(), DedupeKey: pendingKey,
		Payload: model.JSONValue{"id": model.NewUUID(), "action": "ut.aob.pending"}}).Error; err != nil {
		t.Fatalf("种子 pending 行失败: %v", err)
	}
	db.Exec("UPDATE audit_outbox SET updated_at = ? WHERE dedupe_key IN ?",
		time.Now().Add(-48*time.Hour), []string{key, pendingKey})

	n, err := outbox.DeleteTerminalBefore(context.Background(), time.Now().Add(-24*time.Hour), 1000)
	if err != nil || n != 1 {
		t.Fatalf("终态清理数异常: n=%d err=%v", n, err)
	}
	var count int64
	db.Model(&model.AuditOutbox{}).Where("dedupe_key = ?", pendingKey).Count(&count)
	if count != 1 {
		t.Fatal("pending 在途行不应被清理")
	}
}
