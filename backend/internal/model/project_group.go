package model

import (
	"time"

	"gorm.io/gorm"
)

// ProjectGroup 项目/业务组：用于微服务分组筛选与按组批量成员继承授权。
// applications.project_id 采用 ON DELETE SET NULL，删除项目组绝不级联删除应用。
type ProjectGroup struct {
	ID          string         `gorm:"primaryKey;type:uuid" json:"id"`
	Name        string         `gorm:"size:120;not null" json:"name"`
	Code        string         `gorm:"size:100;not null;default:''" json:"code,omitempty"`
	Description string         `gorm:"size:500;not null;default:''" json:"description,omitempty"`
	CreatedBy   string         `gorm:"column:created_by;size:255;not null;default:''" json:"created_by,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"-"`

	ApplicationCount int64 `gorm:"-" json:"application_count,omitempty"`
	MemberCount      int64 `gorm:"-" json:"member_count,omitempty"`
}

func (ProjectGroup) TableName() string { return "project_groups" }

func (p *ProjectGroup) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = NewUUID()
	}
	return nil
}

// ProjectGroupMember 项目组成员：组内成员自动继承该组下全部应用的同等角色，
// 有效角色取 max(应用直属角色, 项目组继承角色)。
type ProjectGroupMember struct {
	ID             string         `gorm:"primaryKey;type:uuid" json:"id"`
	ProjectGroupID string         `gorm:"column:project_group_id;type:uuid;not null" json:"project_group_id"`
	UserID         string         `gorm:"column:user_id;type:uuid;not null;index:idx_project_group_members_user" json:"user_id"`
	Role           string         `gorm:"size:20;not null;default:'member'" json:"role"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `gorm:"index" json:"-"`
}

func (ProjectGroupMember) TableName() string { return "project_group_members" }

func (m *ProjectGroupMember) BeforeCreate(tx *gorm.DB) error {
	if m.ID == "" {
		m.ID = NewUUID()
	}
	if !IsValidApplicationMemberRole(m.Role) {
		m.Role = AppMemberRoleMember
	}
	return nil
}

// MemberRoleRank 返回应用/项目组成员角色权重：owner(2) > member(1) > none(0)。
func MemberRoleRank(role string) int {
	switch role {
	case AppMemberRoleOwner:
		return 2
	case AppMemberRoleMember:
		return 1
	default:
		return 0
	}
}

// MaxMemberRole 返回两个应用/项目组成员角色中的较高权限角色。
func MaxMemberRole(a, b string) string {
	if MemberRoleRank(a) >= MemberRoleRank(b) {
		return a
	}
	return b
}

// ApplicationEnvVersion 应用在单个环境的版本与健康态摘要（供列表页「多环境版本矩阵」视图使用）。
type ApplicationEnvVersion struct {
	EnvironmentID    string     `json:"environment_id"`
	EnvironmentName  string     `json:"environment_name"`
	IsProduction     bool       `json:"is_production"`
	EnvType          string     `json:"env_type,omitempty"`
	SortOrder        int        `json:"sort_order"`
	Namespace        string     `json:"namespace,omitempty"`
	WorkloadName     string     `json:"workload_name,omitempty"`
	ImageTag         string     `json:"image_tag,omitempty"`
	ImageDigest      string     `json:"image_digest,omitempty"`
	DeploymentID     string     `json:"deployment_id,omitempty"`
	DeploymentStatus string     `json:"deployment_status,omitempty"`
	DeployedAt       *time.Time `json:"deployed_at,omitempty"`
	DesiredReplicas  *int32     `json:"desired_replicas,omitempty"`
	ReadyReplicas    *int32     `json:"ready_replicas,omitempty"`
	HPAManaged       bool       `json:"hpa_managed,omitempty"`
	IsSleeping       bool       `json:"is_sleeping,omitempty"`
	HealthStatus     string     `json:"health_status,omitempty"` // healthy | unhealthy | sleeping | unknown
	PromoteNextEnvID string     `json:"promote_next_env_id,omitempty"`
}
