package model

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

// IsTerminalDeploymentStatus 部署是否处于终态
func IsTerminalDeploymentStatus(status string) bool {
	switch status {
	case DeploymentStatusSuccess, DeploymentStatusFailed, DeploymentStatusRollback, DeploymentStatusRejected:
		return true
	default:
		return false
	}
}

const (
	ArgoCreateAllowed = "allowed"
	ArgoCreateSent    = "sent"

	DeploymentWriteCreate       = "application_create"
	DeploymentWriteRollbackSync = "rollback_sync"
	AuditDeploymentConfirmWrite = "deployment.confirm_argo_write"

	DeploymentChangeTypeImage         = "image"
	DeploymentChangeTypeConfig        = "config"
	DeploymentChangeTypeRestart       = "restart"
	DeploymentChangeTypeScale         = "scale"
	DeploymentChangeTypeRollback      = "rollback"
	DeploymentChangeTypeDriftBackfill = "drift_backfill"
	DeploymentChangeTypeCanary        = "canary"

	CanaryStatusVerifying = "verifying"
	CanaryStatusPromoted  = "promoted"
	CanaryStatusAborted   = "aborted"

	PostWatchStatusWatching = "watching"
	PostWatchStatusHealthy  = "healthy"
	PostWatchStatusAlerted  = "alerted"

	DeploymentTriggerManual      = "manual"
	DeploymentTriggerPipeline    = "pipeline"
	DeploymentTriggerPromote     = "promote"
	DeploymentTriggerWebhook     = "webhook"
	DeploymentTriggerExternalGit = "external_git"
)

// DeploymentPendingFile 待审批配置变更单中暂存的 GitOps 文件快照（审批通过后才提交至 GitLab）。
type DeploymentPendingFile struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// DeploymentDiagnosis 部署失败一句话自动根因诊断结果（§7.4 ③）。
type DeploymentDiagnosis struct {
	Category    string    `json:"category"` // oom | crash | image_pull | scheduling | probe | timeout | unknown
	Summary     string    `json:"summary"`
	Evidence    string    `json:"evidence,omitempty"`
	Suggestion  string    `json:"suggestion,omitempty"`
	DiagnosedAt time.Time `json:"diagnosed_at"`
}

type DeploymentSnapshotResource struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Health    string `json:"health,omitempty"`
}

type DeploymentSnapshotContainer struct {
	Name        string `json:"name"`
	Image       string `json:"image,omitempty"`
	Ready       bool   `json:"ready"`
	Restarts    int32  `json:"restarts"`
	State       string `json:"state,omitempty"`
	StateReason string `json:"state_reason,omitempty"`
}

type DeploymentSnapshotPod struct {
	Name       string                        `json:"name"`
	Status     string                        `json:"status"`
	Restarts   int32                         `json:"restarts"`
	StartTime  *time.Time                    `json:"start_time,omitempty"`
	Containers []DeploymentSnapshotContainer `json:"containers,omitempty"`
}

type DeploymentSnapshotEvent struct {
	FirstSeen  time.Time `json:"first_seen"`
	LastSeen   time.Time `json:"last_seen"`
	Type       string    `json:"type"`
	Reason     string    `json:"reason"`
	Message    string    `json:"message"`
	Count      int32     `json:"count"`
	ObjectName string    `json:"object_name"`
}

type DeploymentSnapshotPodLog struct {
	Pod       string `json:"pod"`
	Container string `json:"container,omitempty"`
	Previous  bool   `json:"previous,omitempty"`
	TailLines int    `json:"tail_lines,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Log       string `json:"log"`
}

// DeploymentTerminalSnapshot 部署收敛为终态（success/failed）瞬间采集的不可变现场快照
type DeploymentTerminalSnapshot struct {
	CapturedAt        time.Time                    `json:"captured_at"`
	FinalStatus       string                       `json:"final_status"`
	Namespace         string                       `json:"namespace,omitempty"`
	ArgocdHealth      string                       `json:"argocd_health,omitempty"`
	ArgocdSync        string                       `json:"argocd_sync,omitempty"`
	SyncRevision      string                       `json:"sync_revision,omitempty"`
	DesiredReplicas   *int32                       `json:"desired_replicas,omitempty"`
	ReadyReplicas     *int32                       `json:"ready_replicas,omitempty"`
	AvailableReplicas *int32                       `json:"available_replicas,omitempty"`
	Resources         []DeploymentSnapshotResource `json:"resources,omitempty"`
	Pods              []DeploymentSnapshotPod      `json:"pods,omitempty"`
	Events            []DeploymentSnapshotEvent    `json:"events,omitempty"`
	PodLogs           []DeploymentSnapshotPodLog   `json:"pod_logs,omitempty"`
	LogsRestricted    bool                         `json:"logs_restricted,omitempty"`
	CaptureErrors     []string                     `json:"capture_errors,omitempty"`
}

type DeploymentTarget struct {
	ArgoURL                string `json:"argo_url"`
	ArgoUID                string `json:"argo_uid,omitempty"`
	ArgoCreateState        string `json:"argo_create_state,omitempty"`
	ArgoCreateHelmDigest   string `json:"argo_create_helm_digest,omitempty"`
	Project                string `json:"project"`
	Name                   string `json:"name"`
	Namespace              string `json:"namespace"`
	ClusterURL             string `json:"cluster_url"`
	Server                 string `json:"server"`
	RepoURL                string `json:"repo_url"`
	Revision               string `json:"revision"`
	Path                   string `json:"path"`
	ValuesPath             string `json:"values_path,omitempty"`
	ImageRepository        string `json:"image_repository,omitempty"`
	WorkloadKind           string `json:"workload_kind,omitempty"`
	WorkloadName           string `json:"workload_name,omitempty"`
	TargetContainer        string `json:"target_container,omitempty"`
	HPAManaged             bool   `json:"hpa_managed,omitempty"`
	AutoSync               bool   `json:"auto_sync,omitempty"`
	SelfHeal               bool   `json:"self_heal,omitempty"`
	ReleaseName            string `json:"release_name,omitempty"`
	RestoreValuesCommitSHA string `json:"restore_values_commit_sha,omitempty"`
}

type DeploymentRecord struct {
	ID             string                  `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID  string                  `gorm:"column:application_id;type:uuid;not null;index" json:"application_id"`
	EnvironmentID  string                  `gorm:"column:environment_id;type:uuid;not null;index" json:"environment_id"`
	GitOpsImage    string                  `gorm:"column:git_ops_image;size:1024;default:''" json:"gitops_image,omitempty"`
	ImageTag       string                  `gorm:"column:image_tag;size:255;not null" json:"image_tag"`
	ImageDigest    string                  `gorm:"column:image_digest;size:128;not null;default:''" json:"image_digest,omitempty"`
	GitCommitSHA   string                  `gorm:"column:git_commit_sha;size:64;not null;default:''" json:"git_commit_sha,omitempty"`
	ChangeType     string                  `gorm:"column:change_type;size:32;not null;default:'image'" json:"change_type"`
	TriggerSource  string                  `gorm:"column:trigger_source;size:32;not null;default:'manual'" json:"trigger_source"`
	BaseCommitSHA  string                  `gorm:"column:base_commit_sha;size:64;not null;default:''" json:"base_commit_sha,omitempty"`
	PendingFiles   []DeploymentPendingFile `gorm:"column:pending_files;serializer:json;type:jsonb" json:"pending_files,omitempty"`
	RenderedDiff   string                  `gorm:"column:rendered_diff;type:text;not null;default:''" json:"rendered_diff,omitempty"`
	PromotedFromID *string                 `gorm:"column:promoted_from_id;type:uuid;index:idx_deployment_records_promoted_from_id" json:"promoted_from_id,omitempty"`
	Status         string                  `gorm:"size:50;not null;default:pending;index" json:"status"`
	Description    string                  `gorm:"type:text" json:"description"`
	// ErrorMessage 系统写入的失败原因（终态收敛/执行失败路径落库）；
	// description 为用户发布备注，两者不可混用
	ErrorMessage          string               `gorm:"column:error_message;type:text" json:"error_message,omitempty"`
	Diagnosis             *DeploymentDiagnosis `gorm:"column:diagnosis;serializer:json;type:jsonb" json:"diagnosis,omitempty"`
	CanaryEnabled         bool                 `gorm:"column:canary_enabled;not null;default:false" json:"canary_enabled,omitempty"`
	CanaryStatus          string               `gorm:"column:canary_status;size:32;not null;default:''" json:"canary_status,omitempty"`
	CanaryWorkloadName    string               `gorm:"column:canary_workload_name;size:253;not null;default:''" json:"canary_workload_name,omitempty"`
	PostWatchStatus       string               `gorm:"column:post_watch_status;size:32;not null;default:''" json:"post_watch_status,omitempty"`
	PostWatchUntil        *time.Time           `gorm:"column:post_watch_until" json:"post_watch_until,omitempty"`
	PostWatchMessage      string               `gorm:"column:post_watch_message;type:text;not null;default:''" json:"post_watch_message,omitempty"`
	Operator              string               `gorm:"size:255;not null" json:"operator"`
	StartedAt             *time.Time           `gorm:"column:started_at" json:"started_at"`
	FinishedAt            *time.Time           `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds       *int                 `gorm:"column:duration_seconds" json:"duration_seconds"`
	ArgoCDApplicationName string               `gorm:"column:argocd_application_name;size:255" json:"argocd_application_name"`
	// Namespace 部署目标命名空间（部署时落库为权威值；旧记录为空，读取时回退应用名）。
	// 修复应用改名后运行时查询（日志/事件/终端）指向新 namespace 的失真问题
	Namespace    string  `gorm:"column:namespace;size:255;not null;default:''" json:"namespace"`
	RollbackFrom *string `gorm:"column:rollback_from;type:uuid" json:"rollback_from"`
	// 审批通过后执行部署所需的原始参数
	TargetRevision *string           `gorm:"column:target_revision;size:255" json:"target_revision"`
	Path           *string           `gorm:"column:path;size:255" json:"path"`
	Target         *DeploymentTarget `gorm:"serializer:json;type:jsonb" json:"-"`
	// TerminalSnapshot 部署终态只读快照：列表接口不序列化（json:"-"），由详情接口按权限返回
	TerminalSnapshot   *DeploymentTerminalSnapshot `gorm:"column:terminal_snapshot;serializer:json;type:jsonb" json:"-"`
	AppliedAt          *time.Time                  `json:"-"`
	RollbackSyncSentAt *time.Time                  `json:"-"`
	ReconcileCheckedAt *time.Time                  `json:"-"`
	// Force 仅跳过接管迁移的工作负载差异检查，不跳过目标归属校验。
	Force bool `gorm:"column:force;not null;default:false" json:"force,omitempty"`
	// IdempotencyKey DAG 部署节点的创建幂等键（dag:<node_run_id>:<attempt>）：
	// 崩溃窗口（创建成功、SetExternalRef 落库前进程死）后凭它查回原部署，
	// 不新增第二条记录；人工/非 DAG 部署为 NULL，唯一索引不约束
	IdempotencyKey *string `gorm:"column:idempotency_key;size:120;uniqueIndex:uk_deployment_records_idempotency_key" json:"idempotency_key,omitempty"`
	// QueuePosition 排队位次（批次 3.5，非持久化）：status=pending 且
	// started_at 为空时由列表/详情装配，1 起始；0=非排队记录
	QueuePosition int `gorm:"-" json:"queue_position,omitempty"`
	// PipelineRunID DAG 触发的部署所关联的流水线运行 ID（非持久化）：仓库层从
	// idempotency_key（dag:<node_run_id>:<attempt>）反查 pipeline_run_nodes.run_id 装配；
	// 人工/非 DAG 部署为空。供前端「来源流水线运行」跳转
	PipelineRunID string    `gorm:"-" json:"pipeline_run_id,omitempty"`
	CreatedAt     time.Time `gorm:"index:idx_deployments_created_at,sort:desc" json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`

	Application *Application `gorm:"foreignKey:ApplicationID" json:"application,omitempty"`
	Environment *Environment `gorm:"foreignKey:EnvironmentID" json:"environment,omitempty"`
}

// AppName 安全读取应用名：应用被软删除后 Preload 会被 GORM 过滤（Application 为 nil），
// 通知等异步路径必须经此方法取值，避免空指针 panic
func (d *DeploymentRecord) AppName() string {
	if d.Application != nil {
		return d.Application.Name
	}
	// 降级：ArgoCD 应用名格式为 {app}-{env}，回退展示
	if d.ArgoCDApplicationName != "" {
		return d.ArgoCDApplicationName
	}
	return d.ApplicationID
}

// EnvName 安全读取环境名：环境被删除后 Preload 会被 GORM 过滤（Environment 为 nil），
// 通知/outbox 等异步路径必须经此方法取值，避免空指针 panic
func (d *DeploymentRecord) EnvName() string {
	if d.Environment != nil {
		return d.Environment.Name
	}
	// 降级：ArgoCD 应用名格式为 {app}-{env}，应用已 Preload 时按「应用名前缀」剥离，
	// 避免环境名含「-」（如 staging-2）被 LastIndex 拆错；无关联或不匹配时回退尾段
	if d.ArgoCDApplicationName != "" && d.Application != nil {
		if suffix, ok := strings.CutPrefix(d.ArgoCDApplicationName, d.Application.Name+"-"); ok {
			return suffix
		}
	}
	if d.ArgoCDApplicationName != "" {
		if idx := strings.LastIndex(d.ArgoCDApplicationName, "-"); idx >= 0 {
			return d.ArgoCDApplicationName[idx+1:]
		}
	}
	return d.EnvironmentID
}

func (d *DeploymentRecord) ArgoApplicationCreateUnconfirmed() bool {
	return d.Target != nil && d.Target.ArgoCreateState == ArgoCreateSent && d.AppliedAt == nil
}

func (d *DeploymentRecord) RollbackSyncUnconfirmed() bool {
	return d.RollbackSyncSentAt != nil && d.AppliedAt == nil
}

func (d *DeploymentRecord) UnconfirmedArgoWrite() string {
	if d.StartedAt == nil || (d.Status != DeploymentStatusPending && d.Status != DeploymentStatusRunning) {
		return ""
	}
	if d.ArgoApplicationCreateUnconfirmed() {
		return DeploymentWriteCreate
	}
	if d.RollbackSyncUnconfirmed() {
		return DeploymentWriteRollbackSync
	}
	return ""
}

func (d *DeploymentRecord) BeforeCreate(tx *gorm.DB) error {
	if d.ID == "" {
		d.ID = NewUUID()
	}
	if d.Status == "" {
		d.Status = DeploymentStatusPending
	}
	if d.ChangeType == "" {
		d.ChangeType = DeploymentChangeTypeImage
	}
	if d.TriggerSource == "" {
		d.TriggerSource = DeploymentTriggerManual
	}
	return nil
}
