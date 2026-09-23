package model

import (
	"time"

	"gorm.io/gorm"
)

// API Token scope（R21）：read=全部 GET；deploy=部署提交/回滚/审批操作
const (
	TokenScopeRead   = "read"
	TokenScopeDeploy = "deploy"
)

// TokenPrefix API Token 明文前缀：认证中间件以此识别 API Token 与 JWT
const TokenPrefix = "unid_"

// ValidTokenScopes 合法 scope 集合
func ValidTokenScopes() []string {
	return []string{TokenScopeRead, TokenScopeDeploy}
}

// IsValidTokenScope 校验 scope 是否在支持范围内
func IsValidTokenScope(scope string) bool {
	switch scope {
	case TokenScopeRead, TokenScopeDeploy:
		return true
	}
	return false
}

// APIToken 个人 API Token：明文仅创建时返回一次，库中存 SHA256 哈希；
// prefix（unid_+前 8 位哈希前明文）用于列表展示与日志识别
type APIToken struct {
	ID     string `gorm:"primaryKey;type:uuid" json:"id"`
	UserID string `gorm:"column:user_id;type:uuid;not null;index" json:"user_id"`
	Name   string `gorm:"size:100;not null" json:"name"`
	// TokenHash SHA256 hex（64 字符），唯一约束对齐 migrations/0024（仅未删除）
	TokenHash string `gorm:"column:token_hash;size:64;not null;uniqueIndex:idx_api_tokens_hash,where:deleted_at IS NULL" json:"-"`
	// Prefix 明文前缀（unid_+8 字符），用于列表展示识别
	Prefix     string     `gorm:"size:16;not null" json:"prefix"`
	Scopes     StringList `gorm:"column:scopes;type:jsonb" json:"scopes"`
	LastUsedAt *time.Time `gorm:"column:last_used_at" json:"last_used_at,omitempty"`
	// ExpiresAt 过期时间（可空=永不过期）
	ExpiresAt *time.Time     `gorm:"column:expires_at" json:"expires_at,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

// TableName 固定物理表名与 migrations/0024 一致
func (APIToken) TableName() string { return "api_tokens" }

func (t *APIToken) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = NewUUID()
	}
	return nil
}
