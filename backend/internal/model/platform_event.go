package model

import (
	"time"

	"gorm.io/gorm"
)

// 平台事件主题（R27 事件总线首批 topic）
const (
	TopicDeploymentCreated    = "deployment.created"
	TopicDeploymentStarted    = "deployment.started"
	TopicDeploymentSucceeded  = "deployment.succeeded"
	TopicDeploymentFailed     = "deployment.failed"
	TopicDeploymentRolledBack = "deployment.rolled_back"
	// TopicDeploymentSynced 手动同步（重发 ArgoCD sync）：同一记录的 created 事件
	// 已存在（受理时发布），PublishDeploymentOnce 会按 (topic, aggregate) 去重——
	// 多副本非 leader 副本发起的手动同步必须用独立主题才能唤醒 leader 轮询
	TopicDeploymentSynced  = "deployment.synced"
	TopicApprovalRequested = "approval.requested"
	TopicApprovalApproved  = "approval.approved"
	TopicApprovalRejected  = "approval.rejected"
	TopicApprovalExpired   = "approval.expired"
	// TopicApprovalStepRequested 多级审批（R22）：每步开始通知该步审批人
	TopicApprovalStepRequested = "approval.step_requested"
	TopicPipelineSucceeded     = "pipeline.succeeded"
	TopicPipelineFailed        = "pipeline.failed"
	TopicPipelineAborted       = "pipeline.aborted"
	// DAG 节点级实时事件：前端画布节点颜色刷新与节点日志流增量追加。
	// 高频低价值日志事件不落 platform_events（直接 SSE），状态事件落库供离线补偿
	TopicPipelineNodeStatus = "pipeline.node_status"
	TopicPipelineNodeLog    = "pipeline.node_log"
	// TopicTakeoverGraduated 接管应用毕业（归属转移）：部署成功自动/手动确认触发
	TopicTakeoverGraduated = "takeover.graduated"
	// TopicTakeoverGraduationBlocked 自动毕业受阻：部署成功后毕业前置校验/回查失败，
	// 每条部署记录至多一条（后台补偿重试不重复发），毕业成功后以 graduated 事件收敛
	TopicTakeoverGraduationBlocked = "takeover.graduation_blocked"
	// 组合发版单生命周期事件（与 SSEHub 白名单 release_train. 对齐，供列表/详情实时刷新）
	TopicReleaseTrainCreated = "release_train.created"
	TopicReleaseTrainUpdated = "release_train.updated"
	TopicReleaseTrainDeleted = "release_train.deleted"
)

// 事件聚合类型
const (
	AggregateDeployment   = "deployment"
	AggregateApproval     = "approval"
	AggregatePipeline     = "pipeline"
	AggregateTakeover     = "takeover"
	AggregateReleaseTrain = "release_train"
)

// 平台事件分发状态（与通知 outbox 状态语义一致）
const (
	EventStatusPending = "pending"
	EventStatusSending = "sending"
	EventStatusSent    = "sent"
	EventStatusFailed  = "failed"
)

// PlatformEvent 平台事件：业务事务内落库，后台分发循环投递给订阅者。
// 仅作为事件总线载体，payload 不含任何密钥字段。
type PlatformEvent struct {
	ID            string     `gorm:"primaryKey;type:uuid" json:"id"`
	Topic         string     `gorm:"size:100;not null;index" json:"topic"`
	AggregateType string     `gorm:"column:aggregate_type;size:50;not null" json:"aggregate_type"`
	AggregateID   string     `gorm:"column:aggregate_id;type:uuid;not null" json:"aggregate_id"`
	Payload       JSONValue  `gorm:"column:payload;type:jsonb" json:"payload"`
	Status        string     `gorm:"size:20;not null;default:pending;index" json:"status"`
	Attempts      int        `gorm:"not null;default:0" json:"attempts"`
	LastError     string     `gorm:"column:last_error;type:text" json:"last_error,omitempty"`
	NextAttemptAt time.Time  `gorm:"column:next_attempt_at;not null" json:"next_attempt_at"`
	DispatchedAt  *time.Time `gorm:"column:dispatched_at" json:"dispatched_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// TableName 固定物理表名与 migrations/0023 一致
func (PlatformEvent) TableName() string { return "platform_events" }

func (e *PlatformEvent) BeforeCreate(tx *gorm.DB) error {
	if e.ID == "" {
		e.ID = NewUUID()
	}
	if e.Status == "" {
		e.Status = EventStatusPending
	}
	if e.NextAttemptAt.IsZero() {
		e.NextAttemptAt = time.Now()
	}
	return nil
}
