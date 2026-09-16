package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
)

const (
	PipelineRunStatusPending = "pending"
	PipelineRunStatusRunning = "running"
	PipelineRunStatusSuccess = "success"
	PipelineRunStatusFailed  = "failed"
	PipelineRunStatusAborted = "aborted"
)

// ParamMap 以 JSONB 形式存放在 Postgres 中的字符串参数集合
type ParamMap map[string]string

func (p ParamMap) Value() (driver.Value, error) {
	if p == nil {
		return "{}", nil
	}
	buf, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (p *ParamMap) Scan(value any) error {
	if value == nil {
		*p = ParamMap{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为参数映射", value)
	}
	if len(bytes) == 0 {
		*p = ParamMap{}
		return nil
	}
	return json.Unmarshal(bytes, p)
}

type Pipeline struct {
	ID            string         `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID string         `gorm:"column:application_id;type:uuid;not null;uniqueIndex" json:"application_id"`
	JenkinsJob    string         `gorm:"column:jenkins_job_name;size:255;not null" json:"jenkins_job_name"`
	JenkinsParams ParamMap       `gorm:"column:jenkins_params;type:jsonb;default:'{}'" json:"jenkins_params"`
	AutoTrigger   bool           `gorm:"column:auto_trigger;default:false" json:"auto_trigger"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `gorm:"index" json:"-"`

	Application *Application `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
}

func (p *Pipeline) BeforeCreate(tx *gorm.DB) error {
	if p.ID == "" {
		p.ID = NewUUID()
	}
	if p.JenkinsParams == nil {
		p.JenkinsParams = ParamMap{}
	}
	return nil
}

type PipelineRun struct {
	ID              string     `gorm:"primaryKey;type:uuid" json:"id"`
	PipelineID      string     `gorm:"column:pipeline_id;type:uuid;not null;index" json:"pipeline_id"`
	JenkinsBuildID  int        `gorm:"column:jenkins_build_id;default:0" json:"jenkins_build_id"`
	Status          string     `gorm:"size:50;not null;default:pending;index" json:"status"`
	TriggeredBy     string     `gorm:"column:triggered_by;size:255" json:"triggered_by"`
	Parameters      ParamMap   `gorm:"column:parameters;type:jsonb" json:"parameters"`
	StartedAt       *time.Time `gorm:"column:started_at" json:"started_at"`
	FinishedAt      *time.Time `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds *int       `gorm:"column:duration_seconds" json:"duration_seconds"`
	LogSnapshot     *string    `gorm:"column:log_snapshot;type:text" json:"-"`
	// 构建创建时间：构建列表按时间倒序，索引对齐 migrations/0019
	CreatedAt time.Time `gorm:"index:idx_pipeline_runs_created_at,sort:desc" json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Pipeline *Pipeline `gorm:"foreignKey:PipelineID" json:"pipeline,omitempty"`
}

func (r *PipelineRun) BeforeCreate(tx *gorm.DB) error {
	if r.ID == "" {
		r.ID = NewUUID()
	}
	if r.Status == "" {
		r.Status = PipelineRunStatusPending
	}
	return nil
}
