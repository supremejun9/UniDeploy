package model

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

var ErrBuildTemplateNotFound = errors.New("build template not found")

var ErrBuildTemplateVersionNotFound = errors.New("build template version not found")

// DockerfileSource 应用 Dockerfile 来源三选一：
//   - "" / "repo"：仓库内 Dockerfile（dockerfile_path，现状默认，存量应用零迁移）
//   - "template"：平台模板 + 参数（ARG 注入，参数经 build-arg 覆盖模板默认值）
//   - "inline"：应用自定义 Dockerfile 内容（存平台，不依赖项目仓库）
const (
	DockerfileSourceRepo     = "repo"
	DockerfileSourceTemplate = "template"
	DockerfileSourceInline   = "inline"
)

// BuildTemplateParam 模板参数 schema 单项：构建时以 build-arg:Name=Value 注入，
// 模板正文须含对应 `ARG Name` 声明（保存模板时校验），默认值仅用于表单预填
type BuildTemplateParam struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     string `json:"default,omitempty"`
}

// BuildTemplate 平台托管 Dockerfile 模板：系统设置集中维护，应用按
// 「模板 + 参数」构建；应用配置以模板 ID + 版本快照引用，模板升级不自动
// 波及存量应用（升级语义：应用侧显式跟随最新）
type BuildTemplate struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 0056：仅约束未软删记录（软删后允许重建同名）
	Name string `gorm:"uniqueIndex:idx_build_templates_name,where:deleted_at IS NULL;size:255;not null" json:"name"`
	// Category 模板形态（java-springboot / java-multi-module / java-war / node-frontend），
	// 自由字符串便于扩展新形态
	Category string `gorm:"size:50;not null;default:''" json:"category"`
	// Version 模板版本号，从 1 起；内容每次保存 +1，应用侧按「ID+版本」快照
	Version int `gorm:"not null;default:1" json:"version"`
	// ParamsSchema 参数定义清单；参数经 build-arg 注入（ARG 注入式，不做文本替换）
	ParamsSchema []BuildTemplateParam `gorm:"serializer:json;type:jsonb" json:"params_schema"`
	// Content 模板正文（Dockerfile）；FROM 基础镜像走平台保留键
	// BUILD_BASE_IMAGE / RUNTIME_BASE_IMAGE（基础镜像库下拉快照）
	Content string `gorm:"type:text;not null" json:"content"`
	// IsBuiltin 内置 seed 模板标记：内置模板不可删除，可编辑出 v2+
	IsBuiltin bool   `gorm:"column:is_builtin;not null;default:false" json:"is_builtin"`
	Remarks   string `gorm:"size:500;not null;default:''" json:"remarks,omitempty"`
	CreatedBy string `gorm:"size:255;not null;default:''" json:"created_by"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (t *BuildTemplate) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = NewUUID()
	}
	if t.Version <= 0 {
		t.Version = 1
	}
	return nil
}

// TableName 对齐 migrations/0056 表名
func (BuildTemplate) TableName() string { return "build_templates" }

// BuildTemplateVersion 模板版本不可变快照：每次内容/参数变更保存时落一行，
// 应用按「模板 ID + 版本号」钉住解析，模板继续升级不影响存量应用
type BuildTemplateVersion struct {
	ID         string `gorm:"primaryKey;type:uuid" json:"id"`
	TemplateID string `gorm:"column:template_id;type:uuid;not null;uniqueIndex:idx_build_template_versions_template_version,priority:1" json:"template_id"`
	Version    int    `gorm:"column:version;not null;uniqueIndex:idx_build_template_versions_template_version,priority:2" json:"version"`
	// ParamsSchema 该版本的参数定义快照（按固定版本渲染/校验参数）
	ParamsSchema []BuildTemplateParam `gorm:"serializer:json;type:jsonb" json:"params_schema"`
	// Content 该版本的模板正文快照
	Content   string    `gorm:"type:text;not null" json:"content"`
	Remarks   string    `gorm:"size:500;not null;default:''" json:"remarks,omitempty"`
	CreatedBy string    `gorm:"size:255;not null;default:''" json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (v *BuildTemplateVersion) BeforeCreate(tx *gorm.DB) error {
	if v.ID == "" {
		v.ID = NewUUID()
	}
	return nil
}

func (BuildTemplateVersion) TableName() string { return "build_template_versions" }
