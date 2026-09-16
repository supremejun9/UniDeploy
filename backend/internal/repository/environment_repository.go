package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type EnvironmentListFilter struct {
	IsActive *bool
}

type EnvironmentRepository struct {
	db *gorm.DB
}

func NewEnvironmentRepository(db *gorm.DB) *EnvironmentRepository {
	return &EnvironmentRepository{db: db}
}

func (r *EnvironmentRepository) List(ctx context.Context, filter EnvironmentListFilter) ([]model.Environment, error) {
	query := r.db.WithContext(ctx).Model(&model.Environment{})
	if filter.IsActive != nil {
		query = query.Where("is_active = ?", *filter.IsActive)
	}
	var envs []model.Environment
	if err := query.Order("created_at ASC").Find(&envs).Error; err != nil {
		return nil, err
	}
	return envs, nil
}

func (r *EnvironmentRepository) FindByID(ctx context.Context, id string) (*model.Environment, error) {
	var env model.Environment
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrEnvironmentNotFound
		}
		return nil, err
	}
	return &env, nil
}

func (r *EnvironmentRepository) FindByName(ctx context.Context, name string) (*model.Environment, error) {
	var env model.Environment
	if err := r.db.WithContext(ctx).Where("name = ?", name).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrEnvironmentNotFound
		}
		return nil, err
	}
	return &env, nil
}

func (r *EnvironmentRepository) Create(ctx context.Context, env *model.Environment) error {
	return r.db.WithContext(ctx).Create(env).Error
}

func (r *EnvironmentRepository) Update(ctx context.Context, env *model.Environment) error {
	return r.db.WithContext(ctx).Model(env).
		Select("name", "k8s_cluster_url", "k8s_kubeconfig", "argocd_url", "argocd_token", "registry_url", "is_active",
			"require_approval", "default_approvers", "rollback_require_approval", "is_production", "updated_at").
		Updates(env).Error
}

func (r *EnvironmentRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Environment{}, "id = ?", id).Error
}

func (r *EnvironmentRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.Environment{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// UpdateConnectionStatus 持久化连通性测试结果（仪表盘复用）
func (r *EnvironmentRepository) UpdateConnectionStatus(ctx context.Context, id string, status string, at *time.Time) error {
	return r.db.WithContext(ctx).Model(&model.Environment{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"last_connection_status": status,
			"last_connection_at":     at,
			"updated_at":             time.Now(),
		}).Error
}
