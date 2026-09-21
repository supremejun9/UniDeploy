package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type SystemSettingRepository struct {
	db *gorm.DB
}

func NewSystemSettingRepository(db *gorm.DB) *SystemSettingRepository {
	return &SystemSettingRepository{db: db}
}

func (r *SystemSettingRepository) FindByKey(ctx context.Context, key string) (*model.SystemSetting, error) {
	var setting model.SystemSetting
	if err := r.db.WithContext(ctx).Where("key = ?", key).First(&setting).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &setting, nil
}

func (r *SystemSettingRepository) Upsert(ctx context.Context, setting *model.SystemSetting) error {
	// 以 key 为唯一键执行 upsert
	return r.db.WithContext(ctx).
		Where("key = ?", setting.Key).
		Assign(map[string]any{
			"value":      setting.Value,
			"updated_at": gorm.Expr("NOW()"),
		}).
		FirstOrCreate(setting).Error
}
