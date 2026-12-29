package model

import (
	"database/sql/driver"
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

// MaxTakeoverRetry 单个接管任务最大重试次数（防无限重试）
const MaxTakeoverRetry = 3

const (
	TakeoverSyncPending = "pending"
	TakeoverSyncRunning = "syncing"
	TakeoverSyncDone    = "synced"
	TakeoverSyncFailed  = "failed"
	TakeoverSyncUnknown = "unknown"
)

const (
	TakeoverArgoDeleteSent         = "sent"
	TakeoverArgoDeleteAcknowledged = "acknowledged"
	TakeoverArgoDeleteVerified     = "verified_absent"
	AuditTakeoverConfirmCleanup    = "takeover.confirm_argo_absence"
)

// TakeoverTaskOptions 接管任务选项
type TakeoverTaskOptions struct {
	AutoSync      bool   `json:"auto_sync"`
	CreateMR      bool   `json:"create_mr"`
	CommitMessage string `json:"commit_message"`
	// Overwrite 模板文件已存在且内容不同时允许覆盖
	Overwrite bool `json:"overwrite"`
	// AllowPlaintextSensitiveEnv 仅非生产环境允许管理员显式放行明文敏感环境变量护栏（生产环境强制拒绝）
	AllowPlaintextSensitiveEnv bool              `json:"allow_plaintext_sensitive_env,omitempty"`
	TargetContainers           map[string]string `json:"target_containers,omitempty"`
	IncludeServices            *bool             `json:"include_services,omitempty"`
	IncludeIngresses           *bool             `json:"include_ingresses,omitempty"`
}

// Value 实现 driver.Valuer（JSONB 存储）
func (o TakeoverTaskOptions) Value() (driver.Value, error) {
	buf, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

// Scan 实现 sql.Scanner
func (o *TakeoverTaskOptions) Scan(value any) error {
	if value == nil {
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		if s, isStr := value.(string); isStr {
			bytes = []byte(s)
		} else {
			return gorm.ErrInvalidData
		}
	}
	return json.Unmarshal(bytes, o)
}

// TakeoverTask 接管任务头表（一次批量接管一条）
type TakeoverTask struct {
	ID        string `gorm:"primaryKey;type:uuid" json:"id"`
	EnvID     string `gorm:"column:env_id;type:uuid;not null" json:"env_id"`
	Status    string `gorm:"size:50;not null;default:pending" json:"status"`
	Total     int    `gorm:"not null;default:0" json:"total"`
	Completed int    `gorm:"not null;default:0" json:"completed"`
	Failed    int    `gorm:"not null;default:0" json:"failed"`
	// RetryCount 已重试次数（上限 MaxTakeoverRetry，防无限重试）
	RetryCount int                 `gorm:"column:retry_count;not null;default:0" json:"retry_count"`
	Options    TakeoverTaskOptions `gorm:"column:options;type:jsonb" json:"options"`
	CreatedBy  string              `gorm:"column:created_by;size:255" json:"created_by"`

	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	RollbackUntil *time.Time `json:"-"`
	// Aggregated on read; it is not another persisted task state machine.
	SyncStatus string `gorm:"-" json:"sync_status,omitempty"`
}

type TakeoverCleanupTarget struct {
	Binding      TakeoverBinding   `json:"binding"`
	ArgoURL      string            `json:"argo_url"`
	ArgoUID      string            `json:"argo_uid"`
	FileVersions map[string]string `json:"file_versions"`
}

// TakeoverItem 接管任务明细（一个 Deployment 一条）
type TakeoverItem struct {
	ApplicationID              string  `gorm:"column:application_id;type:uuid;serializer:nullableuuid" json:"application_id"`
	RegistrationError          string  `gorm:"type:text" json:"registration_error"`
	RegistrationReviewRequired bool    `gorm:"not null;default:false" json:"registration_review_required,omitempty"`
	ID                         string  `gorm:"primaryKey;type:uuid" json:"id"`
	TaskID                     string  `gorm:"column:task_id;type:uuid;not null;index:idx_takeover_items_task" json:"task_id"`
	AppName                    string  `gorm:"column:app_name;size:255;not null" json:"app_name"`
	Namespace                  string  `gorm:"column:namespace;size:255;not null" json:"namespace"`
	Template                   string  `gorm:"column:template;size:100" json:"template"`
	Confidence                 float64 `gorm:"column:confidence" json:"confidence"`
	Status                     string  `gorm:"size:50;not null;default:pending" json:"status"`
	RenderConsistent           *bool   `gorm:"column:render_consistent" json:"render_consistent"`
	Severity                   string  `gorm:"column:severity;size:50" json:"severity"`
	Diff                       string  `gorm:"column:diff;type:text" json:"diff"`
	Error                      string  `gorm:"column:error;type:text" json:"error"`
	ArgoCDAppName              string  `gorm:"column:argocd_app_name;size:255" json:"argocd_app_name"`
	GitCommitSHA               string  `gorm:"column:git_commit_sha;size:100" json:"git_commit_sha"`
	// SyncStatus tracks the explicit post-takeover sync. Empty is a legacy row.
	SyncStatus string     `gorm:"column:sync_status;size:24;not null;default:''" json:"sync_status"`
	SyncError  string     `gorm:"column:sync_error;type:text" json:"sync_error"`
	SyncedAt   *time.Time `gorm:"column:synced_at" json:"synced_at"`
	// 毕业快照：登记时反推的绑定元组（item 自持）。应用毕业后 app.takeover 清空，
	// 审计回溯与批次展示仍依赖这里的留痕
	RepoURL                string                 `gorm:"column:repo_url;size:500;not null;default:''" json:"repo_url,omitempty"`
	Revision               string                 `gorm:"column:revision;size:100;not null;default:''" json:"revision,omitempty"`
	KustomizePath          string                 `gorm:"column:kustomize_path;size:500;not null;default:''" json:"kustomize_path,omitempty"`
	ChartPath              string                 `gorm:"column:chart_path;size:255;not null;default:''" json:"chart_path,omitempty"`
	ValuesPath             string                 `gorm:"column:values_path;size:255;not null;default:''" json:"values_path,omitempty"`
	WorkloadKind           string                 `gorm:"column:workload_kind;size:50;not null;default:'Deployment'" json:"workload_kind,omitempty"`
	WorkloadName           string                 `gorm:"column:workload_name;size:255;not null;default:''" json:"workload_name,omitempty"`
	TargetContainer        string                 `gorm:"column:target_container;size:255;not null;default:''" json:"target_container,omitempty"`
	HPAManaged             bool                   `gorm:"column:hpa_managed;not null;default:false" json:"hpa_managed,omitempty"`
	EnvironmentID          string                 `gorm:"column:environment_id;type:uuid;serializer:nullableuuid" json:"environment_id,omitempty"`
	ArgoProject            string                 `gorm:"size:255;not null;default:''" json:"-"`
	ArgoUID                string                 `gorm:"size:64;not null;default:''" json:"-"`
	ArgoURL                string                 `gorm:"size:500;not null;default:''" json:"-"`
	CleanupTarget          *TakeoverCleanupTarget `gorm:"serializer:json;type:jsonb" json:"-"`
	CleanupClaimUntil      *time.Time             `json:"-"`
	CleanupArgoDeleteState string                 `gorm:"size:24;not null;default:''" json:"cleanup_argo_status,omitempty"`
	SyncRequestID          string                 `gorm:"size:64;not null;default:''" json:"-"`
	SyncDispatchedAt       *time.Time             `json:"-"`
	// GraduatedAt 归属转移（毕业）时间；nil=尚未毕业
	GraduatedAt *time.Time `gorm:"column:graduated_at" json:"graduated_at,omitempty"`
	// HasSubsequentChanges 运行期计算（不落库）：应用在接管后已有新的 GitOps 提交（如发布或运行配置变更），
	// 用于前端提示「存在接管后新增变更，同步可能触发 Pod 滚动更新」。
	HasSubsequentChanges bool `gorm:"-" json:"has_subsequent_changes,omitempty"`

	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

func (t *TakeoverTask) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = NewUUID()
	}
	return nil
}

func (i *TakeoverItem) BeforeCreate(tx *gorm.DB) error {
	if i.ID == "" {
		i.ID = NewUUID()
	}
	return nil
}

// TableName 对齐 migrations/0026 表名
func (TakeoverTask) TableName() string { return "takeover_tasks" }
func (TakeoverItem) TableName() string { return "takeover_items" }
