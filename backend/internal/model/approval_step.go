package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// 审批步骤状态与模式（R22）
const (
	StepStatusPending  = "pending"
	StepStatusApproved = "approved"
	StepStatusRejected = "rejected"
	StepStatusExpired  = "expired"
	StepStatusSkipped  = "skipped"

	StepModeAny = "any"
	StepModeAll = "all"
)

// IsValidStepMode 校验步骤模式
func IsValidStepMode(mode string) bool {
	return mode == StepModeAny || mode == StepModeAll
}

// ApprovalStep 审批链步骤：审批创建时按环境配置展开物化；
// approved_by_list 仅 all 模式累积已通过成员（any 模式一人通过即整步完成）
type ApprovalStep struct {
	ID              string     `gorm:"primaryKey;type:uuid" json:"id"`
	ApprovalID      string     `gorm:"column:approval_id;type:uuid;not null;index:idx_approval_steps_approval" json:"approval_id"`
	StepOrder       int        `gorm:"column:step_order;not null" json:"step_order"`
	ApproverUserIDs StringList `gorm:"column:approver_user_ids;type:jsonb" json:"approver_user_ids"`
	ApproverRoles   StringList `gorm:"column:approver_roles;type:jsonb" json:"approver_roles"`
	Mode            string     `gorm:"size:10;not null;default:any" json:"mode"`
	Status          string     `gorm:"size:20;not null;default:pending" json:"status"`
	ApprovedByList  StringList `gorm:"column:approved_by_list;type:jsonb" json:"approved_by_list"`
	DecidedBy       *string    `gorm:"column:decided_by;size:255" json:"decided_by"`
	DecidedAt       *time.Time `gorm:"column:decided_at" json:"decided_at"`
	Comment         *string    `gorm:"column:comment;type:text" json:"comment"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// TableName 固定物理表名与 migrations/0025 一致
func (ApprovalStep) TableName() string { return "approval_steps" }

func (s *ApprovalStep) BeforeCreate(tx *gorm.DB) error {
	if s.ID == "" {
		s.ID = NewUUID()
	}
	if s.Status == "" {
		s.Status = StepStatusPending
	}
	if s.Mode == "" {
		s.Mode = StepModeAny
	}
	return nil
}

// ApprovalStepConfig 环境审批链配置项（environments.approval_steps_config 数组元素）
type ApprovalStepConfig struct {
	Order   int      `json:"order"`
	Roles   []string `json:"roles,omitempty"`
	UserIDs []string `json:"userIds,omitempty"`
	// Mode any（一人通过即进下一步）| all（全员通过才进下一步）
	Mode string `json:"mode"`
}

// ApprovalStepConfigList JSONB 存储的配置数组
type ApprovalStepConfigList []ApprovalStepConfig

func (l ApprovalStepConfigList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	buf, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (l *ApprovalStepConfigList) Scan(value any) error {
	if value == nil {
		*l = nil
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为审批链配置", value)
	}
	if len(bytes) == 0 {
		*l = nil
		return nil
	}
	return json.Unmarshal(bytes, l)
}

// Validate 校验配置：order 正序非零、mode 合法、每步至少一个审批主体、不允许重复 order
func (l ApprovalStepConfigList) Validate() error {
	if len(l) == 0 {
		return nil
	}
	seen := map[int]struct{}{}
	for i, step := range l {
		if step.Order <= 0 {
			return fmt.Errorf("第 %d 步的 order 必须为正整数", i+1)
		}
		if _, dup := seen[step.Order]; dup {
			return fmt.Errorf("步骤 order %d 重复", step.Order)
		}
		seen[step.Order] = struct{}{}
		if !IsValidStepMode(step.Mode) {
			return fmt.Errorf("第 %d 步的 mode 只能为 any 或 all", i+1)
		}
		if len(step.Roles) == 0 && len(step.UserIDs) == 0 {
			return fmt.Errorf("第 %d 步至少配置一个审批人或角色", i+1)
		}
	}
	return nil
}
