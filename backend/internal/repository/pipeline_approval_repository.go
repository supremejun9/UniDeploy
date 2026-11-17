package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
)

// PipelineApprovalRepository DAG approval 节点的审批单存储：
// node_run_id 唯一约束保证一次节点运行一张审批单，执行器重启重放幂等复用
type PipelineApprovalRepository struct {
	db *gorm.DB
}

func NewPipelineApprovalRepository(db *gorm.DB) *PipelineApprovalRepository {
	return &PipelineApprovalRepository{db: db}
}

func (r *PipelineApprovalRepository) Create(ctx context.Context, approval *model.PipelineApproval) error {
	return r.db.WithContext(ctx).Create(approval).Error
}

// FindByNodeRunID 按运行节点行查审批单；无记录返回 model.ErrApprovalNotFound
func (r *PipelineApprovalRepository) FindByNodeRunID(ctx context.Context, nodeRunID string) (*model.PipelineApproval, error) {
	var approval model.PipelineApproval
	if err := r.db.WithContext(ctx).
		Where("node_run_id = ?", nodeRunID).
		First(&approval).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApprovalNotFound
		}
		return nil, err
	}
	return &approval, nil
}

// Decide 审批操作（仅 pending 可操作，幂等护栏）：
// decision ∈ approved/rejected；返回 false 表示审批单已被处理，调用方报 409
func (r *PipelineApprovalRepository) Decide(ctx context.Context, id, decision, by, comment string) (bool, error) {
	updates := map[string]any{
		"status":     decision,
		"updated_at": time.Now(),
	}
	switch decision {
	case model.ApprovalStatusApproved:
		updates["approved_by"] = by
		updates["comment"] = comment
	case model.ApprovalStatusRejected:
		updates["rejected_by"] = by
		updates["comment"] = comment
	default:
		return false, errors.New("非法审批决定: " + decision)
	}
	res := r.db.WithContext(ctx).Model(&model.PipelineApproval{}).
		Where("id = ? AND status = ?", id, model.ApprovalStatusPending).
		Updates(updates)
	return res.RowsAffected > 0, res.Error
}

// Expire 将 pending 且已过期的审批单置 expired；返回是否发生更新
func (r *PipelineApprovalRepository) Expire(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.PipelineApproval{}).
		Where("id = ? AND status = ? AND expires_at < ?", id, model.ApprovalStatusPending, now).
		Updates(map[string]any{
			"status":     model.ApprovalStatusExpired,
			"updated_at": now,
		})
	return res.RowsAffected > 0, res.Error
}

// ResetPending 将既有审批单重置为 pending 并刷新截止时间，清空上一轮的
// 审批人与意见（发现 40：失败重试按轮次重新审批，不沿用上一轮决策）。
// node_run_id 唯一约束下复用同一行，保留单据连续性
func (r *PipelineApprovalRepository) ResetPending(ctx context.Context, id string, expiresAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.PipelineApproval{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":      model.ApprovalStatusPending,
			"approved_by": nil,
			"rejected_by": nil,
			"comment":     nil,
			"expires_at":  expiresAt,
			"updated_at":  time.Now(),
		})
	return res.RowsAffected > 0, res.Error
}
