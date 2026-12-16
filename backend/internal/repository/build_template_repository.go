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

// CreateWithSnapshot 创建模板并在同一事务落当前版本（v1）快照
func (r *BuildTemplateRepository) CreateWithSnapshot(ctx context.Context, tmpl *model.BuildTemplate) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(tmpl).Error; err != nil {
			return err
		}
		return tx.Create(templateVersionSnapshot(tmpl)).Error
	})
}

func (r *BuildTemplateRepository) Update(ctx context.Context, tmpl *model.BuildTemplate) error {
	return r.db.WithContext(ctx).Save(tmpl).Error
}

// UpdateWithSnapshot 保存模板；版本号递增（内容/参数变更）时同事务追加版本快照
func (r *BuildTemplateRepository) UpdateWithSnapshot(ctx context.Context, tmpl *model.BuildTemplate, snapshot bool) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(tmpl).Error; err != nil {
			return err
		}
		if !snapshot {
			return nil
		}
		return tx.Create(templateVersionSnapshot(tmpl)).Error
	})
}

func templateVersionSnapshot(tmpl *model.BuildTemplate) *model.BuildTemplateVersion {
	return &model.BuildTemplateVersion{
		TemplateID:   tmpl.ID,
		Version:      tmpl.Version,
		ParamsSchema: tmpl.ParamsSchema,
		Content:      tmpl.Content,
		Remarks:      tmpl.Remarks,
		CreatedBy:    tmpl.CreatedBy,
	}
}

// ListVersions 模板全部版本快照（新版本在前）
func (r *BuildTemplateRepository) ListVersions(ctx context.Context, templateID string) ([]model.BuildTemplateVersion, error) {
	var versions []model.BuildTemplateVersion
	if err := r.db.WithContext(ctx).
		Where("template_id = ?", templateID).
		Order("version DESC").
		Find(&versions).Error; err != nil {
		return nil, err
	}
	return versions, nil
}

// ListAllVersions 全部模板版本快照（下拉选项附带各版本参数 schema 用）
func (r *BuildTemplateRepository) ListAllVersions(ctx context.Context) ([]model.BuildTemplateVersion, error) {
	var versions []model.BuildTemplateVersion
	if err := r.db.WithContext(ctx).Order("template_id, version DESC").Find(&versions).Error; err != nil {
		return nil, err
	}
	return versions, nil
}

// FindVersion 单版本快照；不存在返回 model.ErrBuildTemplateVersionNotFound
func (r *BuildTemplateRepository) FindVersion(ctx context.Context, templateID string, version int) (*model.BuildTemplateVersion, error) {
	var v model.BuildTemplateVersion
	if err := r.db.WithContext(ctx).
		Where("template_id = ? AND version = ?", templateID, version).
		First(&v).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrBuildTemplateVersionNotFound
		}
		return nil, err
	}
	return &v, nil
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

// CountBoundApplications 统计按该模板配置构建的应用数（删除/升级影响面提示用）。
// 应用级 build_template_id 与按环境隔离的 application_build_configs.build_template_id
// 两处都可能绑定（环境配置可脱离应用级字段独立引用模板），任一处命中即算
func (r *BuildTemplateRepository) CountBoundApplications(ctx context.Context, templateID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&model.Application{}).
		Where("build_template_id = ?", templateID).
		Count(&n).Error
	if err != nil {
		return 0, err
	}
	var envN int64
	err = r.db.WithContext(ctx).
		Model(&model.ApplicationBuildConfig{}).
		Where("build_template_id = ?", templateID).
		Count(&envN).Error
	if err != nil {
		return 0, err
	}
	return n + envN, nil
}
