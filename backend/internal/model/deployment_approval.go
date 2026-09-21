package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// 审批单状态
const (
	ApprovalStatusPending  = "pending"
	ApprovalStatusApproved = "approved"
	ApprovalStatusRejected = "rejected"
	ApprovalStatusExpired  = "expired"
)

// StringList 以 JSONB 形式存储的字符串列表（审批人列表等）
type StringList []string

func (s StringList) Value() (driver.Value, error) {
	if s == nil {
		return "[]", nil
	}
	buf, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (s *StringList) Scan(value any) error {
	if value == nil {
		*s = StringList{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为字符串列表", value)
	}
	if len(bytes) == 0 {
		*s = StringList{}
		return nil
	}
	return json.Unmarshal(bytes, s)
}

// Contains 判断列表是否包含指定用户名
func (s StringList) Contains(name string) bool {
	for _, item := range s {
		if item == name {
			return true
		}
	}
	return false
}

// DeploymentApproval 生产部署审批单；deployment_id 唯一（一次部署一张审批单）
type DeploymentApproval struct {
	ID           string         `gorm:"primaryKey;type:uuid" json:"id"`
	DeploymentID string         `gorm:"column:deployment_id;type:uuid;not null;uniqueIndex" json:"deployment_id"`
	Status       string         `gorm:"size:50;default:pending;index" json:"status"`
	Approvers    StringList     `gorm:"column:approvers;type:jsonb;not null" json:"approvers"`
	ApprovedBy   *string        `gorm:"column:approved_by;size:255" json:"approved_by"`
	RejectedBy   *string        `gorm:"column:rejected_by;size:255" json:"rejected_by"`
	Comment      *string        `gorm:"column:comment;type:text" json:"comment"`
	ExpiresAt    time.Time      `gorm:"column:expires_at;not null" json:"expires_at"`
	// CurrentStep 多级审批当前步骤序号（1-based，R22）；NULL/0=单级路径
	CurrentStep *int      `gorm:"column:current_step" json:"current_step,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"-"`

	Deployment DeploymentRecord `gorm:"foreignKey:DeploymentID" json:"deployment,omitempty"`
}

func (a *DeploymentApproval) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = NewUUID()
	}
	if a.Status == "" {
		a.Status = ApprovalStatusPending
	}
	return nil
}
