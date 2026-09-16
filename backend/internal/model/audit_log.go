package model

import (
	"time"

	"gorm.io/gorm"
)

// AuditLog 操作审计日志：由审计中间件在写操作完成后异步写入。
// 记录范围：部署/审批/环境/用户/角色/设置等六类写操作（含失败操作）。
// detail 为请求体摘要，敏感字段（密码/Token/kubeconfig/secret）一律打码
type AuditLog struct {
	ID            string    `gorm:"primaryKey;type:uuid" json:"id"`
	ActorID       *string   `gorm:"column:actor_id;type:uuid" json:"actor_id"`
	ActorUsername string    `gorm:"column:actor_username;size:255;not null" json:"actor_username"`
	ActorRole     string    `gorm:"column:actor_role;size:50" json:"actor_role"`
	Action        string    `gorm:"column:action;size:100;not null" json:"action"`
	ResourceType  string    `gorm:"column:resource_type;size:50;not null" json:"resource_type"`
	ResourceID    string    `gorm:"column:resource_id;size:255" json:"resource_id"`
	Detail        JSONValue `gorm:"column:detail;type:jsonb" json:"detail"`
	IP            string    `gorm:"column:ip;size:64" json:"ip"`
	RequestID     string    `gorm:"column:request_id;size:64" json:"request_id"`
	StatusCode    *int      `gorm:"column:status_code" json:"status_code"`
	CreatedAt     time.Time `json:"created_at"`
}

// TableName 与 migrations/0016 保持一致
func (AuditLog) TableName() string { return "audit_logs" }

func (a *AuditLog) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = NewUUID()
	}
	return nil
}
