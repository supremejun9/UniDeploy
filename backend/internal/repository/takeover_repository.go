package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

type TakeoverRepository struct {
	db *gorm.DB
}

func NewTakeoverRepository(db *gorm.DB) *TakeoverRepository {
	return &TakeoverRepository{db: db}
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

func (r *TakeoverRepository) CreateItems(ctx context.Context, items []model.TakeoverItem) error {
	return r.db.WithContext(ctx).Create(&items).Error
}

func (r *TakeoverRepository) ListItemsByTask(ctx context.Context, taskID string) ([]model.TakeoverItem, error) {
	var items []model.TakeoverItem
	if err := r.db.WithContext(ctx).Where("task_id = ?", taskID).Order("created_at ASC").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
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

func (r *TakeoverRepository) SaveItem(ctx context.Context, item *model.TakeoverItem) error {
	return r.db.WithContext(ctx).Save(item).Error
}

// ClaimItemSync serializes clicks across processes. Legacy completed rows are
// excluded, because the old takeover flow already called ArgoCD Sync.
func (r *TakeoverRepository) ClaimItemSync(ctx context.Context, id string) (bool, error) {
	result := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND status = ? AND argocd_app_name <> '' AND (sync_status IN ? OR (sync_status = ? AND updated_at < ?))", id, model.TakeoverStatusSuccess, []string{"pending", "failed"}, "syncing", time.Now().Add(-10*time.Minute)).
		Updates(map[string]any{"sync_status": "syncing", "sync_error": "", "updated_at": time.Now()})
	return result.RowsAffected == 1, result.Error
}

func (r *TakeoverRepository) FinishItemSync(ctx context.Context, id, status, message string, syncedAt *time.Time) error {
	result := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("id = ? AND sync_status = ?", id, "syncing").
		Updates(map[string]any{"sync_status": status, "sync_error": message, "synced_at": syncedAt, "updated_at": time.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("同步状态已被其他操作更改")
	}
	return nil
}

// RecoverStaleItemSync makes interrupted background syncs retryable on the next
// task read. The worker itself has a six-minute deadline.
func (r *TakeoverRepository) RecoverStaleItemSync(ctx context.Context) error {
	return r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("sync_status = ? AND updated_at < ?", "syncing", time.Now().Add(-10*time.Minute)).
		Updates(map[string]any{"sync_status": "failed", "sync_error": "同步进程已中断或超时，请核对 ArgoCD 状态后重试"}).Error
}

type ItemSyncSummary struct {
	TaskID     string
	Status     string
	SyncStatus string
}

func (r *TakeoverRepository) ItemSyncSummaries(ctx context.Context, ids []string) ([]ItemSyncSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []ItemSyncSummary
	err := r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Select("task_id, status, sync_status").Where("task_id IN ?", ids).Find(&rows).Error
	return rows, err
}
