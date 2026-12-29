package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// ApplicationSecretRepository 平台托管加密业务 Secret 仓储（只写不回显，严禁落入 GitLab）。
type ApplicationSecretRepository struct {
	db *gorm.DB
}

func NewApplicationSecretRepository(db *gorm.DB) *ApplicationSecretRepository {
	return &ApplicationSecretRepository{db: db}
}

func (r *ApplicationSecretRepository) ListByAppAndEnv(ctx context.Context, appID, envID string) ([]model.ApplicationSecret, error) {
	var items []model.ApplicationSecret
	q := r.db.WithContext(ctx).Where("application_id = ?", appID)
	if envID != "" {
		q = q.Where("environment_id = ?", envID)
	}
	err := q.Order("secret_name ASC").Find(&items).Error
	if items == nil {
		items = []model.ApplicationSecret{}
	}
	return items, err
}

func (r *ApplicationSecretRepository) FindByID(ctx context.Context, id string) (*model.ApplicationSecret, error) {
	var item model.ApplicationSecret
	err := r.db.WithContext(ctx).First(&item, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *ApplicationSecretRepository) FindByAppEnvAndName(ctx context.Context, appID, envID, secretName string) (*model.ApplicationSecret, error) {
	var item model.ApplicationSecret
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ? AND secret_name = ?", appID, envID, secretName).
		First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *ApplicationSecretRepository) Create(ctx context.Context, secret *model.ApplicationSecret) error {
	return r.db.WithContext(ctx).Create(secret).Error
}

func (r *ApplicationSecretRepository) Update(ctx context.Context, secret *model.ApplicationSecret) error {
	return r.db.WithContext(ctx).Save(secret).Error
}

func (r *ApplicationSecretRepository) UpdateSyncStatus(ctx context.Context, id string, syncedAt *time.Time, syncErr string) error {
	updates := map[string]any{
		"last_sync_error": syncErr,
		"updated_at":      time.Now(),
	}
	if syncedAt != nil {
		updates["last_synced_at"] = *syncedAt
	}
	return r.db.WithContext(ctx).
		Model(&model.ApplicationSecret{}).
		Where("id = ?", id).
		Updates(updates).Error
}

func (r *ApplicationSecretRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&model.ApplicationSecret{}).Error
}

func (r *ApplicationSecretRepository) DeleteByAppAndEnv(ctx context.Context, appID, envID string) error {
	if appID == "" || envID == "" {
		return nil
	}
	db := r.db.WithContext(ctx)
	if !db.Migrator().HasTable(&model.ApplicationSecret{}) {
		return nil
	}
	return db.Where("application_id = ? AND environment_id = ?", appID, envID).Delete(&model.ApplicationSecret{}).Error
}
