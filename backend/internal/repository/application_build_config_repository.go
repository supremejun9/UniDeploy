package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type ApplicationBuildConfigRepository struct {
	db *gorm.DB
}

func NewApplicationBuildConfigRepository(db *gorm.DB) *ApplicationBuildConfigRepository {
	return &ApplicationBuildConfigRepository{db: db}
}

// Find 按（应用×环境）取构建配置；无行时返回 (nil, nil) —— 由服务层回退应用级初始值
func (r *ApplicationBuildConfigRepository) Find(ctx context.Context, applicationID, environmentID string) (*model.ApplicationBuildConfig, error) {
	var cfg model.ApplicationBuildConfig
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ?", applicationID, environmentID).
		First(&cfg).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &cfg, nil
}

// Save 按（应用×环境）upsert：存在即覆盖全字段，不存在即创建
func (r *ApplicationBuildConfigRepository) Save(ctx context.Context, cfg *model.ApplicationBuildConfig) error {
	existing, err := r.Find(ctx, cfg.ApplicationID, cfg.EnvironmentID)
	if err != nil {
		return err
	}
	return r.SaveWithExisting(ctx, cfg, existing)
}

// SaveWithExisting 在调用方已读取当前行时直接 upsert，避免一次重复 Find
func (r *ApplicationBuildConfigRepository) SaveWithExisting(ctx context.Context, cfg, existing *model.ApplicationBuildConfig) error {
	if existing == nil {
		return r.db.WithContext(ctx).Create(cfg).Error
	}
	cfg.ID = existing.ID
	cfg.CreatedAt = existing.CreatedAt
	return r.db.WithContext(ctx).Save(cfg).Error
}
