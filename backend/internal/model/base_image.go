package model

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

var ErrBaseImageNotFound = errors.New("base image not found")

// BaseImage Native 基础镜像库条目：系统设置集中维护的构建基础镜像
// （如 jdk21-native → harbor.example.com/base/jdk:21），流水线配置经下拉
// 选择后把镜像地址以字符串快照写入 native_config.base_image
type BaseImage struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0041：仅约束未软删记录（软删后允许重建同名）
	Name string `gorm:"uniqueIndex:idx_base_images_name,where:deleted_at IS NULL;size:255;not null" json:"name"`
	// ImageRef 镜像引用（registry/repo:tag），构建期作为 BUILD_BASE_IMAGE 传入
	ImageRef string `gorm:"column:image_ref;size:500;not null" json:"image_ref"`
	// Remarks 用途备注
	Remarks   string `gorm:"size:500;not null;default:''" json:"remarks,omitempty"`
	CreatedBy string `gorm:"size:255;not null;default:''" json:"created_by"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (i *BaseImage) BeforeCreate(tx *gorm.DB) error {
	if i.ID == "" {
		i.ID = NewUUID()
	}
	return nil
}

// TableName 对齐 migrations/0041 表名
func (BaseImage) TableName() string { return "base_images" }
