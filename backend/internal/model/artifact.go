package model

import (
	"time"

	"gorm.io/gorm"
)

// ArtifactRepository 制品仓库（逻辑分组；存储路径由 storage 抽象解析）
type ArtifactRepository struct {
	ID          string         `gorm:"primaryKey;type:uuid" json:"id"`
	Name        string         `gorm:"uniqueIndex;size:255;not null" json:"name"`
	Description string         `gorm:"size:500" json:"description"`
	StoragePath string         `gorm:"column:storage_path;size:500;not null;default:''" json:"storage_path"`
	CreatedBy   string         `gorm:"column:created_by;size:255;not null" json:"created_by"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"-"`
}

func (r *ArtifactRepository) BeforeCreate(tx *gorm.DB) error {
	if r.ID == "" {
		r.ID = NewUUID()
	}
	return nil
}

// Artifact 制品（上传的二进制文件）
// Artifact 制品元数据。
// RepositoryID/FileName/Version 复合部分唯一索引（migrations/0018，WHERE deleted_at IS NULL）
// 是并发上传同名同版本的硬约束兜底，三字段共享 idx_artifacts_repo_name_version
type Artifact struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// RepositoryID 单列索引（列表过滤）+ 复合唯一索引成员；Version 空串视为普通值参与唯一约束
	RepositoryID  string         `gorm:"column:repository_id;type:uuid;not null;index;uniqueIndex:idx_artifacts_repo_name_version,where:deleted_at IS NULL" json:"repository_id"`
	ApplicationID *string        `gorm:"column:application_id;type:uuid" json:"application_id"`
	FileName      string         `gorm:"column:file_name;size:500;not null;uniqueIndex:idx_artifacts_repo_name_version,where:deleted_at IS NULL" json:"file_name"`
	Version       string         `gorm:"size:100;uniqueIndex:idx_artifacts_repo_name_version,where:deleted_at IS NULL" json:"version"`
	Size          int64          `gorm:"not null;default:0" json:"size"`
	SHA256        string         `gorm:"column:sha256;size:64" json:"sha256"`
	ContentType   string         `gorm:"column:content_type;size:255" json:"content_type"`
	StorageKey    string         `gorm:"column:storage_key;size:700;not null" json:"-"`
	UploadedBy    string         `gorm:"column:uploaded_by;size:255;not null" json:"uploaded_by"`
	CreatedAt     time.Time      `json:"created_at"`
	DeletedAt     gorm.DeletedAt `gorm:"index" json:"-"`

	Repository  *ArtifactRepository `gorm:"foreignKey:RepositoryID" json:"repository,omitempty"`
	Application *Application        `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
}

func (a *Artifact) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = NewUUID()
	}
	return nil
}

// Credential 制品存储后端凭证（预留：local / oss / s3）
type Credential struct {
	ID        string         `gorm:"primaryKey;type:uuid" json:"id"`
	Name      string         `gorm:"uniqueIndex;size:255;not null" json:"name"`
	Type      string         `gorm:"size:50;not null;default:local" json:"type"`
	Config    JSONValue      `gorm:"column:config;type:jsonb" json:"config"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (c *Credential) BeforeCreate(tx *gorm.DB) error {
	if c.ID == "" {
		c.ID = NewUUID()
	}
	return nil
}
