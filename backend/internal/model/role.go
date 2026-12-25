package model

import (
	"time"

	"gorm.io/gorm"
)

// 权限标识（<模块>:<动作>）
const (
	PermApplicationsView    = "applications:view"
	PermApplicationsCreate  = "applications:create"
	PermApplicationsEdit    = "applications:edit"
	PermApplicationsDelete  = "applications:delete"
	PermEnvironmentsView    = "environments:view"
	PermEnvironmentsManage  = "environments:manage"
	PermDeploymentsView     = "deployments:view"
	PermDeploymentsCreate   = "deployments:create"
	PermDeploymentsRollback = "deployments:rollback"
	PermApprovalsView       = "approvals:view"
	PermApprovalsApprove    = "approvals:approve"
	PermApprovalsReject     = "approvals:reject"
	PermPipelinesView       = "pipelines:view"
	PermPipelinesTrigger    = "pipelines:trigger"
	PermPipelinesConfigure  = "pipelines:configure"
	PermUsersView           = "users:view"
	PermUsersManage         = "users:manage"
	PermSettingsView        = "settings:view"
	PermSettingsManage      = "settings:manage"
	PermArtifactsView       = "artifacts:view"
	PermArtifactsUpload     = "artifacts:upload"
	PermArtifactsDelete     = "artifacts:delete"
	PermPodsLogs            = "pods:logs"
	PermPodsExec            = "pods:exec"
)

// AllPermissions 全部权限标识（权限矩阵展示顺序）
var AllPermissions = []string{
	PermApplicationsView, PermApplicationsCreate, PermApplicationsEdit, PermApplicationsDelete,
	PermEnvironmentsView, PermEnvironmentsManage,
	PermDeploymentsView, PermDeploymentsCreate, PermDeploymentsRollback,
	PermApprovalsView, PermApprovalsApprove, PermApprovalsReject,
	PermPipelinesView, PermPipelinesTrigger, PermPipelinesConfigure,
	PermUsersView, PermUsersManage,
	PermSettingsView, PermSettingsManage,
	PermArtifactsView, PermArtifactsUpload, PermArtifactsDelete,
	PermPodsLogs, PermPodsExec,
}

// IsValidPermission 校验权限标识
func IsValidPermission(perm string) bool {
	for _, p := range AllPermissions {
		if p == perm {
			return true
		}
	}
	return false
}

// 内置角色名（与 users.role 的三值兼容）
// admin 拥有全部权限；ops 覆盖除用户/设置管理外的全部；developer 为只读 + 基础操作
var builtinRolePermissions = map[string][]string{
	RoleAdmin: AllPermissions,
	RoleOps: {
		PermApplicationsView, PermApplicationsCreate, PermApplicationsEdit, PermApplicationsDelete,
		PermEnvironmentsView, PermEnvironmentsManage,
		PermDeploymentsView, PermDeploymentsCreate, PermDeploymentsRollback,
		PermApprovalsView, PermApprovalsApprove, PermApprovalsReject,
		PermPipelinesView, PermPipelinesTrigger, PermPipelinesConfigure,
		PermUsersView,
		PermSettingsView,
		PermArtifactsView, PermArtifactsUpload, PermArtifactsDelete,
		PermPodsLogs, PermPodsExec,
	},
	RoleDeveloper: {
		PermApplicationsView, PermApplicationsCreate, PermApplicationsEdit,
		PermEnvironmentsView,
		PermDeploymentsView, PermDeploymentsCreate, PermDeploymentsRollback,
		PermApprovalsView,
		PermPipelinesView, PermPipelinesTrigger,
		PermArtifactsView,
	},
	RoleQA: {
		PermApplicationsView,
		PermEnvironmentsView,
		PermDeploymentsView, PermDeploymentsCreate, PermDeploymentsRollback,
		PermApprovalsView,
		PermPipelinesView, PermPipelinesTrigger,
		PermArtifactsView,
		PermPodsLogs,
	},
}

// BuiltinPermissions 返回内置角色（users.role 三值）的权限集合
func BuiltinPermissions(role string) []string {
	if perms, ok := builtinRolePermissions[role]; ok {
		return perms
	}
	// 5.4 fail-closed：未知角色（数据旁路/篡改产物）返回空权限集并拒绝，
	// 不回退 developer 全套权限；合法主角色恒为内置四角色之一
	return nil
}

// Role 角色（is_system 的内置角色不可修改/删除）
type Role struct {
	ID          string         `gorm:"primaryKey;type:uuid" json:"id"`
	Name        string         `gorm:"uniqueIndex:idx_roles_name_active,where:deleted_at IS NULL;size:100;not null" json:"name"`
	Description string         `gorm:"size:500" json:"description"`
	Permissions StringList     `gorm:"column:permissions;type:jsonb;not null" json:"permissions"`
	IsSystem    bool           `gorm:"column:is_system;not null;default:false" json:"is_system"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"-"`
}

func (r *Role) BeforeCreate(tx *gorm.DB) error {
	if r.ID == "" {
		r.ID = NewUUID()
	}
	return nil
}

// UserRole 用户-角色关联（多角色）
type UserRole struct {
	UserID    string    `gorm:"column:user_id;type:uuid;primaryKey" json:"user_id"`
	RoleID    string    `gorm:"column:role_id;type:uuid;primaryKey" json:"role_id"`
	CreatedAt time.Time `json:"created_at"`

	Role *Role `gorm:"foreignKey:RoleID" json:"role,omitempty"`
}
