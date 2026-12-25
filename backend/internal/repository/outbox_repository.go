package repository

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

const outboxMaxAttempts = 5

// OutboxRepository 通知发件箱：入队 + 待派发领取 + 状态回写
type OutboxRepository struct {
	db *gorm.DB
}

func NewOutboxRepository(db *gorm.DB) *OutboxRepository {
	return &OutboxRepository{db: db}
}

// enqueue 通用入队
func (r *OutboxRepository) enqueue(ctx context.Context, topic string, deploymentID string, payload model.JSONValue) error {
	row := &model.NotificationOutbox{
		Topic:        topic,
		DeploymentID: deploymentID,
		Payload:      payload,
	}
	return r.db.WithContext(ctx).Create(row).Error
}

// EnqueueApprovalRequest 审批申请通知入队（payload 携带审批人列表）
func (r *OutboxRepository) EnqueueApprovalRequest(ctx context.Context, deploymentID string, approvers []string) error {
	return r.enqueue(ctx, model.OutboxTopicApprovalRequest, deploymentID, model.JSONValue{"approvers": approvers})
}

// EnqueueApprovalResult 审批结果通知入队
func (r *OutboxRepository) EnqueueApprovalResult(ctx context.Context, deploymentID string, status string, comment string) error {
	return r.enqueue(ctx, model.OutboxTopicApprovalResult, deploymentID, model.JSONValue{"status": status, "comment": comment})
}

// EnqueueDeploymentStatus 部署终态通知入队
func (r *OutboxRepository) EnqueueDeploymentStatus(ctx context.Context, deploymentID string) error {
	return r.enqueue(ctx, model.OutboxTopicDeploymentStatus, deploymentID, nil)
}

// EnqueuePipelineApprovalRequest 流水线审批节点申请通知入队:
// DAG approval 节点无部署记录,deployment_id 传流水线 run ID;
// payload 携带流水线名/节点名/审批人/截止时间,派发端按 pipeline 主题渲染
func (r *OutboxRepository) EnqueuePipelineApprovalRequest(ctx context.Context, runID string, payload model.JSONValue) error {
	return r.enqueue(ctx, model.OutboxTopicPipelineApprovalRequest, runID, payload)
}

// EnqueueDriftBypass 漂移旁路写入归因通知入队:
// deployment_id 列为 uuid 类型且无对应部署记录，落随机 UUID 占位；
// 聚合键 "drift:<环境名>:<ArgoCD应用名>" 与去重签名一并放 payload
func (r *OutboxRepository) EnqueueDriftBypass(ctx context.Context, aggregate string, payload model.JSONValue) error {
	if payload == nil {
		payload = model.JSONValue{}
	}
	if _, ok := payload["aggregate"]; !ok {
		payload["aggregate"] = aggregate
	}
	return r.enqueue(ctx, model.OutboxTopicDriftBypass, model.NewUUID(), payload)
}

// EnqueuePostDeployWatchOnce 幂等写入上线后 5 分钟稳定观察窗异常告警（同部署仅入队一次，聚合键 "post_watch:<deployment_id>"）。
func (r *OutboxRepository) EnqueuePostDeployWatchOnce(ctx context.Context, deploymentID string, payload model.JSONValue) (bool, error) {
	key := "post_watch:" + deploymentID
	var count int64
	if err := r.db.WithContext(ctx).
		Model(&model.NotificationOutbox{}).
		Where("topic = ? AND deployment_id = ?", model.OutboxTopicPostDeployWatch, key).
		Count(&count).Error; err != nil {
		return false, err
	}
	if count > 0 {
		return false, nil
	}
	if payload == nil {
		payload = model.JSONValue{}
	}
	payload["deployment_id"] = deploymentID
	if err := r.enqueue(ctx, model.OutboxTopicPostDeployWatch, key, payload); err != nil {
		return false, err
	}
	return true, nil
}

// ListDriftBypassSignatures 已入箱（非 failed）漂移通知的去重签名集合:
// 签名 = 环境|应用|写入者|操作|写入时间,写入者再次直发会推进 managedFields 时间自然产生新签名;
// failed 通知允许同签名重入(下游故障不应吞掉后续告警)。
// 按主题全量扫描后在内存过滤——漂移通知量级极小且保留策略按期清理，不值得引入 JSONB 方言
func (r *OutboxRepository) ListDriftBypassSignatures(ctx context.Context) (map[string]bool, error) {
	var rows []model.NotificationOutbox
	err := r.db.WithContext(ctx).
		Where("topic = ? AND status <> ?", model.OutboxTopicDriftBypass, model.OutboxStatusFailed).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	signatures := make(map[string]bool, len(rows))
	for i := range rows {
		if sig, _ := rows[i].Payload["signature"].(string); sig != "" {
			signatures[sig] = true
		}
	}
	return signatures, nil
}

// OutboxBacklog 积压统计：pending 消息数量与最老消息滞留秒数（含到期重试），
// 供积压指标与告警使用；无积压时 oldestAgeSeconds 为 0
func (r *OutboxRepository) OutboxBacklog(ctx context.Context) (count int64, oldestAgeSeconds float64, err error) {
	var row struct {
		Count     int64   `gorm:"column:count"`
		OldestAge float64 `gorm:"column:oldest_age"`
	}
	err = r.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) AS count,
		       COALESCE(GREATEST(EXTRACT(EPOCH FROM (NOW() - MIN(created_at))), 0), 0) AS oldest_age
		FROM notification_outbox
		WHERE deleted_at IS NULL AND status = ?
	`, model.OutboxStatusPending).Scan(&row).Error
	if err != nil {
		return 0, 0, err
	}
	return row.Count, row.OldestAge, nil
}

// OutboxFailedCount 终态 failed（重试耗尽放弃）通知条数：
// pending 类指标只覆盖积压，failed 行无人重试，超限即通知已永久丢失
func (r *OutboxRepository) OutboxFailedCount(ctx context.Context) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) FROM notification_outbox
		WHERE deleted_at IS NULL AND status = ?
	`, model.OutboxStatusFailed).Scan(&count).Error
	return count, err
}

// ClaimPending 领取到期待派发通知（FOR UPDATE SKIP LOCKED，多副本安全）：
// - pending 且到达重试时间
// - sending 且停滞超过 5 分钟（派发进程崩溃遗留，重新领取）
// 返回的行被置为 sending，调用方处理后必须 MarkSent / MarkFailed
func (r *OutboxRepository) ClaimPending(ctx context.Context, limit int) ([]model.NotificationOutbox, error) {
	if limit <= 0 {
		limit = 50
	}
	rows := make([]model.NotificationOutbox, 0, limit)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Raw(`
			UPDATE notification_outbox SET status = ?, updated_at = ?
			WHERE id IN (
				SELECT id FROM notification_outbox
				WHERE deleted_at IS NULL
				  AND (
				    (status = ? AND next_attempt_at <= ?)
				 OR (status = ? AND updated_at < ?)
				  )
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

// MarkSent 派发成功
func (r *OutboxRepository) MarkSent(ctx context.Context, id string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&model.NotificationOutbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":     model.OutboxStatusSent,
			"sent_at":    now,
			"updated_at": now,
			"last_error": "",
		}).Error
}

// MarkFailed 派发失败：未达最大次数时按退避安排下次重试，否则标记 failed（不再重试）
func (r *OutboxRepository) MarkFailed(ctx context.Context, id string, attempts int, errMsg string) error {
	attempts++
	status := model.OutboxStatusPending
	if attempts >= outboxMaxAttempts {
		status = model.OutboxStatusFailed
	}
	// 退避：1m, 5m, 15m, 30m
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
	return r.db.WithContext(ctx).Model(&model.NotificationOutbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":          status,
			"attempts":        attempts,
			"last_error":      truncateErr(errMsg),
			"next_attempt_at": time.Now().Add(backoff),
			"updated_at":      time.Now(),
		}).Error
}

// OutboxMaxAttempts 最大重试次数（供日志提示）
func OutboxMaxAttempts() int { return outboxMaxAttempts }

// DeleteTerminalBefore 删除 updated_at 早于 cutoff 且处于终态（sent/failed）的
// 通知记录（R07 保留策略）；pending/sending 在途记录不清理。
// 单批最多 batchLimit 行（软删，与全表 deleted_at 过滤语义一致），返回本批删除数。
// 走 0022 的 idx_notification_outbox_status_updated_at 索引
func (r *OutboxRepository) DeleteTerminalBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	res := r.db.WithContext(ctx).
		Where("id IN (?)", r.db.Model(&model.NotificationOutbox{}).
			Select("id").
			Where("status IN ? AND updated_at < ?", []string{model.OutboxStatusSent, model.OutboxStatusFailed}, cutoff).
			Order("updated_at").
			Limit(batchLimit)).
		Delete(&model.NotificationOutbox{})
	return res.RowsAffected, res.Error
}

func truncateErr(s string) string {
	if len(s) > 1024 {
		return s[:1024]
	}
	return s
}
