package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type BuildTemplateRepository struct {
	db *gorm.DB
}

func NewBuildTemplateRepository(db *gorm.DB) *BuildTemplateRepository {
	return &BuildTemplateRepository{db: db}
}

// List 返回模板列表（按创建时间倒序）
func (r *BuildTemplateRepository) List(ctx context.Context) ([]model.BuildTemplate, error) {
	var templates []model.BuildTemplate
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&templates).Error; err != nil {
		return nil, err
	}
	return templates, nil
}

// FindByID 单条查询；不存在时返回 model.ErrBuildTemplateNotFound
func (r *BuildTemplateRepository) FindByID(ctx context.Context, id string) (*model.BuildTemplate, error) {
	var tmpl model.BuildTemplate
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&tmpl).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrBuildTemplateNotFound
		}
		return nil, err
	}
	return &tmpl, nil
}

func (r *BuildTemplateRepository) Create(ctx context.Context, tmpl *model.BuildTemplate) error {
	return r.db.WithContext(ctx).Create(tmpl).Error
}

func (r *BuildTemplateRepository) Update(ctx context.Context, tmpl *model.BuildTemplate) error {
	return r.db.WithContext(ctx).Save(tmpl).Error
}

func (r *BuildTemplateRepository) Delete(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&model.BuildTemplate{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return model.ErrBuildTemplateNotFound
	}
	return nil
}

func (r *BuildTemplateRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.BuildTemplate{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// CountBoundApplications 统计按该模板配置构建的应用数（删除/升级影响面提示用）
func (r *BuildTemplateRepository) CountBoundApplications(ctx context.Context, templateID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&model.Application{}).
		Where("build_template_id = ?", templateID).
		Count(&n).Error
	return n, err
}
