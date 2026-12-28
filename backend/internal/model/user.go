package model

import (
	"time"

	"gorm.io/gorm"
)

const (
	RoleAdmin     = "admin"
	RoleDeveloper = "developer"
	RoleOps       = "ops"
	RoleQA        = "qa"
)

var validRoles = map[string]struct{}{
	RoleAdmin:     {},
	RoleDeveloper: {},
	RoleOps:       {},
	RoleQA:        {},
}

func IsValidRole(role string) bool {
	_, ok := validRoles[role]
	return ok
}

type User struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0008：仅约束未删除用户（软删后允许重建同名账号），
	// 与 AutoMigrate 产物一致（F-13 迁移双轨制对齐）
	Username     string `gorm:"uniqueIndex:idx_users_username_active,where:deleted_at IS NULL;size:255;not null" json:"username"`
	Email        string `gorm:"size:255" json:"email"`
	Role         string `gorm:"size:50;not null;default:developer" json:"role"`
	AuthSource   string `gorm:"column:auth_source;size:20;not null;default:local" json:"auth_source"`
	PasswordHash string `gorm:"size:255" json:"-"`
	// TokenVersion 改密/吊销时递增；JWT 中携带签发时的版本，低于当前值即拒绝
	TokenVersion int       `gorm:"column:token_version;not null;default:0" json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`

	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

// 认证来源
const (
	AuthSourceLocal = "local"
	AuthSourceLDAP  = "ldap"
	// AuthSourceOAuth2 OAuth2 JIT 开通的账号（无本地密码，经 user_identities 绑定登录）
	AuthSourceOAuth2 = "oauth2"
)

func (u *User) BeforeCreate(tx *gorm.DB) error {
	if u.ID == "" {
		u.ID = NewUUID()
	}
	if !IsValidRole(u.Role) {
		u.Role = RoleDeveloper
	}
	return nil
}

func (u *User) IsAdmin() bool {
	return u.Role == RoleAdmin
}
