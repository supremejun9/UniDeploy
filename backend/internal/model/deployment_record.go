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

type DeploymentRecord struct {
	ID                    string     `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID         string     `gorm:"column:application_id;type:uuid;not null;index" json:"application_id"`
	EnvironmentID         string     `gorm:"column:environment_id;type:uuid;not null;index" json:"environment_id"`
	GitOpsImage           string     `gorm:"column:git_ops_image;size:1024;default:''" json:"gitops_image,omitempty"`
	ImageTag              string     `gorm:"column:image_tag;size:255;not null" json:"image_tag"`
	Status                string     `gorm:"size:50;not null;default:pending;index" json:"status"`
	Description           string     `gorm:"type:text" json:"description"`
	Operator              string     `gorm:"size:255;not null" json:"operator"`
	StartedAt             *time.Time `gorm:"column:started_at" json:"started_at"`
	FinishedAt            *time.Time `gorm:"column:finished_at" json:"finished_at"`
	DurationSeconds       *int       `gorm:"column:duration_seconds" json:"duration_seconds"`
	ArgoCDApplicationName string     `gorm:"column:argocd_application_name;size:255" json:"argocd_application_name"`
	// Namespace 部署目标命名空间（部署时落库为权威值；旧记录为空，读取时回退应用名）。
	// 修复应用改名后运行时查询（日志/事件/终端）指向新 namespace 的失真问题
	Namespace    string  `gorm:"column:namespace;size:255;not null;default:''" json:"namespace"`
	RollbackFrom *string `gorm:"column:rollback_from;type:uuid" json:"rollback_from"`
	// 审批通过后执行部署所需的原始参数
	TargetRevision *string `gorm:"column:target_revision;size:255" json:"target_revision"`
	Path           *string `gorm:"column:path;size:255" json:"path"`
	// Force 用户已确认迁移首部署的工作负载差异（跳过 EnsureApplicationSafe 干跑校验）；
	// 审批链路随记录持久化，审批执行时透传
	Force bool `gorm:"column:force;not null;default:false" json:"force,omitempty"`
	// IdempotencyKey DAG 部署节点的创建幂等键（dag:<node_run_id>:<attempt>）：
	// 崩溃窗口（创建成功、SetExternalRef 落库前进程死）后凭它查回原部署，
	// 不新增第二条记录；人工/非 DAG 部署为 NULL，唯一索引不约束
	IdempotencyKey *string `gorm:"column:idempotency_key;size:120;uniqueIndex:uk_deployment_records_idempotency_key" json:"idempotency_key,omitempty"`
	// QueuePosition 排队位次（批次 3.5，非持久化）：status=pending 且
	// started_at 为空时由列表/详情装配，1 起始；0=非排队记录
	QueuePosition int       `gorm:"-" json:"queue_position,omitempty"`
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

func (d *DeploymentRecord) BeforeCreate(tx *gorm.DB) error {
	if d.ID == "" {
		d.ID = NewUUID()
	}
	if d.Status == "" {
		d.Status = DeploymentStatusPending
	}
	return nil
}
