package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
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
			return nil, model.ErrTakeoverTaskNotFound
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
			return nil, model.ErrTakeoverTaskNotFound
		}
		return nil, err
	}
	return &item, nil
}

func (r *TakeoverRepository) SaveItem(ctx context.Context, item *model.TakeoverItem) error {
	return r.db.WithContext(ctx).Save(item).Error
}
