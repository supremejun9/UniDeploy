package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type GitLabRepoRepository struct {
	db *gorm.DB
}

func NewGitLabRepoRepository(db *gorm.DB) *GitLabRepoRepository {
	return &GitLabRepoRepository{db: db}
}

func (r *GitLabRepoRepository) List(ctx context.Context, purpose string) ([]model.GitLabRepo, error) {
	query := r.db.WithContext(ctx).Model(&model.GitLabRepo{})
	if purpose != "" {
		query = query.Where("purpose = ?", purpose)
	}
	var repos []model.GitLabRepo
	if err := query.Order("created_at ASC").Find(&repos).Error; err != nil {
		return nil, err
	}
	return repos, nil
}

func (r *GitLabRepoRepository) FindByID(ctx context.Context, id string) (*model.GitLabRepo, error) {
	var repo model.GitLabRepo
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&repo).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrGitLabRepoNotFound
		}
		return nil, err
	}
	return &repo, nil
}

func (r *GitLabRepoRepository) FindFirstByPurpose(ctx context.Context, purpose string) (*model.GitLabRepo, error) {
	var repo model.GitLabRepo
	if err := r.db.WithContext(ctx).Where("purpose = ?", purpose).First(&repo).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrGitLabRepoNotFound
		}
		return nil, err
	}
	return &repo, nil
}

// ExistsByName 同名仓库是否已存在（软删记录不计；excludeID 用于更新场景排除自身）
func (r *GitLabRepoRepository) ExistsByName(ctx context.Context, name, excludeID string) (bool, error) {
	query := r.db.WithContext(ctx).Model(&model.GitLabRepo{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *GitLabRepoRepository) Create(ctx context.Context, repo *model.GitLabRepo) error {
	return r.db.WithContext(ctx).Create(repo).Error
}

func (r *GitLabRepoRepository) Update(ctx context.Context, repo *model.GitLabRepo) error {
	return r.db.WithContext(ctx).Save(repo).Error
}

func (r *GitLabRepoRepository) Delete(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&model.GitLabRepo{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return model.ErrGitLabRepoNotFound
	}
	return nil
}

// ListExpiring 返回已过期或在 cutoff 之前到期的 GitLab 仓库 Token 配置。
func (r *GitLabRepoRepository) ListExpiring(ctx context.Context, cutoff time.Time) ([]model.GitLabRepo, error) {
	var repos []model.GitLabRepo
	err := r.db.WithContext(ctx).
		Where("expires_at IS NOT NULL AND expires_at <= ?", cutoff).
		Order("expires_at ASC").
		Find(&repos).Error
	return repos, err
}
