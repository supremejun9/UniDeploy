package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type RegistryCredentialRepository struct {
	db *gorm.DB
}

func NewRegistryCredentialRepository(db *gorm.DB) *RegistryCredentialRepository {
	return &RegistryCredentialRepository{db: db}
}

// List 返回全部凭证（按创建时间倒序）
func (r *RegistryCredentialRepository) List(ctx context.Context) ([]model.RegistryCredential, error) {
	var creds []model.RegistryCredential
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&creds).Error; err != nil {
		return nil, err
	}
	return creds, nil
}

func (r *RegistryCredentialRepository) FindByID(ctx context.Context, id string) (*model.RegistryCredential, error) {
	var cred model.RegistryCredential
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&cred).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrCredentialNotFound
		}
		return nil, err
	}
	return &cred, nil
}

func (r *RegistryCredentialRepository) Create(ctx context.Context, cred *model.RegistryCredential) error {
	return r.db.WithContext(ctx).Create(cred).Error
}

func (r *RegistryCredentialRepository) Update(ctx context.Context, cred *model.RegistryCredential) error {
	return r.db.WithContext(ctx).Save(cred).Error
}

func (r *RegistryCredentialRepository) Delete(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&model.RegistryCredential{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return model.ErrCredentialNotFound
	}
	return nil
}

func (r *RegistryCredentialRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.RegistryCredential{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// ListExpiring 返回已过期或在 cutoff 之前到期的镜像仓库凭证。
func (r *RegistryCredentialRepository) ListExpiring(ctx context.Context, cutoff time.Time) ([]model.RegistryCredential, error) {
	var creds []model.RegistryCredential
	err := r.db.WithContext(ctx).
		Where("expires_at IS NOT NULL AND expires_at <= ?", cutoff).
		Order("expires_at ASC").
		Find(&creds).Error
	return creds, err
}
