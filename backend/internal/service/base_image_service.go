package service

import (
	"context"
	"errors"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// BaseImageService Native 基础镜像库管理（settings:manage）
type BaseImageService struct {
	images *repository.BaseImageRepository
}

func NewBaseImageService(images *repository.BaseImageRepository) *BaseImageService {
	return &BaseImageService{images: images}
}

// List 返回基础镜像列表
func (s *BaseImageService) List(ctx context.Context) ([]model.BaseImage, error) {
	return s.images.List(ctx)
}

// SaveBaseImageInput 创建输入；Update 复用（指针字段语义见 UpdateBaseImageInput）
type SaveBaseImageInput struct {
	Name     string
	ImageRef string
	Remarks  string
}

// validateBaseImageInput 校验镜像库条目；镜像引用规则与构建期
// native/job.go validateInput 对齐（不允许空白或引号），入库即拦截，
// 避免选中后才在构建触发时报错
func validateBaseImageInput(in SaveBaseImageInput) error {
	if in.Name == "" {
		return errx.Validation("镜像名称不能为空")
	}
	if in.ImageRef == "" {
		return errx.Validation("镜像地址不能为空")
	}
	if strings.TrimSpace(in.ImageRef) != in.ImageRef || strings.ContainsAny(in.ImageRef, " \t\n\"'") {
		return errx.Validation("镜像地址非法（不允许空白或引号）: " + in.ImageRef)
	}
	return nil
}

// Create 创建基础镜像条目
func (s *BaseImageService) Create(ctx context.Context, in SaveBaseImageInput, createdBy string) (*model.BaseImage, error) {
	in.Name = trim(in.Name)
	in.ImageRef = strings.TrimSpace(in.ImageRef)
	in.Remarks = trim(in.Remarks)
	if err := validateBaseImageInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.images.ExistsByName(ctx, in.Name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("镜像名称已存在: " + in.Name)
	}
	image := &model.BaseImage{
		Name:      in.Name,
		ImageRef:  in.ImageRef,
		Remarks:   in.Remarks,
		CreatedBy: createdBy,
	}
	if err := s.images.Create(ctx, image); err != nil {
		return nil, err
	}
	return image, nil
}

// UpdateBaseImageInput 部分更新
type UpdateBaseImageInput struct {
	Name     *string
	ImageRef *string
	Remarks  *string
}

func (s *BaseImageService) Update(ctx context.Context, id string, in UpdateBaseImageInput) (*model.BaseImage, error) {
	image, err := s.findImage(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name != nil {
		image.Name = trim(*in.Name)
	}
	if in.ImageRef != nil {
		image.ImageRef = strings.TrimSpace(*in.ImageRef)
	}
	if in.Remarks != nil {
		image.Remarks = trim(*in.Remarks)
	}
	if err := validateBaseImageInput(SaveBaseImageInput{
		Name:     image.Name,
		ImageRef: image.ImageRef,
		Remarks:  image.Remarks,
	}); err != nil {
		return nil, err
	}
	if exists, err := s.images.ExistsByName(ctx, image.Name, id); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("镜像名称已存在: " + image.Name)
	}
	if err := s.images.Update(ctx, image); err != nil {
		return nil, err
	}
	return image, nil
}

// Delete 删除基础镜像条目；已被流水线按地址引用时拒绝。
// 镜像以字符串快照写入流水线，按 image_ref 精确匹配判断引用
func (s *BaseImageService) Delete(ctx context.Context, id string) error {
	image, err := s.findImage(ctx, id)
	if err != nil {
		return err
	}
	bound, err := s.images.CountBoundPipelines(ctx, image.ImageRef)
	if err != nil {
		return err
	}
	if bound > 0 {
		return errx.Conflict("镜像地址已被流水线配置引用，请先在应用流水线配置中更换基础镜像")
	}
	if err := s.images.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrBaseImageNotFound) {
			return errx.NotFound("基础镜像不存在")
		}
		return err
	}
	return nil
}

// BaseImageOption 流水线配置基础镜像下拉的轻量选项（登录用户可读）
type BaseImageOption struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ImageRef string `json:"image_ref"`
	Remarks  string `json:"remarks,omitempty"`
}

// ListOptions 返回流水线配置基础镜像下拉的轻量选项
func (s *BaseImageService) ListOptions(ctx context.Context) ([]BaseImageOption, error) {
	images, err := s.images.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BaseImageOption, 0, len(images))
	for _, image := range images {
		out = append(out, BaseImageOption{
			ID:       image.ID,
			Name:     image.Name,
			ImageRef: image.ImageRef,
			Remarks:  image.Remarks,
		})
	}
	return out, nil
}

func (s *BaseImageService) findImage(ctx context.Context, id string) (*model.BaseImage, error) {
	image, err := s.images.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrBaseImageNotFound) {
			return nil, errx.NotFound("基础镜像不存在")
		}
		return nil, err
	}
	return image, nil
}
