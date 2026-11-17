package model

import (
	"time"

	"gorm.io/gorm"
)

// AuditOutbox 审计发件箱：审计事件先落库后投递（生产就绪第 15 项）。
// 行 ID 与目标 audit_logs 主键相同，投递幂等（重复投递被 ON CONFLICT 吸收）；
// dedupe_key 由调用方给出（请求 ID 或业务幂等键），重放入队不产生重复事件。
type AuditOutbox struct {
	ID            string     `gorm:"primaryKey;type:uuid" json:"id"`
	DedupeKey     string     `gorm:"column:dedupe_key;size:200;not null;uniqueIndex:uk_audit_outbox_dedupe_key" json:"dedupe_key"`
	Payload       JSONValue  `gorm:"column:payload;type:jsonb;not null" json:"payload"`
	Status        string     `gorm:"size:20;not null;default:pending;index" json:"status"`
	Attempts      int        `gorm:"not null;default:0" json:"attempts"`
	LastError     string     `gorm:"column:last_error;type:text" json:"last_error,omitempty"`
	NextAttemptAt time.Time  `gorm:"column:next_attempt_at;not null" json:"next_attempt_at"`
	SentAt        *time.Time `gorm:"column:sent_at" json:"sent_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// TableName 与 migrations/0055 一致
func (AuditOutbox) TableName() string { return "audit_outbox" }

func (o *AuditOutbox) BeforeCreate(tx *gorm.DB) error {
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
