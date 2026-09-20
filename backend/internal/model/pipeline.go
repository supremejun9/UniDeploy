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

// 失败原因来源：jenkins=上游原文提取；platform=平台推断（证据不足时不冒充上游原文）
const (
	SourceJenkins  = "jenkins"
	SourcePlatform = "platform"
)

// FailureDetail 构建失败诊断：终态落库后随记录持久化，
// 刷新页面、平台重启或 Jenkins 离线后仍可回看当时原因
type FailureDetail struct {
	Stage          string    `json:"stage"`                     // 失败阶段（如“提交构建请求，尚未获得构建号”）
	Category       string    `json:"category"`                  // params/auth/forbidden/not_found/server/network/timeout 等
	Summary        string    `json:"summary"`                   // 简短原因（脱敏后）
	Evidence       string    `json:"evidence,omitempty"`        // 错误证据摘要（脱敏后，≤8KB）
	Suggestion     string    `json:"suggestion,omitempty"`      // 处理建议
	UpstreamStatus int       `json:"upstream_status,omitempty"` // 上游 HTTP 状态码
	Method         string    `json:"method,omitempty"`          // 请求方法
	Path           string    `json:"path,omitempty"`            // 请求路径
	RequestID      string    `json:"request_id,omitempty"`      // 触发请求的追踪 ID
	Source         string    `json:"source"`                    // jenkins / platform
	Truncated      bool      `json:"truncated,omitempty"`       // 证据正文是否被截断
	OccurredAt     time.Time `json:"occurred_at"`               // 失败发生时间
}

func (f FailureDetail) Value() (driver.Value, error) {
	buf, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (f *FailureDetail) Scan(value any) error {
	if value == nil {
		*f = FailureDetail{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为失败详情", value)
	}
	if len(bytes) == 0 {
		*f = FailureDetail{}
		return nil
	}
	return json.Unmarshal(bytes, f)
}

// FormatLines 将诊断信息格式化为日志行：无对应字段时不输出空行；
// 平台推断的摘要标注 [推断原因]，与 Jenkins 原文（[Jenkins 原因]）区分
func (f *FailureDetail) FormatLines(runID string, jobName string) []string {
	lines := []string{}
	appendLine := func(prefix, value string) {
		if value != "" {
			lines = append(lines, prefix+" "+value)
		}
	}
	appendLine("[失败原因]", f.Summary)
	appendLine("[失败阶段]", f.Stage)
	appendLine("[任务名称]", jobName)
	switch f.Source {
	case SourceJenkins:
		appendLine("[原因来源]", "Jenkins 原文")
	default:
		appendLine("[原因来源]", "平台推断")
	}
	if f.Method != "" && f.Path != "" {
		appendLine("[请求信息]", f.Method+" "+f.Path)
	}
	if f.UpstreamStatus > 0 {
		appendLine("[返回状态]", fmt.Sprintf("HTTP %d", f.UpstreamStatus))
	}
	switch {
	case f.Source == SourceJenkins:
		appendLine("[Jenkins 原因]", f.Evidence)
	case f.Evidence != "":
		appendLine("[推断原因]", f.Evidence)
	}
	appendLine("[处理建议]", f.Suggestion)
	if f.Truncated {
		appendLine("[证据截断]", "错误正文超过上限，仅保留摘要")
	}
	trace := ""
	if f.RequestID != "" {
		trace = "request_id=" + f.RequestID
	}
	if runID != "" {
		if trace != "" {
			trace += " "
		}
		trace += "run_id=" + runID
	}
	appendLine("[追踪编号]", trace)
	return lines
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
	// FailureDetail 失败诊断（触发失败/轮询超时等无日志场景的原因回看）
	FailureDetail *FailureDetail `gorm:"column:failure_detail;type:jsonb" json:"failure_detail,omitempty"`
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
