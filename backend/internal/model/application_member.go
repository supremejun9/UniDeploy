package model

import (
	"time"

	"gorm.io/gorm"
)

// 应用成员角色（归属模型仅两值；owner 可管理成员）
const (
	AppMemberRoleOwner  = "owner"
	AppMemberRoleMember = "member"
)

var validAppMemberRoles = map[string]struct{}{
	AppMemberRoleOwner:  {},
	AppMemberRoleMember: {},
}

// IsValidApplicationMemberRole 校验应用成员角色
func IsValidApplicationMemberRole(role string) bool {
	_, ok := validAppMemberRoles[role]
	return ok
}

// ApplicationMember 应用成员归属（R01 资源级隔离）：
// 非 admin 用户对应用的可见/可操作性以本表记录为准
type ApplicationMember struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0020：仅约束未删除记录（软删后允许重新添加）
	ApplicationID string         `gorm:"column:application_id;type:uuid;not null;uniqueIndex:idx_application_members_app_user,where:deleted_at IS NULL" json:"application_id"`
	UserID        string         `gorm:"column:user_id;type:uuid;not null;uniqueIndex:idx_application_members_app_user,where:deleted_at IS NULL" json:"user_id"`
	Role          string         `gorm:"size:20;not null" json:"role"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `gorm:"index" json:"-"`
}

func (m *ApplicationMember) BeforeCreate(tx *gorm.DB) error {
	if m.ID == "" {
		m.ID = NewUUID()
	}
	if !IsValidApplicationMemberRole(m.Role) {
		m.Role = AppMemberRoleMember
	}
	return nil
}
