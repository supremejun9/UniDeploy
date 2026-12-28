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

// CountByCredential 统计仍活跃应用的环境构建配置引用该镜像凭证的数量（凭证删除保护）
func (r *ApplicationBuildConfigRepository) CountByCredential(ctx context.Context, credentialID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.ApplicationBuildConfig{}).
		Joins("JOIN applications a ON a.id = application_build_configs.application_id AND a.deleted_at IS NULL").
		Where("application_build_configs.registry_credential_id = ?", credentialID).
		Count(&n).Error
	return n, err
}

// BuildConfigCredentialRef 按环境构建配置对镜像凭证的引用明细。
type BuildConfigCredentialRef struct {
	ID              string `gorm:"column:id"`
	ApplicationID   string `gorm:"column:application_id"`
	ApplicationName string `gorm:"column:application_name"`
	EnvironmentID   string `gorm:"column:environment_id"`
	EnvironmentName string `gorm:"column:environment_name"`
	RegistryURL     string `gorm:"column:registry_url"`
}

// ListByCredentialWithDetails 列出引用该镜像凭证的全部活跃应用环境构建配置明细。
func (r *ApplicationBuildConfigRepository) ListByCredentialWithDetails(ctx context.Context, credentialID string) ([]BuildConfigCredentialRef, error) {
	var rows []BuildConfigCredentialRef
	err := r.db.WithContext(ctx).
		Table("application_build_configs bc").
		Select("bc.id::text AS id, bc.application_id::text AS application_id, a.name AS application_name, bc.environment_id::text AS environment_id, COALESCE(e.name, '') AS environment_name, bc.registry_url").
		Joins("JOIN applications a ON a.id = bc.application_id AND a.deleted_at IS NULL").
		Joins("LEFT JOIN environments e ON e.id = bc.environment_id AND e.deleted_at IS NULL").
		Where("bc.deleted_at IS NULL AND bc.registry_credential_id = ?", credentialID).
		Order("a.name ASC, e.name ASC").
		Scan(&rows).Error
	return rows, err
}
