package model

import (
	"time"

	"gorm.io/gorm"
)

// Outbox 通知状态
const (
	OutboxStatusPending = "pending"
	OutboxStatusSending = "sending"
	OutboxStatusSent    = "sent"
	OutboxStatusFailed  = "failed"
)

// Outbox 通知主题
const (
	OutboxTopicApprovalRequest  = "approval_request"
	OutboxTopicApprovalResult   = "approval_result"
	OutboxTopicDeploymentStatus = "deployment_status"
	// OutboxTopicPipelineApprovalRequest DAG 流水线审批节点申请通知:
	// 无部署记录,deployment_id 字段承载流水线 run ID(聚合 ID 语义)
	OutboxTopicPipelineApprovalRequest = "pipeline_approval_request"
	// OutboxTopicDriftBypass 漂移旁路写入归因通知:无部署记录,
	// deployment_id 承载聚合键 "drift:<环境名>:<ArgoCD应用名>",payload 携带签名与写入者明细
	OutboxTopicDriftBypass = "drift_bypass"
	// OutboxTopicPostDeployWatch 发版变绿后 5 分钟稳定观察窗异常重启/OOM 告警（聚合键 "post_watch:<deployment_id>"）
	OutboxTopicPostDeployWatch = "post_deploy_watch"
	// OutboxTopicCredentialExpiry 基础设施凭证到期预警
	OutboxTopicCredentialExpiry = "credential_expiry"
)

// NotificationOutbox 通知发件箱：先落库后派发，保证审批类通知在进程重启/下游抖动下不丢。
// 派发由 OutboxDispatcher 后台完成，超过最大重试次数标记 failed（保留记录供排查）。
type NotificationOutbox struct {
	ID            string         `gorm:"primaryKey;type:uuid" json:"id"`
	Topic         string         `gorm:"size:50;not null;index" json:"topic"`
	DeploymentID  string         `gorm:"column:deployment_id;size:255;not null" json:"deployment_id"`
	Payload       JSONValue      `gorm:"column:payload;type:jsonb" json:"payload"`
	Status        string         `gorm:"size:20;not null;default:pending;index" json:"status"`
	Attempts      int            `gorm:"not null;default:0" json:"attempts"`
	LastError     string         `gorm:"column:last_error;type:text" json:"last_error,omitempty"`
	NextAttemptAt time.Time      `gorm:"column:next_attempt_at;not null" json:"next_attempt_at"`
	SentAt        *time.Time     `gorm:"column:sent_at" json:"sent_at,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `gorm:"index" json:"-"`
}

// TableName 固定物理表名与 migrations/0013 一致：
// GORM 默认复数命名会生成 notification_outboxes，生产环境按 SQL 迁移建表（单数）时查询直接报表不存在
func (NotificationOutbox) TableName() string { return "notification_outbox" }

func (o *NotificationOutbox) BeforeCreate(tx *gorm.DB) error {
	if o.ID == "" {
		o.ID = NewUUID()
	}
	if o.Status == "" {
		o.Status = OutboxStatusPending
	}
	if o.NextAttemptAt.IsZero() {
		o.NextAttemptAt = time.Now()
	}
	return nil
}
