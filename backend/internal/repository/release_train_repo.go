package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type ReleaseTrainListFilter struct {
	EnvironmentID string
	Status        string
	Page          int
	PageSize      int
}

type ReleaseTrainListResult struct {
	Items    []model.ReleaseTrain `json:"items"`
	Total    int64                `json:"total"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
}

// ReleaseTrainRepository 多服务组合发版单仓储。
type ReleaseTrainRepository struct {
	db *gorm.DB
}

func NewReleaseTrainRepository(db *gorm.DB) *ReleaseTrainRepository {
	return &ReleaseTrainRepository{db: db}
}

func (r *ReleaseTrainRepository) CreateWithItems(ctx context.Context, train *model.ReleaseTrain) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		items := train.Items
		train.Items = nil
		if err := tx.Create(train).Error; err != nil {
			return err
		}
		if len(items) > 0 {
			for i := range items {
				items[i].TrainID = train.ID
			}
			if err := tx.Create(&items).Error; err != nil {
				return err
			}
		}
		train.Items = items
		return nil
	})
}

// ListByStatus 查询指定状态的全部组合发版单（供 leader 后台对账与 auto_advance 自动推进使用）。
func (r *ReleaseTrainRepository) ListByStatus(ctx context.Context, status string) ([]model.ReleaseTrain, error) {
	return r.ListByStatuses(ctx, []string{status})
}

// ListByStatuses 查询多个状态的全部组合发版单（同时覆盖 building 与 running 阶段对账）。
func (r *ReleaseTrainRepository) ListByStatuses(ctx context.Context, statuses []string) ([]model.ReleaseTrain, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	var items []model.ReleaseTrain
	err := r.db.WithContext(ctx).
		Preload("Environment").
		Preload("Items", func(db *gorm.DB) *gorm.DB {
			return db.Order("wave_order ASC, created_at ASC")
		}).
		Preload("Items.Application").
		Preload("Items.Deployment").
		Preload("Items.PipelineRun").
		Where("status IN ?", statuses).
		Order("created_at ASC").
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

func (r *ReleaseTrainRepository) FindByID(ctx context.Context, id string) (*model.ReleaseTrain, error) {
	var train model.ReleaseTrain
	err := r.db.WithContext(ctx).
		Preload("Environment").
		Preload("Items", func(db *gorm.DB) *gorm.DB {
			return db.Order("wave_order ASC, created_at ASC")
		}).
		Preload("Items.Application").
		Preload("Items.Deployment").
		Preload("Items.PipelineRun").
		First(&train, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &train, nil
}

func (r *ReleaseTrainRepository) List(ctx context.Context, filter ReleaseTrainListFilter) (*ReleaseTrainListResult, error) {
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	q := r.db.WithContext(ctx).Model(&model.ReleaseTrain{})
	if filter.EnvironmentID != "" {
		q = q.Where("environment_id = ?", filter.EnvironmentID)
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, err
	}

	var items []model.ReleaseTrain
	err := q.
		Preload("Environment").
		Preload("Items", func(db *gorm.DB) *gorm.DB {
			return db.Order("wave_order ASC, created_at ASC")
		}).
		Preload("Items.Application").
		Preload("Items.Deployment").
		Preload("Items.PipelineRun").
		Order("created_at DESC").
		Limit(pageSize).
		Offset((page - 1) * pageSize).
		Find(&items).Error
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.ReleaseTrain{}
	}
	return &ReleaseTrainListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (r *ReleaseTrainRepository) Update(ctx context.Context, train *model.ReleaseTrain) error {
	return r.db.WithContext(ctx).
		Model(&model.ReleaseTrain{}).
		Where("id = ?", train.ID).
		Updates(map[string]any{
			"status":       train.Status,
			"current_wave": train.CurrentWave,
			"started_at":   train.StartedAt,
			"finished_at":  train.FinishedAt,
			"updated_at":   time.Now(),
		}).Error
}

func (r *ReleaseTrainRepository) UpdateItem(ctx context.Context, item *model.ReleaseTrainItem) error {
	return r.db.WithContext(ctx).
		Model(&model.ReleaseTrainItem{}).
		Where("id = ?", item.ID).
		Updates(map[string]any{
			"image_tag":              item.ImageTag,
			"built_image_ref":        item.BuiltImageRef,
			"pipeline_id":            item.PipelineID,
			"pipeline_run_id":        item.PipelineRunID,
			"deployment_id":          item.DeploymentID,
			"previous_deployment_id": item.PreviousDeploymentID,
			"status":                 item.Status,
			"error_message":          item.ErrorMessage,
			"updated_at":             time.Now(),
		}).Error
}

func (r *ReleaseTrainRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&model.ReleaseTrain{}).Error
}
