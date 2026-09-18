package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ApprovalRepository struct {
	db *gorm.DB
}

func NewApprovalRepository(db *gorm.DB) *ApprovalRepository {
	return &ApprovalRepository{db: db}
}

func (r *ApprovalRepository) Create(ctx context.Context, approval *model.DeploymentApproval) error {
	return r.db.WithContext(ctx).Create(approval).Error
}

// CreateWithDeploymentTx 部署记录 + 审批单原子创建（单事务）：
// 审批单创建失败时整体回滚，避免留下无审批单的 pending_approval 孤儿记录
// （孤儿会持续占用 app+env 在途部署唯一互斥索引，且不被审批超时扫描器覆盖）。
// buildApproval 在部署记录插入后调用（此时 record.ID 已由 BeforeCreate 生成）。
func (r *ApprovalRepository) CreateWithDeploymentTx(
	ctx context.Context,
	record *model.DeploymentRecord,
	buildApproval func(record *model.DeploymentRecord) *model.DeploymentApproval,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		return tx.Create(buildApproval(record)).Error
	})
}

// ExpireOrphanPendingApprovals 清理「无审批单的 pending_approval 孤儿部署记录」：
// 异常路径可能留下无审批单的 pending_approval 记录，持续占用并发互斥唯一索引；
// 超过 olderThan 仍未关联（未软删的）审批单的记录判定为孤儿，置为 rejected。
func (r *ApprovalRepository) ExpireOrphanPendingApprovals(ctx context.Context, now time.Time, olderThan time.Duration) (int64, error) {
	res := r.db.WithContext(ctx).Exec(`
		UPDATE deployment_records SET status = ?, updated_at = ?
		WHERE status = ? AND created_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM deployment_approvals a
			WHERE a.deployment_id = deployment_records.id AND a.deleted_at IS NULL
		  )
	`, model.DeploymentStatusRejected, now, model.DeploymentStatusPendingApproval, now.Add(-olderThan))
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	return res.RowsAffected, res.Error
}

func (r *ApprovalRepository) FindByDeploymentID(ctx context.Context, deploymentID string) (*model.DeploymentApproval, error) {
	var approval model.DeploymentApproval
	if err := r.db.WithContext(ctx).
		Where("deployment_id = ?", deploymentID).
		First(&approval).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApprovalNotFound
		}
		return nil, err
	}
	return &approval, nil
}

// Approve 审批通过（仅 pending 可操作）
func (r *ApprovalRepository) Approve(ctx context.Context, deploymentID string, approver string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.DeploymentApproval{}).
		Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
		Updates(map[string]any{
			"status":      model.ApprovalStatusApproved,
			"approved_by": approver,
			"updated_at":  time.Now(),
		})
	return res.RowsAffected > 0, res.Error
}

// Reject 审批拒绝（仅 pending 可操作）
func (r *ApprovalRepository) Reject(ctx context.Context, deploymentID string, rejecter string, comment string) (bool, error) {
	updates := map[string]any{
		"status":      model.ApprovalStatusRejected,
		"rejected_by": rejecter,
		"updated_at":  time.Now(),
	}
	if comment != "" {
		updates["comment"] = comment
	}
	res := r.db.WithContext(ctx).Model(&model.DeploymentApproval{}).
		Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
		Updates(updates)
	return res.RowsAffected > 0, res.Error
}

// ApproveTx 审批通过 + 部署状态迁移（单事务）：
// 两步写入原子化，避免第二步失败留下永久 pending 审批单（多步写死局）。
// 返回 false 表示审批单已被处理或部署记录不处于 pending_approval；
// 事务内校验审批人与部署发起人（operator）不同：相同返回 ErrCannotApproveOwnDeployment
// 并整体回滚（自审批防护，杜绝「把自己的部署批给自己」的越权路径）
func (r *ApprovalRepository) ApproveTx(ctx context.Context, deploymentID string, approver string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 行锁读取部署记录：与后续状态更新同一事务，operator 校验与状态迁移间无竞态窗口
		var record model.DeploymentRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "operator").
			Where("id = ?", deploymentID).
			First(&record).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return model.ErrDeploymentNotFound
			}
			return err
		}
		if record.Operator == approver {
			return model.ErrCannotApproveOwnDeployment
		}
		res := tx.Model(&model.DeploymentApproval{}).
			Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
			Updates(map[string]any{
				"status":      model.ApprovalStatusApproved,
				"approved_by": approver,
				"updated_at":  time.Now(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusApproved,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		updated = res2.RowsAffected > 0
		// R13：审批等待时长打点（创建 → 批准）
		if updated {
			observeApprovalWaitTx(tx, deploymentID)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// RejectTx 审批拒绝 + 部署状态迁移（单事务，语义同 ApproveTx）
func (r *ApprovalRepository) RejectTx(ctx context.Context, deploymentID string, rejecter string, comment string) (bool, error) {
	updated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"status":      model.ApprovalStatusRejected,
			"rejected_by": rejecter,
			"updated_at":  time.Now(),
		}
		if comment != "" {
			updates["comment"] = comment
		}
		res := tx.Model(&model.DeploymentApproval{}).
			Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusRejected,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		if res2.RowsAffected > 0 {
			metrics.IncDeploymentResult(model.DeploymentStatusRejected)
		}
		updated = res2.RowsAffected > 0
		// R13：审批等待时长打点（创建 → 拒绝）
		if updated {
			observeApprovalWaitTx(tx, deploymentID)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// observeApprovalWaitTx 在事务内回查审批单创建时间并打点等待时长；
// 查询失败仅跳过打点，不影响审批主流程
func observeApprovalWaitTx(tx *gorm.DB, deploymentID string) {
	var approval model.DeploymentApproval
	if err := tx.Select("created_at").
		Where("deployment_id = ?", deploymentID).
		First(&approval).Error; err != nil {
		return
	}
	metrics.ObserveApprovalWait(time.Since(approval.CreatedAt).Seconds())
}

// ExpireOverdue 将超时审批单标记为 expired，并同步将关联部署记录置为 rejected（单事务）；
// 返回实际被置为 expired 的审批单数量
func (r *ApprovalRepository) ExpireOverdue(ctx context.Context, now time.Time) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var approvals []model.DeploymentApproval
		if err := tx.
			Where("status = ? AND expires_at < ?", model.ApprovalStatusPending, now).
			Find(&approvals).Error; err != nil {
			return err
		}
		if len(approvals) == 0 {
			return nil
		}
		// 审批单 → expired（status 守卫防竞态覆盖，见 ExpireApprovals）
		expired, err := ExpireApprovals(tx, approvalIDs(approvals), now)
		if err != nil {
			return err
		}
		deploymentIDs := make([]string, 0, len(approvals))
		for _, a := range approvals {
			deploymentIDs = append(deploymentIDs, a.DeploymentID)
		}
		// 部署记录 → rejected（仅 pending_approval 可标记，避免覆盖其他状态；
		// 与上面同竞态：间隙中被批准的部署记录已是 approved，状态守卫使其跳过）
		res2 := tx.Model(&model.DeploymentRecord{}).
			Where("id IN ? AND status = ?", deploymentIDs, model.DeploymentStatusPendingApproval).
			Updates(map[string]any{
				"status":     model.DeploymentStatusRejected,
				"updated_at": time.Now(),
			})
		if res2.Error != nil {
			return res2.Error
		}
		if res2.RowsAffected > 0 {
			metrics.IncDeploymentResult(model.DeploymentStatusRejected)
		}
		// 以守卫后的实际过期数为准（READ COMMITTED 下部分单据可能在间隙中被批准）
		count = expired
		// R13：审批等待时长打点（创建 → 超时收敛）。
		// 仅在全量过期（无竞态间隙）时打点，避免部分过期时无法确定哪些单被收敛而误记
		if expired == int64(len(approvals)) {
			for _, a := range approvals {
				metrics.ObserveApprovalWait(now.Sub(a.CreatedAt).Seconds())
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// ExpireApprovals 在给定事务中将指定审批单置为 expired（生产 ExpireOverdue 与
// 竞态回归测试共用同一实现）。UPDATE 带 status='pending' 守卫：
// READ COMMITTED 下 ExpireOverdue 的 SELECT 与 UPDATE 之间，ApproveTx 可能已把
// 审批单置为 approved 并提交，无守卫的 id IN 更新会把已批准的单覆盖为 expired
// （EvalPlanQual 会按最新已提交行重估 WHERE）。守卫使已处理的单被跳过，
// RowsAffected 仅统计真正过期的单，调用方据此返回准确的过期计数
func ExpireApprovals(tx *gorm.DB, ids []string, now time.Time) (int64, error) {
	res := tx.Model(&model.DeploymentApproval{}).
		Where("id IN ? AND status = ?", ids, model.ApprovalStatusPending).
		Updates(map[string]any{
			"status":     model.ApprovalStatusExpired,
			"updated_at": time.Now(),
		})
	return res.RowsAffected, res.Error
}

func approvalIDs(approvals []model.DeploymentApproval) []string {
	ids := make([]string, 0, len(approvals))
	for _, a := range approvals {
		ids = append(ids, a.ID)
	}
	return ids
}
