package model

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	DeploymentStatusPending  = "pending"
	DeploymentStatusRunning  = "running"
	DeploymentStatusSuccess  = "success"
	DeploymentStatusFailed   = "failed"
	DeploymentStatusRollback = "rollback"
	// 审批流新增状态
	DeploymentStatusPendingApproval = "pending_approval"
	DeploymentStatusApproved        = "approved"
	DeploymentStatusRejected        = "rejected"
)

// IsTerminalDeploymentStatus 部署是否处于终态
func IsTerminalDeploymentStatus(status string) bool {
	switch status {
	case DeploymentStatusSuccess, DeploymentStatusFailed, DeploymentStatusRollback, DeploymentStatusRejected:
		return true
	default:
		return false
	}
}

type DeploymentRecord struct {
	ID                    string     `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID         string     `gorm:"column:application_id;type:uuid;not null;index" json:"application_id"`
	EnvironmentID         string     `gorm:"column:environment_id;type:uuid;not null;index" json:"environment_id"`
	ImageTag              string     `gorm:"column:image_tag;size:255;not null" json:"image_tag"`
	Status                string     `gorm:"size:50;not null;default:pending;index" json:"status"`
	Description           string     `gorm:"type:text" json:"description"`
	Operator              string     `gorm:"size:255;not null" json:"operator"`
	StartedAt             *time.Time `gorm:"column:started_at" json:"started_at"`
	FinishedAt            *time.Time `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds       *int       `gorm:"column:duration_seconds" json:"duration_seconds"`
	ArgoCDApplicationName string     `gorm:"column:argocd_application_name;size:255" json:"argocd_application_name"`
	RollbackFrom          *string    `gorm:"column:rollback_from;type:uuid" json:"rollback_from"`
	// 审批通过后执行部署所需的原始参数
	TargetRevision *string   `gorm:"column:target_revision;size:255" json:"target_revision"`
	Path           *string   `gorm:"column:path;size:255" json:"path"`
	CreatedAt      time.Time `gorm:"index:idx_deployments_created_at,sort:desc" json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`

	Application *Application `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
	Environment *Environment `gorm:"foreignKey:EnvironmentID" json:"environment,omitempty"`
}

// AppName 安全读取应用名：应用被软删除后 Preload 会被 GORM 过滤（Application 为 nil），
// 通知等异步路径必须经此方法取值，避免空指针 panic
func (d *DeploymentRecord) AppName() string {
	if d.Application != nil {
		return d.Application.Name
	}
	// 降级：ArgoCD 应用名格式为 {app}-{env}，回退展示
	if d.ArgoCDApplicationName != "" {
		return d.ArgoCDApplicationName
	}
	return d.ApplicationID
}

// EnvName 安全读取环境名：环境被删除后 Preload 会被 GORM 过滤（Environment 为 nil），
// 通知/outbox 等异步路径必须经此方法取值，避免空指针 panic
func (d *DeploymentRecord) EnvName() string {
	if d.Environment != nil {
		return d.Environment.Name
	}
	// 降级：ArgoCD 应用名格式为 {app}-{env}，回退展示
	if d.ArgoCDApplicationName != "" {
		if idx := strings.LastIndex(d.ArgoCDApplicationName, "-"); idx >= 0 {
			return d.ArgoCDApplicationName[idx+1:]
		}
	}
	return d.EnvironmentID
}

func (d *DeploymentRecord) BeforeCreate(tx *gorm.DB) error {
	if d.ID == "" {
		d.ID = NewUUID()
	}
	if d.Status == "" {
		d.Status = DeploymentStatusPending
	}
	return nil
}
