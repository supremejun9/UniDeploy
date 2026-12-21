package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type PipelineTemplateRepository struct {
	db *gorm.DB
}

func NewPipelineTemplateRepository(db *gorm.DB) *PipelineTemplateRepository {
	return &PipelineTemplateRepository{db: db}
}

func (r *PipelineTemplateRepository) List(ctx context.Context) ([]model.PipelineTemplate, error) {
	var list []model.PipelineTemplate
	if err := r.db.WithContext(ctx).Order("is_builtin DESC, created_at DESC").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

func (r *PipelineTemplateRepository) ListActive(ctx context.Context) ([]model.PipelineTemplate, error) {
	var list []model.PipelineTemplate
	if err := r.db.WithContext(ctx).Where("is_active = TRUE").Order("is_builtin DESC, created_at DESC").Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

func (r *PipelineTemplateRepository) FindByID(ctx context.Context, id string) (*model.PipelineTemplate, error) {
	var tmpl model.PipelineTemplate
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&tmpl).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineTemplateNotFound
		}
		return nil, err
	}
	return &tmpl, nil
}

func (r *PipelineTemplateRepository) Create(ctx context.Context, tmpl *model.PipelineTemplate) error {
	return r.db.WithContext(ctx).Create(tmpl).Error
}

func (r *PipelineTemplateRepository) Update(ctx context.Context, tmpl *model.PipelineTemplate) error {
	return r.db.WithContext(ctx).Save(tmpl).Error
}

func (r *PipelineTemplateRepository) Delete(ctx context.Context, id string) error {
	res := r.db.WithContext(ctx).Delete(&model.PipelineTemplate{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return model.ErrPipelineTemplateNotFound
	}
	return nil
}

func (r *PipelineTemplateRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	q := r.db.WithContext(ctx).Model(&model.PipelineTemplate{}).Where("name = ?", name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.Count(&n).Error
	return n > 0, err
}

func (r *PipelineTemplateRepository) FindByNameIncludeDeleted(ctx context.Context, name string) (*model.PipelineTemplate, error) {
	var tmpl model.PipelineTemplate
	if err := r.db.WithContext(ctx).Unscoped().Where("name = ?", name).First(&tmpl).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineTemplateNotFound
		}
		return nil, err
	}
	return &tmpl, nil
}
