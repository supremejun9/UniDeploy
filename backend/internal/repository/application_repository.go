package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type ApplicationListFilter struct {
	Query        string
	Page         int
	PageSize     int
	CredentialID string
	// MemberUserID 非 admin 用户的归属过滤：仅返回该用户参与（application_members 有记录）的应用；
	// 为空表示不过滤（admin 全量）
	MemberUserID string
}

type ApplicationListResult struct {
	Items    []model.Application `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

type ApplicationRepository struct {
	db *gorm.DB
}

func NewApplicationRepository(db *gorm.DB) *ApplicationRepository {
	return &ApplicationRepository{db: db}
}

func (r *ApplicationRepository) List(ctx context.Context, f ApplicationListFilter) (*ApplicationListResult, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 10
	}
	query := r.db.WithContext(ctx).Model(&model.Application{})
	if f.Query != "" {
		like := "%" + f.Query + "%"
		query = query.Where("name ILIKE ? OR git_repo ILIKE ?", like, like)
	}
	if f.CredentialID != "" {
		query = query.Where("registry_credential_id = ?", f.CredentialID)
	}
	if f.MemberUserID != "" {
		// 归属过滤：JOIN 成员表圈定用户参与的应用（成员表软删记录被排除）
		query = query.Joins(
			"JOIN application_members ON application_members.application_id = applications.id "+
				"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
			f.MemberUserID,
		)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.Application
	if err := query.
		Order("created_at DESC").
		Offset((f.Page - 1) * f.PageSize).
		Limit(f.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	return &ApplicationListResult{Items: items, Total: total, Page: f.Page, PageSize: f.PageSize}, nil
}

func (r *ApplicationRepository) FindByID(ctx context.Context, id string) (*model.Application, error) {
	var app model.Application
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&app).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApplicationNotFound
		}
		return nil, err
	}
	return &app, nil
}

func (r *ApplicationRepository) Create(ctx context.Context, app *model.Application) error {
	return r.db.WithContext(ctx).Create(app).Error
}

func (r *ApplicationRepository) Update(ctx context.Context, app *model.Application) error {
	return r.db.WithContext(ctx).Model(app).
		Select("name", "git_repo", "dockerfile_path", "default_replicas", "cpu_limit", "memory_limit", "registry_type", "registry_url", "registry_credential_id", "updated_at").
		Updates(app).Error
}

// CountByCredential 统计关联了指定凭证的应用数量
func (r *ApplicationRepository) CountByCredential(ctx context.Context, credentialID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.Application{}).
		Where("registry_credential_id = ?", credentialID).
		Count(&n).Error
	return n, err
}

func (r *ApplicationRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Application{}, "id = ?", id).Error
}

func (r *ApplicationRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.Application{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// ListAllApplications 返回全部应用（Git Webhook 按仓库 URL 匹配用，数量有限）
func (r *ApplicationRepository) ListAllApplications(ctx context.Context) ([]model.Application, error) {
	var apps []model.Application
	if err := r.db.WithContext(ctx).Find(&apps).Error; err != nil {
		return nil, err
	}
	return apps, nil
}
