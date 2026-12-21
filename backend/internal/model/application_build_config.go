package model

import (
	"time"

	"gorm.io/gorm"
)

// ApplicationBuildConfig 应用在单个环境的构建配置（镜像仓库 + Dockerfile 来源）。
// 行不存在时回退 applications 表的同名字段（创建表单填写的各环境初始值）；
// 任一环境保存过即完全独立，互不影响。
type ApplicationBuildConfig struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// (application_id, environment_id) 的部分唯一索引由 migrations/0066 与
	// database.AutoMigrate 创建，模型不再声明索引，避免 AutoMigrate
	// 额外建一条覆盖列相同的非唯一索引造成写放大
	ApplicationID string `gorm:"column:application_id;type:uuid;not null" json:"application_id"`
	EnvironmentID string `gorm:"column:environment_id;type:uuid;not null" json:"environment_id"`

	RegistryType         string `gorm:"column:registry_type;size:50;default:''" json:"registry_type"`
	RegistryURL          string `gorm:"column:registry_url;size:500;default:''" json:"registry_url"`
	RegistryProject      string `gorm:"column:registry_project;size:255;default:''" json:"registry_project"`
	RegistryCredentialID string `gorm:"column:registry_credential_id;size:64;default:''" json:"registry_credential_id"`
	DockerfileSource     string `gorm:"column:dockerfile_source;size:20;default:'repo'" json:"dockerfile_source"`
	DockerfilePath       string `gorm:"column:dockerfile_path;size:255;default:/Dockerfile" json:"dockerfile_path"`
	BuildTemplateID      string `gorm:"column:build_template_id;size:64;default:''" json:"build_template_id,omitempty"`
	// BuildTemplateVersion 钉住的模板版本快照号（>0 按版本快照解析；0 兼容历史数据）
	BuildTemplateVersion int               `gorm:"column:build_template_version;not null;default:0" json:"build_template_version,omitempty"`
	BuildTemplateParams  map[string]string `gorm:"serializer:json;type:jsonb;column:build_template_params" json:"build_template_params,omitempty"`
	DockerfileInline     string            `gorm:"column:dockerfile_inline;type:text;default:''" json:"dockerfile_inline,omitempty"`
	// InlineParams inline Dockerfile 的 ARG 参数覆盖值（migrations/0072）：仅存非空值
	// （空值=沿用 Dockerfile 里 ARG 默认值）；ARG 声明解析自正文，构建期 build-arg 注入
	InlineParams map[string]string `gorm:"serializer:json;type:jsonb;column:inline_params" json:"inline_params,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (ApplicationBuildConfig) TableName() string { return "application_build_configs" }

func (c *ApplicationBuildConfig) BeforeCreate(tx *gorm.DB) error {
	if c.ID == "" {
		c.ID = NewUUID()
	}
	// json 序列化器把 nil map 写成 SQL NULL，会绕过列默认值触发 NOT NULL（23502）
	if c.BuildTemplateParams == nil {
		c.BuildTemplateParams = map[string]string{}
	}
	if c.InlineParams == nil {
		c.InlineParams = map[string]string{}
	}
	return nil
}
