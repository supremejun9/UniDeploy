package model

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

const (
	PipelineTemplateSceneSimpleHost   = "simple_host"
	PipelineTemplateSceneStandardK8s  = "standard_k8s"
	PipelineTemplateSceneProdApproval = "prod_approval"
	PipelineTemplateSceneCustom       = "custom"

	PipelineTemplateTargetAny    = "any"
	PipelineTemplateTargetHost   = "host"
	PipelineTemplateTargetGitOps = "gitops"
)

func IsValidPipelineTemplateScene(s string) bool {
	switch s {
	case PipelineTemplateSceneSimpleHost, PipelineTemplateSceneStandardK8s,
		PipelineTemplateSceneProdApproval, PipelineTemplateSceneCustom:
		return true
	}
	return false
}

func IsValidPipelineTemplateTargetEnvType(t string) bool {
	return t == PipelineTemplateTargetAny || t == PipelineTemplateTargetHost || t == PipelineTemplateTargetGitOps
}

var ErrPipelineTemplateNotFound = errors.New("pipeline template not found")

// PipelineTemplateNode 模板中的单个 DAG 节点定义（不含运行时 ID 与敏感凭证）
type PipelineTemplateNode struct {
	NodeName       string   `json:"node_name"`
	NodeType       string   `json:"node_type"`
	Config         JSONMap  `json:"config"`
	DependsOn      []string `json:"depends_on"`
	TimeoutSeconds *int     `json:"timeout_seconds,omitempty"`
	PositionX      *int     `json:"position_x,omitempty"`
	PositionY      *int     `json:"position_y,omitempty"`
}

// PipelineTemplate DAG 流水线场景模板：系统设置「部署资源 → 流水线模板」维护，
// 应用侧采用「快照复制」套用到 pipeline_nodes，并在 pipelines 记录 source_template_id/version 溯源。
type PipelineTemplate struct {
	ID            string                 `gorm:"primaryKey;type:uuid" json:"id"`
	Name          string                 `gorm:"uniqueIndex:idx_pipeline_templates_name,where:deleted_at IS NULL;size:128;not null" json:"name"`
	Scene         string                 `gorm:"size:32;not null;default:'custom'" json:"scene"`
	TargetEnvType string                 `gorm:"column:target_env_type;size:20;not null;default:'any'" json:"target_env_type"`
	Description   string                 `gorm:"size:500;not null;default:''" json:"description"`
	Nodes         []PipelineTemplateNode `gorm:"serializer:json;type:jsonb;not null;default:'[]'" json:"nodes"`
	Version       int                    `gorm:"not null;default:1" json:"version"`
	IsBuiltin     bool                   `gorm:"column:is_builtin;not null;default:false" json:"is_builtin"`
	IsActive      bool                   `gorm:"column:is_active;not null;default:true" json:"is_active"`
	CreatedBy     string                 `gorm:"column:created_by;size:255;not null;default:''" json:"created_by"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	DeletedAt     gorm.DeletedAt         `gorm:"index" json:"-"`
}

func (PipelineTemplate) TableName() string { return "pipeline_templates" }

func (t *PipelineTemplate) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = NewUUID()
	}
	if t.Version <= 0 {
		t.Version = 1
	}
	if t.Scene == "" {
		t.Scene = PipelineTemplateSceneCustom
	}
	if t.TargetEnvType == "" {
		t.TargetEnvType = PipelineTemplateTargetAny
	}
	if t.Nodes == nil {
		t.Nodes = []PipelineTemplateNode{}
	}
	return nil
}
