package model

import (
	"time"

	"gorm.io/gorm"
)

const (
	ReleaseTrainStatusDraft      = "draft"
	ReleaseTrainStatusBuilding   = "building"
	ReleaseTrainStatusRunning    = "running"
	ReleaseTrainStatusPaused     = "paused"
	ReleaseTrainStatusSuccess    = "success"
	ReleaseTrainStatusFailed     = "failed"
	ReleaseTrainStatusRolledBack = "rolled_back"

	ReleaseTrainItemSourceImage = "image"
	ReleaseTrainItemSourceBuild = "build"

	ReleaseTrainItemStatusPending    = "pending"
	ReleaseTrainItemStatusBuilding   = "building"
	ReleaseTrainItemStatusDeploying  = "deploying"
	ReleaseTrainItemStatusSuccess    = "success"
	ReleaseTrainItemStatusFailed     = "failed"
	ReleaseTrainItemStatusSkipped    = "skipped"
	ReleaseTrainItemStatusRolledBack = "rolled_back"
)

// ReleaseTrain 多服务组合发版单（按 wave_order 分批编排多应用有序发布与联动回滚）。
type ReleaseTrain struct {
	ID            string             `gorm:"primaryKey;type:uuid" json:"id"`
	Name          string             `gorm:"size:200;not null" json:"name"`
	Description   string             `gorm:"type:text;not null;default:''" json:"description"`
	EnvironmentID string             `gorm:"column:environment_id;type:uuid;not null;index:idx_release_trains_env_id" json:"environment_id"`
	Status        string             `gorm:"size:32;not null;default:'draft';index:idx_release_trains_status" json:"status"`
	CurrentWave   int                `gorm:"column:current_wave;not null;default:0" json:"current_wave"`
	AutoAdvance   bool               `gorm:"column:auto_advance;not null;default:false" json:"auto_advance"`
	CreatedBy     string             `gorm:"column:created_by;size:255;not null;default:''" json:"created_by"`
	StartedAt     *time.Time         `gorm:"column:started_at" json:"started_at,omitempty"`
	FinishedAt    *time.Time         `gorm:"column:finished_at" json:"finished_at,omitempty"`
	CreatedAt     time.Time          `json:"created_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
	DeletedAt     gorm.DeletedAt     `gorm:"index:idx_release_trains_deleted_at" json:"-"`
	Environment   *Environment       `gorm:"foreignKey:EnvironmentID" json:"environment,omitempty"`
	Items         []ReleaseTrainItem `gorm:"foreignKey:TrainID" json:"items,omitempty"`
}

func (ReleaseTrain) TableName() string { return "release_trains" }

func (t *ReleaseTrain) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = NewUUID()
	}
	if t.Status == "" {
		t.Status = ReleaseTrainStatusDraft
	}
	return nil
}

// ReleaseTrainItem 多服务组合发版单内的单条应用发布项。
type ReleaseTrainItem struct {
	ID                   string            `gorm:"primaryKey;type:uuid" json:"id"`
	TrainID              string            `gorm:"column:train_id;type:uuid;not null;index:idx_release_train_items_train_id" json:"train_id"`
	ApplicationID        string            `gorm:"column:application_id;type:uuid;not null;index:idx_release_train_items_app_id" json:"application_id"`
	SourceType           string            `gorm:"column:source_type;size:32;not null;default:'image'" json:"source_type"`
	GitRef               string            `gorm:"column:git_ref;size:255;not null;default:''" json:"git_ref,omitempty"`
	ImageTag             string            `gorm:"column:image_tag;size:255;not null;default:''" json:"image_tag"`
	BuiltImageRef        string            `gorm:"column:built_image_ref;size:500;not null;default:''" json:"built_image_ref,omitempty"`
	PipelineID           *string           `gorm:"column:pipeline_id;type:uuid" json:"pipeline_id,omitempty"`
	PipelineRunID        *string           `gorm:"column:pipeline_run_id;type:uuid;index:idx_release_train_items_pipeline_run_id" json:"pipeline_run_id,omitempty"`
	WaveOrder            int               `gorm:"column:wave_order;not null;default:1" json:"wave_order"`
	DeploymentID         *string           `gorm:"column:deployment_id;type:uuid" json:"deployment_id,omitempty"`
	PreviousDeploymentID *string           `gorm:"column:previous_deployment_id;type:uuid" json:"previous_deployment_id,omitempty"`
	Status               string            `gorm:"size:32;not null;default:'pending'" json:"status"`
	ErrorMessage         string            `gorm:"column:error_message;type:text;not null;default:''" json:"error_message,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
	Application          *Application      `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
	Deployment           *DeploymentRecord `gorm:"foreignKey:DeploymentID" json:"deployment,omitempty"`
	PipelineRun          *PipelineRun      `gorm:"foreignKey:PipelineRunID" json:"pipeline_run,omitempty"`
}

func (ReleaseTrainItem) TableName() string { return "release_train_items" }

func (i *ReleaseTrainItem) BeforeCreate(tx *gorm.DB) error {
	if i.ID == "" {
		i.ID = NewUUID()
	}
	if i.SourceType == "" {
		i.SourceType = ReleaseTrainItemSourceImage
	}
	if i.WaveOrder <= 0 {
		i.WaveOrder = 1
	}
	if i.Status == "" {
		i.Status = ReleaseTrainItemStatusPending
	}
	return nil
}
