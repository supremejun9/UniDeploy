package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const auditOutboxMaxAttempts = 5

// AuditOutboxRepository 审计发件箱：入队 + 即时投递 + 待派发领取 + 状态回写。
// 生产就绪第 15 项：业务变更与审计意图在可用同一数据库事务的边界原子提交；
// 入队行是持久化锚点，投递失败由 leader 派发器按退避重试，永久失败可观测。
type AuditOutboxRepository struct {
	db   *gorm.DB
	logs *AuditRepository
}

func NewAuditOutboxRepository(db *gorm.DB) *AuditOutboxRepository {
	return &AuditOutboxRepository{db: db, logs: NewAuditRepository(db)}
}

// RecordAudit 同步入队并在入队成功后立即尝试投递一次：
// 常态下审计查询即时可见（与旧行为一致），投递失败保持 pending
// 由派发器兜底；dedupe_key 命中已有行时静默跳过（重放不产生重复事件）
func (r *AuditOutboxRepository) RecordAudit(ctx context.Context, dedupeKey string, entry *model.AuditLog) error {
	if entry.ID == "" {
		entry.ID = model.NewUUID()
	}
	payload, err := auditPayload(entry)
	if err != nil {
		return err
	}
	row := &model.AuditOutbox{ID: entry.ID, DedupeKey: dedupeKey, Payload: payload}
	res := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "dedupe_key"}}, DoNothing: true}).
		Create(row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return nil
	}
	if err := r.deliver(ctx, row); err != nil {
		logger.L.Warn("审计即时投递失败，留待派发器重试",
			zap.String("id", row.ID), zap.String("action", entry.Action), zap.Error(err))
		return nil
	}
	return r.MarkSent(ctx, row.ID)
}

// auditPayload 审计记录 → jsonb 快照（投递时按快照还原，不受调用方后续修改影响）
func auditPayload(entry *model.AuditLog) (model.JSONValue, error) {
	buf, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	var payload model.JSONValue
	if err := json.Unmarshal(buf, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// deliver 按发件箱行投递到 audit_logs：行 ID 即审计主键，重复投递幂等；
// created_at 取入队时间（事件发生时间），而非投递时间
func (r *AuditOutboxRepository) deliver(ctx context.Context, row *model.AuditOutbox) error {
	var entry model.AuditLog
	buf, err := json.Marshal(row.Payload)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(buf, &entry); err != nil {
		return err
	}
	entry.ID = row.ID
	entry.CreatedAt = row.CreatedAt
	return r.logs.CreateIdempotent(ctx, &entry)
}

// Backlog pending 入队量与本批最老滞留秒数（积压指标与告警）
func (r *AuditOutboxRepository) Backlog(ctx context.Context) (count int64, oldestAgeSeconds float64, err error) {
	var row struct {
		Count     int64   `gorm:"column:count"`
		OldestAge float64 `gorm:"column:oldest_age"`
	}
	err = r.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) AS count,
		       COALESCE(GREATEST(EXTRACT(EPOCH FROM (NOW() - MIN(created_at))), 0), 0) AS oldest_age
		FROM audit_outbox
		WHERE status = ?
	`, model.OutboxStatusPending).Scan(&row).Error
	if err != nil {
		return 0, 0, err
	}
	return row.Count, row.OldestAge, nil
}

// FailedCount 终态 failed（重试耗尽放弃）条数：审计已永久丢失，超限须告警
func (r *AuditOutboxRepository) FailedCount(ctx context.Context) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM audit_outbox WHERE status = ?
	`, model.OutboxStatusFailed).Scan(&count).Error
	return count, err
}

// ClaimPending 领取到期待投递行（FOR UPDATE SKIP LOCKED，多副本安全）：
// pending 到达重试时间，或 sending 停滞超过 5 分钟（派发进程崩溃遗留）
func (r *AuditOutboxRepository) ClaimPending(ctx context.Context, limit int) ([]model.AuditOutbox, error) {
	if limit <= 0 {
		limit = 50
	}
	rows := make([]model.AuditOutbox, 0, limit)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Raw(`
			UPDATE audit_outbox SET status = ?, updated_at = ?
			WHERE id IN (
				SELECT id FROM audit_outbox
				WHERE (status = ? AND next_attempt_at <= ?)
				   OR (status = ? AND updated_at < ?)
				ORDER BY created_at ASC
				LIMIT ?
				FOR UPDATE SKIP LOCKED
			)
			RETURNING *`,
			model.OutboxStatusSending, time.Now(),
			model.OutboxStatusPending, time.Now(),
			model.OutboxStatusSending, time.Now().Add(-5*time.Minute),
			limit,
		).Scan(&rows)
		return res.Error
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// MarkSent 投递成功
func (r *AuditOutboxRepository) MarkSent(ctx context.Context, id string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&model.AuditOutbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":     model.OutboxStatusSent,
			"sent_at":    now,
			"updated_at": now,
			"last_error": "",
		}).Error
}

// MarkFailed 投递失败：未达最大次数按退避（1m/5m/15m/30m）重试，否则标记 failed
func (r *AuditOutboxRepository) MarkFailed(ctx context.Context, id string, attempts int, errMsg string) error {
	attempts++
	status := model.OutboxStatusPending
	if attempts >= auditOutboxMaxAttempts {
		status = model.OutboxStatusFailed
	}
	backoff := 30 * time.Minute
	switch attempts {
	case 1:
		backoff = time.Minute
	case 2:
		backoff = 5 * time.Minute
	case 3:
		backoff = 15 * time.Minute
	}
	return r.db.WithContext(ctx).Model(&model.AuditOutbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":          status,
			"attempts":        attempts,
			"last_error":      truncateErr(errMsg),
			"next_attempt_at": time.Now().Add(backoff),
			"updated_at":      time.Now(),
		}).Error
}

// DeleteTerminalBefore 删除 updated_at 早于 cutoff 的终态（sent/failed）行（R07 保留策略）；
// pending/sending 在途不清理。单批最多 batchLimit 行，物理删除
func (r *AuditOutboxRepository) DeleteTerminalBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	res := r.db.WithContext(ctx).
		Where("id IN (?)", r.db.Model(&model.AuditOutbox{}).
			Select("id").
			Where("status IN ? AND updated_at < ?", []string{model.OutboxStatusSent, model.OutboxStatusFailed}, cutoff).
			Order("updated_at").
			Limit(batchLimit)).
		Delete(&model.AuditOutbox{})
	return res.RowsAffected, res.Error
}

// Deliver 派发器入口：按行快照投递（导出供 service 层派发器调用）
func (r *AuditOutboxRepository) Deliver(ctx context.Context, row *model.AuditOutbox) error {
	return r.deliver(ctx, row)
}
