package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type TakeoverRepository struct {
	db *gorm.DB
	// gitopsBindings 按环境 GitOps 绑定仓储（可选装配）：毕业登记新绑定行、
	// 跨环境挂靠守卫按绑定表判定环境占用；未装配时回退 applications.gitops 主绑定
	gitopsBindings *ApplicationGitOpsBindingRepository
}

func NewTakeoverRepository(db *gorm.DB) *TakeoverRepository {
	return &TakeoverRepository{db: db}
}

// SetGitOpsBindingRepository 装配按环境 GitOps 绑定仓储（main 装配点）
func (r *TakeoverRepository) SetGitOpsBindingRepository(b *ApplicationGitOpsBindingRepository) {
	r.gitopsBindings = b
}

func (r *TakeoverRepository) CreateTask(ctx context.Context, task *model.TakeoverTask) error {
	return r.db.WithContext(ctx).Create(task).Error
}

func (r *TakeoverRepository) FindTaskByID(ctx context.Context, id string) (*model.TakeoverTask, error) {
	var task model.TakeoverTask
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// errx.AppError 直接映射 404：GetTask/RollbackTask/RetryTask 等全部消费方
			// 一次到位（此前裸 error 经 response.Fail 兜 500，契约测试发现）
			return nil, errx.NotFound("接管任务不存在")
		}
		return nil, err
	}
	return &task, nil
}

func (r *TakeoverRepository) ListTasks(ctx context.Context, limit, offset int) ([]model.TakeoverTask, int64, error) {
	var (
		tasks []model.TakeoverTask
		total int64
	)
	if err := r.db.WithContext(ctx).Model(&model.TakeoverTask{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err := r.db.WithContext(ctx).Order("created_at DESC").Limit(limit).Offset(offset).Find(&tasks).Error; err != nil {
		return nil, 0, err
	}
	return tasks, total, nil
}

func (r *TakeoverRepository) SaveTask(ctx context.Context, task *model.TakeoverTask) error {
	return r.db.WithContext(ctx).Save(task).Error
}

func (r *TakeoverRepository) CreateTaskWithItems(ctx context.Context, task *model.TakeoverTask, items []model.TakeoverItem) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(task).Error; err != nil {
			return err
		}
		for i := range items {
			items[i].TaskID = task.ID
		}
		return tx.Create(&items).Error
	})
}

// RecoverStaleTasks 恢复执行进程中断遗留的悬挂任务：status pending/running 且
// updated_at 早于 staleBefore（执行者已失联）的任务收敛 failed，未完结明细
// （pending/running）同步收敛 failed 并回填错误，使 RetryTask 可重试；
// 已完成明细保持原状，任务计数以明细实际状态重算。返回恢复的任务数
func (r *TakeoverRepository) RecoverStaleTasks(ctx context.Context, staleBefore time.Time) (int64, error) {
	var recovered int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var tasks []model.TakeoverTask
		if err := tx.Where("status IN ? AND updated_at < ?",
			[]string{model.TakeoverStatusPending, model.TakeoverStatusRunning}, staleBefore).
			Order("updated_at, id").Limit(100).Find(&tasks).Error; err != nil {
			return err
		}
		now := time.Now()
		for i := range tasks {
			task := &tasks[i]
			if err := tx.Model(&model.TakeoverItem{}).
				Where("task_id = ? AND status IN ?", task.ID, []string{model.TakeoverStatusPending, model.TakeoverStatusRunning}).
				Updates(map[string]any{
					"status":      model.TakeoverStatusFailed,
					"error":       "接管执行进程中断，任务未完成，请重试",
					"finished_at": now,
				}).Error; err != nil {
				return err
			}
			var completed, failed int64
			if err := tx.Model(&model.TakeoverItem{}).Where("task_id = ? AND status = ?", task.ID, model.TakeoverStatusSuccess).
				Count(&completed).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.TakeoverItem{}).Where("task_id = ? AND status = ?", task.ID, model.TakeoverStatusFailed).
				Count(&failed).Error; err != nil {
				return err
			}
			res := tx.Model(&model.TakeoverTask{}).
				Where("id = ? AND status IN ? AND updated_at < ?", task.ID,
					[]string{model.TakeoverStatusPending, model.TakeoverStatusRunning}, staleBefore).
				Updates(map[string]any{
					"status":      model.TakeoverStatusFailed,
					"completed":   completed,
					"failed":      failed,
					"finished_at": now,
				})
			if res.Error != nil {
				return res.Error
			}
			recovered += res.RowsAffected
		}
		return nil
	})
	return recovered, err
}

// FailTaskAndInFlightItems 在后台 goroutine panic 等异常中断时，原子将未完结明细（pending/running）
// 与任务头表一并收敛为 failed，避免明细永久滞留 running 阻塞重试与在途去重。
func (r *TakeoverRepository) FailTaskAndInFlightItems(ctx context.Context, taskID, reason string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.TakeoverItem{}).
			Where("task_id = ? AND status IN ?", taskID, []string{model.TakeoverStatusPending, model.TakeoverStatusRunning}).
			Updates(map[string]any{
				"status":      model.TakeoverStatusFailed,
				"error":       reason,
				"finished_at": now,
			}).Error; err != nil {
			return err
		}
		var completed, failed int64
		if err := tx.Model(&model.TakeoverItem{}).Where("task_id = ? AND status = ?", taskID, model.TakeoverStatusSuccess).
			Count(&completed).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.TakeoverItem{}).Where("task_id = ? AND status = ?", taskID, model.TakeoverStatusFailed).
			Count(&failed).Error; err != nil {
			return err
		}
		return tx.Model(&model.TakeoverTask{}).
			Where("id = ? AND status IN ?", taskID, []string{model.TakeoverStatusPending, model.TakeoverStatusRunning}).
			Updates(map[string]any{
				"status":      model.TakeoverStatusFailed,
				"completed":   completed,
				"failed":      failed,
				"finished_at": now,
			}).Error
	})
}

func (r *TakeoverRepository) ListItemsByTask(ctx context.Context, taskID string) ([]model.TakeoverItem, error) {
	var items []model.TakeoverItem
	if err := r.db.WithContext(ctx).Where("task_id = ?", taskID).Order("created_at ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

// InFlightAppNames 返回指定环境中仍处于 pending/running 任务且明细未终态的应用名，
// 供 Execute 在途去重（防双击/并发对同一 (env_id, app_name) 重复发起接管）
func (r *TakeoverRepository) InFlightAppNames(ctx context.Context, envID string, appNames []string) ([]string, error) {
	if len(appNames) == 0 {
		return nil, nil
	}
	var out []string
	err := r.db.WithContext(ctx).
		Table("takeover_items AS i").
		Joins("JOIN takeover_tasks t ON t.id = i.task_id").
		Where("t.env_id = ?", envID).
		Where("i.app_name IN ?", appNames).
		Where("t.status IN ?", []string{model.TakeoverStatusPending, model.TakeoverStatusRunning}).
		Where("i.status IN ?", []string{model.TakeoverStatusPending, model.TakeoverStatusRunning}).
		Distinct().
		Pluck("i.app_name", &out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *TakeoverRepository) FindItemByID(ctx context.Context, id string) (*model.TakeoverItem, error) {
	var item model.TakeoverItem
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("接管条目不存在")
		}
		return nil, err
	}
	return &item, nil
}

func (r *TakeoverRepository) SaveExecutionItem(ctx context.Context, item *model.TakeoverItem, from string) error {
	res := r.db.WithContext(ctx).Model(item).Where("status = ? AND application_id IS NULL AND cleanup_target IS NULL", from).
		Select("Status", "Error", "FinishedAt", "RenderConsistent", "Severity", "Diff", "GitCommitSHA", "ArgoCDAppName",
			"ArgoProject", "ArgoUID", "ArgoURL", "RepoURL", "Revision", "KustomizePath", "ChartPath", "ValuesPath",
			"WorkloadKind", "WorkloadName", "TargetContainer", "HPAManaged", "EnvironmentID", "UpdatedAt").Updates(item)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errx.Conflict("接管执行状态已变化")
	}
	return nil
}

func (r *TakeoverRepository) SaveRegistrationError(ctx context.Context, id, message string) error {
	return r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND status = ? AND application_id IS NULL AND cleanup_target IS NULL", id, model.TakeoverStatusSuccess).
		Update("registration_error", message).Error
}

func (r *TakeoverRepository) ClaimItemSync(ctx context.Context, seen *model.TakeoverItem, binding model.TakeoverBinding, requestID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task model.TakeoverTask
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("rollback_until").Take(&task, "id = ?", seen.TaskID).Error; err != nil {
			return err
		}
		if task.RollbackUntil != nil && task.RollbackUntil.After(time.Now()) {
			return errx.Conflict("该任务正在整批回滚，不能同步")
		}
		owner, item, err := lockTakeoverItem(tx, seen)
		if err != nil {
			return err
		}
		if owner != nil {
			if err := checkApplicationWritable(owner); err != nil {
				return err
			}
		}
		if item.RegistrationReviewRequired {
			return errx.Conflict("历史导入登记待核验，不能同步")
		}
		if owner == nil || !TakeoverItemBinding(item).Equal(binding) || item.ArgoUID == "" || item.ArgoUID != seen.ArgoUID ||
			item.ArgoURL == "" || item.ArgoURL != seen.ArgoURL || item.Status != model.TakeoverStatusSuccess || item.CleanupTarget != nil ||
			(item.SyncStatus != model.TakeoverSyncPending && item.SyncStatus != model.TakeoverSyncFailed) {
			return errx.Conflict("导入归属或同步状态已变化，请刷新后重试")
		}
		var activeBinding model.ApplicationGitOpsBinding
		if err := tx.Where("application_id = ? AND environment_id = ?", owner.ID, binding.EnvironmentID).First(&activeBinding).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.Conflict("该环境尚未建立有效 GitOps 绑定，请先完成应用登记")
			}
			return err
		}
		if activeBinding.Namespace != binding.Namespace || activeBinding.ArgoCDApplication != binding.ArgoCDApplication {
			return errx.Conflict("导入绑定与当前环境 GitOps 绑定不一致，请刷新后重试")
		}
		if err := ensureTakeoverItemsIdle(tx, owner.ID, item.ID); err != nil {
			return err
		}
		if err := ensureNoActiveAppDeployments(tx, owner.ID); err != nil {
			return err
		}
		return tx.Model(item).Updates(map[string]any{
			"sync_status": model.TakeoverSyncRunning, "sync_error": "", "sync_request_id": requestID, "sync_dispatched_at": nil,
		}).Error
	})
}

func (r *TakeoverRepository) MarkItemSyncDispatched(ctx context.Context, id, requestID string) error {
	res := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND sync_status = ? AND sync_request_id = ? AND sync_dispatched_at IS NULL", id, model.TakeoverSyncRunning, requestID).
		Update("sync_dispatched_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errx.Conflict("同步操作权已变化")
	}
	return nil
}

func (r *TakeoverRepository) FinishItemSync(ctx context.Context, id, requestID, from, status, message string, syncedAt *time.Time) error {
	return r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND sync_request_id = ? AND sync_status = ?", id, requestID, from).
		Updates(map[string]any{"sync_status": status, "sync_error": message, "synced_at": syncedAt}).Error
}

func (r *TakeoverRepository) RecoverStaleItemSync(ctx context.Context) error {
	return r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("sync_status = ? AND updated_at < ?", model.TakeoverSyncRunning, time.Now().Add(-10*time.Minute)).
		Updates(map[string]any{
			"sync_status": gorm.Expr("CASE WHEN sync_request_id <> '' AND sync_dispatched_at IS NULL THEN ? ELSE ? END", model.TakeoverSyncFailed, model.TakeoverSyncUnknown),
			"sync_error": gorm.Expr("CASE WHEN sync_request_id <> '' AND sync_dispatched_at IS NULL THEN ? ELSE ? END",
				"同步未发送，进程已中断，可重试", "同步是否已受理或完成尚未确认"),
		}).Error
}

func (r *TakeoverRepository) UnresolvedItemSyncs(ctx context.Context) ([]model.TakeoverItem, error) {
	var items []model.TakeoverItem
	err := r.db.WithContext(ctx).Where("sync_status = ? AND sync_request_id <> '' AND sync_dispatched_at IS NOT NULL AND updated_at < ?", model.TakeoverSyncUnknown, time.Now().Add(-30*time.Second)).
		Order("updated_at, id").Limit(10).Find(&items).Error
	return items, err
}

func (r *TakeoverRepository) ClaimSyncProbe(ctx context.Context, item model.TakeoverItem) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND sync_status = ? AND sync_request_id = ? AND updated_at = ?", item.ID, model.TakeoverSyncUnknown, item.SyncRequestID, item.UpdatedAt).
		Update("updated_at", time.Now())
	return res.RowsAffected == 1, res.Error
}

func (r *TakeoverRepository) PrepareTaskRetry(ctx context.Context, task *model.TakeoverTask, items []model.TakeoverItem) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(task).Where("status IN ? AND retry_count = ? AND (rollback_until IS NULL OR rollback_until <= ?)",
			[]string{model.TakeoverStatusSuccess, model.TakeoverStatusFailed}, task.RetryCount-1, time.Now()).
			Select("Status", "FinishedAt", "RetryCount", "UpdatedAt").Updates(task)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errx.Conflict("任务状态已变化，请刷新后重试")
		}
		for _, item := range items {
			res := tx.Model(&model.TakeoverItem{}).
				Where("id = ? AND task_id = ? AND status = ? AND error IS NOT DISTINCT FROM ? AND application_id IS NULL AND graduated_at IS NULL AND cleanup_target IS NULL",
					item.ID, task.ID, item.Status, item.Error).
				Updates(map[string]any{"status": model.TakeoverStatusPending, "error": "", "finished_at": nil})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errx.Conflict("接管条目状态已变化，请刷新后重试")
			}
		}
		return nil
	})
}

type ItemSyncSummary struct {
	TaskID      string
	Status      string
	SyncStatus  string
	GraduatedAt *time.Time
}

func (r *TakeoverRepository) ItemSyncSummaries(ctx context.Context, ids []string) ([]ItemSyncSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []ItemSyncSummary
	err := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Select("task_id, status, sync_status, graduated_at").Where("task_id IN ?", ids).Find(&rows).Error
	return rows, err
}
