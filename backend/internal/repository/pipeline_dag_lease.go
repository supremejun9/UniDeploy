package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"gorm.io/gorm"
)

// DAG 运行租约协议（A7 单执行者）。全部时间判断用数据库 now()，应用时钟只用于 ttl。
// 认领/续租/fencing 的 SQL 契约：
//   - 认领：status ∈ pending/running 且 cancel_requested=false 且（无租约或已过期）
//     才置 owner/generation+1/到期时间——0 行 = 他人持有（ErrLeaseHeld）
//   - 续租：owner/generation 匹配且 status=running，RETURNING cancel_requested
//     供心跳守护观察跨副本取消请求；0 行 = renewed=false
//   - fencing：节点/主记录落库 WHERE 校验 owner/generation，0 行 = 失租（ErrLeaseLost）

// ClaimRun 认领运行租约。成功返回新代次的 RunLease；已被他人持有返回 ErrLeaseHeld
func (r *PipelineRepository) ClaimRun(ctx context.Context, runID uuid.UUID, owner string, ttl time.Duration) (pipeline.RunLease, error) {
	var generation int64
	err := r.db.WithContext(ctx).Raw(`
		UPDATE pipeline_runs
		   SET lease_owner = ?,
		       lease_generation = lease_generation + 1,
		       lease_expires_at = now() + make_interval(secs => ?),
		       updated_at = now()
		 WHERE id = ?
		   AND status IN ?
		   AND cancel_requested = FALSE
		   AND (lease_expires_at IS NULL OR lease_expires_at < now())
		RETURNING lease_generation`,
		owner, ttl.Seconds(), runID.String(), []string{
			model.PipelineRunStatusPending,
			model.PipelineRunStatusRunning,
		}).Scan(&generation).Error
	if err != nil {
		return pipeline.RunLease{}, err
	}
	if generation == 0 {
		var run model.PipelineRun
		if err := r.db.WithContext(ctx).Select("status", "cancel_requested").Take(&run, "id = ?", runID.String()).Error; err != nil {
			return pipeline.RunLease{}, err
		}
		if run.CancelRequested || (run.Status != model.PipelineRunStatusPending && run.Status != model.PipelineRunStatusRunning) {
			return pipeline.RunLease{}, fmt.Errorf("%w: run %s", pipeline.ErrRunNotRunnable, runID)
		}
		return pipeline.RunLease{}, fmt.Errorf("%w: run %s", pipeline.ErrLeaseHeld, runID)
	}
	return pipeline.RunLease{Owner: owner, Generation: generation}, nil
}

// RenewRunLease 续租并回收取消请求标志。renewed=false：租约已失（他人接管 / 已终态 /
// owner 不匹配）；cancelRequested：存在未消费的取消请求，owner 须收敛 aborted
func (r *PipelineRepository) RenewRunLease(ctx context.Context, runID uuid.UUID, lease pipeline.RunLease, ttl time.Duration) (renewed bool, cancelRequested bool, err error) {
	row := r.db.WithContext(ctx).Raw(`
		UPDATE pipeline_runs
		   SET lease_expires_at = now() + make_interval(secs => ?),
		       updated_at = now()
		 WHERE id = ? AND lease_owner = ? AND lease_generation = ?
		   AND status = ?
		RETURNING cancel_requested`,
		ttl.Seconds(), runID.String(), lease.Owner, lease.Generation, model.PipelineRunStatusRunning).Row()
	var requested bool
	if err := row.Scan(&requested); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		return false, false, err
	}
	return true, requested, nil
}

// RequestRunCancel 落持久化取消请求（幂等）：仅 active 运行可请求。
// false = run 不存在或已终态（无请求对象）
func (r *PipelineRepository) RequestRunCancel(ctx context.Context, runID string) (bool, error) {
	var requested bool
	var closures dagDeploymentClosures
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.PipelineRun{}).
			Where("id = ? AND provider = ? AND status IN ?", runID, model.PipelineProviderDAG, []string{
				model.PipelineRunStatusPending,
				model.PipelineRunStatusRunning,
			}).Update("cancel_requested", true)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		requested = true
		var err error
		closures, err = closeUnclaimedDAGDeploymentsTx(tx, runID, time.Now())
		return err
	})
	if err == nil {
		closures.observe()
	}
	return requested && err == nil, err
}

// unclaimedDAGRunGrace 未认领（lease_expires_at IS NULL）的 DAG 运行宽限期：
// 避免新创建 run 尚未被发起方 ClaimRun 认领的极短空窗内，被 leader 周期接管扫描抢先重放。
const unclaimedDAGRunGrace = 15 * time.Second

// ListStaleActiveDAGRuns 列出租约已过期（或超过宽限期仍未认领）的 DAG 在途运行——
// 周期接管扫描的输入；cancel_requested 已置位的 stale 运行由调用方直接落 aborted
// （取消请求与接管互斥：认领 WHERE 排除 cancel_requested，故不能重放）
func (r *PipelineRepository) ListStaleActiveDAGRuns(ctx context.Context) ([]*model.PipelineRun, error) {
	unclaimedBefore := time.Now().Add(-unclaimedDAGRunGrace)
	var runs []*model.PipelineRun
	if err := r.db.WithContext(ctx).
		Where("provider = ? AND status IN ? AND ((lease_expires_at IS NULL AND created_at < ?) OR lease_expires_at < now())",
			model.PipelineProviderDAG, []string{
				model.PipelineRunStatusPending,
				model.PipelineRunStatusRunning,
			}, unclaimedBefore).
		Order("created_at ASC").
		Find(&runs).Error; err != nil {
		return nil, err
	}
	return runs, nil
}
