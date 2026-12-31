package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

const platformEventMaxAttempts = 5

// EventSink 事件发布接口：repository 在自身业务事务内发布平台事件时依赖此抽象，
// 避免 repository 反向依赖 eventbus 包（eventbus → repository 单向依赖）
type EventSink interface {
	PublishEventTx(tx *gorm.DB, topic string, aggregateType string, aggregateID string, payload model.JSONValue) error
}

// PlatformEventRepository 平台事件表操作：事务内写入 + 待分发领取（SKIP LOCKED）+ 状态回写。
// 领取/回写模式与 OutboxRepository 一致，保证多副本下同一事件只被一个副本消费
type PlatformEventRepository struct {
	db *gorm.DB
}

func NewPlatformEventRepository(db *gorm.DB) *PlatformEventRepository {
	return &PlatformEventRepository{db: db}
}

// PublishEventTx 在调用方事务内写入事件（EventSink 实现）：与业务写入同事务，
// 业务回滚时事件一并回滚，不产生幽灵事件
func (r *PlatformEventRepository) PublishEventTx(tx *gorm.DB, topic string, aggregateType string, aggregateID string, payload model.JSONValue) error {
	return tx.Create(&model.PlatformEvent{
		Topic:         topic,
		AggregateType: aggregateType,
		AggregateID:   aggregateID,
		Payload:       payload,
	}).Error
}

// Publish 独立发布事件（自开短事务）：用于不在业务事务内的写路径
func (r *PlatformEventRepository) Publish(ctx context.Context, topic string, aggregateType string, aggregateID string, payload model.JSONValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.PublishEventTx(tx, topic, aggregateType, aggregateID, payload)
	})
}

func (r *PlatformEventRepository) PublishDeploymentOnce(ctx context.Context, topic, id string, payload model.JSONValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 只串行化同一部署的事件写入，不合并同名的审批事件。
		var record model.DeploymentRecord
		if err := tx.Raw("SELECT id FROM deployment_records WHERE id = ? FOR NO KEY UPDATE", id).Scan(&record).Error; err != nil {
			return err
		}
		if record.ID == "" {
			return model.ErrDeploymentNotFound
		}
		var count int64
		if err := tx.Model(&model.PlatformEvent{}).
			Where("topic = ? AND aggregate_type = ? AND aggregate_id = ?", topic, model.AggregateDeployment, id).
			Count(&count).Error; err != nil || count != 0 {
			return err
		}
		return r.PublishEventTx(tx, topic, model.AggregateDeployment, id, payload)
	})
}

// CountByAggregate 按主题和聚合统计既有事件数。
func (r *PlatformEventRepository) CountByAggregate(ctx context.Context, topic string, aggregateType string, aggregateID string) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_type = ? AND aggregate_id = ?", topic, aggregateType, aggregateID).
		Count(&count).Error
	return count, err
}

// Backlog 分发积压统计：pending 事件数量与最老事件滞留秒数，供积压指标使用
func (r *PlatformEventRepository) Backlog(ctx context.Context) (count int64, oldestAgeSeconds float64, err error) {
	var row struct {
		Count     int64   `gorm:"column:count"`
		OldestAge float64 `gorm:"column:oldest_age"`
	}
	err = r.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) AS count,
		       COALESCE(GREATEST(EXTRACT(EPOCH FROM (NOW() - MIN(created_at))), 0), 0) AS oldest_age
		FROM platform_events
		WHERE status = ?
	`, model.EventStatusPending).Scan(&row).Error
	if err != nil {
		return 0, 0, err
	}
	return row.Count, row.OldestAge, nil
}

// ClaimPending 领取待分发事件（FOR UPDATE SKIP LOCKED，多副本安全）：
// - pending 且到达重试时间
// - sending 且停滞超过 5 分钟（分发进程崩溃遗留，重新领取）
// 返回的行被置为 sending，调用方处理后必须 MarkSent / MarkFailed
func (r *PlatformEventRepository) ClaimPending(ctx context.Context, limit int) ([]model.PlatformEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows := make([]model.PlatformEvent, 0, limit)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Raw(`
			UPDATE platform_events SET status = ?, updated_at = ?
			WHERE id IN (
				SELECT id FROM platform_events
				WHERE (status = ? AND next_attempt_at <= ?)
				   OR (status = ? AND updated_at < ?)
				ORDER BY created_at ASC
				LIMIT ?
				FOR UPDATE SKIP LOCKED
			)
			RETURNING *`,
			model.EventStatusSending, time.Now(),
			model.EventStatusPending, time.Now(),
			model.EventStatusSending, time.Now().Add(-5*time.Minute),
			limit,
		).Scan(&rows)
		return res.Error
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// DeleteTerminalBefore 分批删除 created_at 早于 cutoff 的已终态（sent/failed）事件。
// pending/sending 在途事件不清理（可能仍待重试分发），
// 供保留策略周期清理（platform_events 每次部署/审批/节点状态变更都写入，无限增长）
func (r *PlatformEventRepository) DeleteTerminalBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	res := r.db.WithContext(ctx).
		Where("id IN (?)", r.db.Model(&model.PlatformEvent{}).
			Select("id").
			Where("status IN ? AND created_at < ?", []string{model.EventStatusSent, model.EventStatusFailed}, cutoff).
			Order("created_at").
			Limit(batchLimit)).
		Delete(&model.PlatformEvent{})
	return res.RowsAffected, res.Error
}

// ListSSEReplayAfter SSE 断线重放窗口查询（批次 3.4）：anchor 事件之后、时间窗内的
// deployment./pipeline. 主题事件，created_at ASC 上限 limit（上限 500 默认 200）。
// anchor 不存在（已清理/非法）返回空切片；window 防重放大范围补发。
// created_at 过滤走 0046 idx_platform_events_created 索引
func (r *PlatformEventRepository) ListSSEReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]model.PlatformEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var anchor model.PlatformEvent
	err := r.db.WithContext(ctx).
		Select("created_at").
		Where("id = ?", afterEventID).
		Take(&anchor).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []model.PlatformEvent{}, nil
		}
		return nil, err
	}
	since := anchor.CreatedAt
	if floor := time.Now().Add(-window); floor.After(since) {
		since = floor
	}
	rows := make([]model.PlatformEvent, 0, limit)
	err = r.db.WithContext(ctx).
		Where("created_at > ? AND (topic LIKE ? OR topic LIKE ? OR topic LIKE ?)", since, "deployment.%", "pipeline.%", "release_train.%").
		Order("created_at ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// MarkSent 分发成功
func (r *PlatformEventRepository) MarkSent(ctx context.Context, id string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&model.PlatformEvent{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":        model.EventStatusSent,
			"dispatched_at": now,
			"updated_at":    now,
			"last_error":    "",
		}).Error
}

// MarkFailed 分发失败：未达最大次数时按退避安排下次重试，否则标记 failed（不再重试）
func (r *PlatformEventRepository) MarkFailed(ctx context.Context, id string, attempts int, errMsg string) error {
	attempts++
	status := model.EventStatusPending
	if attempts >= platformEventMaxAttempts {
		status = model.EventStatusFailed
	}
	// 退避：1m, 5m, 15m, 30m（与通知 outbox 一致）
	backoff := time.Duration(0)
	switch attempts {
	case 1:
		backoff = time.Minute
	case 2:
		backoff = 5 * time.Minute
	case 3:
		backoff = 15 * time.Minute
	default:
		backoff = 30 * time.Minute
	}
	return r.db.WithContext(ctx).Model(&model.PlatformEvent{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":          status,
			"attempts":        attempts,
			"last_error":      truncateErr(errMsg),
			"next_attempt_at": time.Now().Add(backoff),
			"updated_at":      time.Now(),
		}).Error
}
