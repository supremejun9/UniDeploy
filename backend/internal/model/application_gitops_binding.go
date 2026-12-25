package model

import (
	"time"

	"gorm.io/gorm"
)

const (
	GitOpsOriginCreated  = "created"
	GitOpsOriginImported = "imported"

	WorkloadKindDeployment  = "Deployment"
	WorkloadKindStatefulSet = "StatefulSet"
	WorkloadKindCronJob     = "CronJob"
)

// ApplicationGitOpsBinding 应用在单个环境的 GitOps 部署源绑定（v2.0 唯一权威事实源）。
type ApplicationGitOpsBinding struct {
	ID            string `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID string `gorm:"column:application_id;type:uuid;not null" json:"application_id"`
	EnvironmentID string `gorm:"column:environment_id;type:uuid;not null" json:"environment_id"`

	Namespace           string     `gorm:"column:namespace;size:255;not null;default:''" json:"namespace"`
	RepoURL             string     `gorm:"column:repo_url;size:500;not null;default:''" json:"repo_url"`
	Revision            string     `gorm:"column:revision;size:255;not null;default:''" json:"revision"`
	KustomizePath       string     `gorm:"column:kustomize_path;size:500;not null;default:''" json:"kustomize_path"`
	ChartPath           string     `gorm:"column:chart_path;size:500;not null;default:''" json:"chart_path"`
	ValuesPath          string     `gorm:"column:values_path;size:500;not null;default:''" json:"values_path"`
	WorkloadKind        string     `gorm:"column:workload_kind;size:50;not null;default:'Deployment'" json:"workload_kind"`
	WorkloadName        string     `gorm:"column:workload_name;size:255;not null;default:''" json:"workload_name"`
	TargetContainer     string     `gorm:"column:target_container;size:255;not null;default:''" json:"target_container"`
	Origin              string     `gorm:"column:origin;size:32;not null;default:'created'" json:"origin"`
	AutoSync            bool       `gorm:"column:auto_sync;not null;default:true" json:"auto_sync"`
	SelfHeal            bool       `gorm:"column:self_heal;not null;default:true" json:"self_heal"`
	HPAManaged          bool       `gorm:"column:hpa_managed;not null;default:false" json:"hpa_managed"`
	IgnoreFields        StringList `gorm:"column:ignore_fields;type:jsonb;not null;default:'[]'" json:"ignore_fields,omitempty"`
	LastNonzeroReplicas int        `gorm:"column:last_nonzero_replicas;not null;default:1" json:"last_nonzero_replicas"`
	ArgoCDApplication   string     `gorm:"column:argocd_application;size:255;not null;default:''" json:"argocd_application"`
	Project             string     `gorm:"column:project;size:255;not null;default:''" json:"project"`
	LastSyncedCommitSHA string     `gorm:"column:last_synced_commit_sha;size:64;not null;default:''" json:"last_synced_commit_sha,omitempty"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (ApplicationGitOpsBinding) TableName() string { return "application_gitops_bindings" }

func (b *ApplicationGitOpsBinding) BeforeCreate(tx *gorm.DB) error {
	if b.ID == "" {
		b.ID = NewUUID()
	}
	if b.WorkloadKind == "" {
		b.WorkloadKind = WorkloadKindDeployment
	}
	if b.Origin == "" {
		b.Origin = GitOpsOriginCreated
	}
	if b.IgnoreFields == nil {
		b.IgnoreFields = StringList{}
	}
	if b.LastNonzeroReplicas <= 0 {
		b.LastNonzeroReplicas = 1
	}
	return nil
}

// EffectiveWorkloadKind 返回绑定的工作负载类型，空值默认 Deployment。
func (b *ApplicationGitOpsBinding) EffectiveWorkloadKind() string {
	if b != nil && b.WorkloadKind != "" {
		return b.WorkloadKind
	}
	return WorkloadKindDeployment
}

// EffectiveWorkloadName 返回绑定的集群工作负载名称，未显式指定时回退应用名。
func (b *ApplicationGitOpsBinding) EffectiveWorkloadName(appName string) string {
	if b != nil && b.WorkloadName != "" {
		return b.WorkloadName
	}
	return appName
}

// EffectiveKustomizePath 返回 GitOps 配置仓中的环境级目录路径（标准契约 envs/<env>/<app>）。
func (b *ApplicationGitOpsBinding) EffectiveKustomizePath(envName, appName string) string {
	if b != nil && b.KustomizePath != "" {
		return b.KustomizePath
	}
	if envName != "" && appName != "" {
		return "envs/" + envName + "/" + appName
	}
	return ""
}

// ToBinding 转换为链路层通用的 GitOpsBinding 形态。
func (b *ApplicationGitOpsBinding) ToBinding() *GitOpsBinding {
	if b == nil {
		return nil
	}
	ignore := make([]string, len(b.IgnoreFields))
	copy(ignore, b.IgnoreFields)
	return &GitOpsBinding{
		ID:                  b.ID,
		EnvironmentID:       b.EnvironmentID,
		Namespace:           b.Namespace,
		RepoURL:             b.RepoURL,
		Revision:            b.Revision,
		KustomizePath:       b.KustomizePath,
		ChartPath:           b.ChartPath,
		ValuesPath:          b.ValuesPath,
		WorkloadKind:        b.EffectiveWorkloadKind(),
		WorkloadName:        b.WorkloadName,
		TargetContainer:     b.TargetContainer,
		Origin:              b.Origin,
		AutoSync:            b.AutoSync,
		SelfHeal:            b.SelfHeal,
		HPAManaged:          b.HPAManaged,
		IgnoreFields:        ignore,
		LastNonzeroReplicas: b.LastNonzeroReplicas,
		ArgoCDApplication:   b.ArgoCDApplication,
		Project:             b.Project,
		LastSyncedCommitSHA: b.LastSyncedCommitSHA,
	}
}
