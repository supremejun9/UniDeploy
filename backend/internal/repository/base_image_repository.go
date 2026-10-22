package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type BaseImageRepository struct {
	db *gorm.DB
}

func NewBaseImageRepository(db *gorm.DB) *BaseImageRepository {
	return &BaseImageRepository{db: db}
}

// List 返回全部基础镜像（按创建时间倒序）
func (r *BaseImageRepository) List(ctx context.Context) ([]model.BaseImage, error) {
	var images []model.BaseImage
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&images).Error; err != nil {
		return nil, err
	}
	return images, nil
}

// FindByID 单条查询；未软删记录不存在时返回 model.ErrBaseImageNotFound
func (r *BaseImageRepository) FindByID(ctx context.Context, id string) (*model.BaseImage, error) {
	var image model.BaseImage
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&image).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrBaseImageNotFound
		}
		return nil, err
	}
	return &image, nil
}

func (r *BaseImageRepository) Create(ctx context.Context, image *model.BaseImage) error {
	return r.db.WithContext(ctx).Create(image).Error
}

func (r *BaseImageRepository) Update(ctx context.Context, image *model.BaseImage) error {
	return r.db.WithContext(ctx).Save(image).Error
}

func (r *BaseImageRepository) Delete(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&model.BaseImage{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return model.ErrBaseImageNotFound
	}
	return nil
}

func (r *BaseImageRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.BaseImage{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// CountBoundPipelines 统计 base_image 已配置为该镜像地址的流水线数量（删除前提示用）。
// 镜像以字符串快照写入 native_config.base_image，按地址匹配而非 ID；
// Model 驱动以注入软删作用域：应用删除级联软删的流水线不计为引用
func (r *BaseImageRepository) CountBoundPipelines(ctx context.Context, imageRef string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&model.Pipeline{}).
		Where("native_config->>'base_image' = ?", imageRef).
		Count(&n).Error
	return n, err
}
