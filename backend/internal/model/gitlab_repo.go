package model

import (
	"errors"
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

// GitLab 仓库用途
const (
	// GitLabRepoPurposeTemplate 应用模板仓（接管功能写入 apps/ 与读取 templates/）
	GitLabRepoPurposeTemplate = "template"
	// GitLabRepoPurposeClone 代码克隆凭证（Native 构建按 host 匹配注入克隆 Token，
	// 只读即可；与模板仓凭证解耦，避免模板仓 Token 被授予业务代码仓权限）
	GitLabRepoPurposeClone = "clone"
)

// takeover 任务/明细状态
const (
	TakeoverStatusPending    = "pending"
	TakeoverStatusRunning    = "running"
	TakeoverStatusSuccess    = "success"
	TakeoverStatusFailed     = "failed"
	TakeoverStatusSkipped    = "skipped"
	TakeoverStatusRolledBack = "rolled_back"
)

// 接管绑定状态（Application.Takeover JSON 内，无常量先例故补齐）
const (
	TakeoverBindingStatusRegistered = "registered"
	TakeoverBindingStatusRolledBack = "rolled_back"
)

// 渲染差异分级
const (
	TakeoverSeverityNone  = "none"
	TakeoverSeverityMinor = "minor"
	TakeoverSeverityMajor = "major"
)

var ErrGitLabRepoNotFound = errors.New("gitlab repo not found")

// GitLabRepo GitLab 仓库配置（token AES 加密存储）
type GitLabRepo struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0026：仅约束未软删记录
	Name          string     `gorm:"uniqueIndex:idx_gitlab_repos_name_active,where:deleted_at IS NULL;size:255;not null" json:"name"`
	URL           string     `gorm:"size:500;not null" json:"url"`
	Token         string     `gorm:"size:1000" json:"-"`
	DefaultBranch string     `gorm:"column:default_branch;size:100;not null;default:main" json:"default_branch"`
	Purpose       string     `gorm:"size:50;not null;default:template" json:"purpose"`
	CreatedBy     string     `gorm:"column:created_by;size:255" json:"created_by"`
	ExpiresAt     *time.Time `gorm:"column:expires_at" json:"expires_at,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (r *GitLabRepo) BeforeCreate(tx *gorm.DB) error {
	if r.ID == "" {
		r.ID = NewUUID()
	}
	return r.encryptSecrets()
}

func (r *GitLabRepo) BeforeUpdate(tx *gorm.DB) error {
	return r.encryptSecrets()
}

func (r *GitLabRepo) AfterFind(tx *gorm.DB) error {
	return r.decryptSecrets()
}

func (r *GitLabRepo) encryptSecrets() error {
	encrypted, err := crypto.EncryptIfPlain(r.Token)
	if err != nil {
		return err
	}
	r.Token = encrypted
	return nil
}

func (r *GitLabRepo) decryptSecrets() error {
	decrypted, err := crypto.DecryptIfEncrypted(r.Token)
	if err != nil {
		return err
	}
	r.Token = decrypted
	return nil
}

// TableName 对齐 migrations/0026 表名（GORM 默认复数化会生成 git_lab_repos）
func (GitLabRepo) TableName() string { return "gitlab_repos" }
