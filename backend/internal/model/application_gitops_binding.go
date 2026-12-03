package model

import (
	"time"

	"gorm.io/gorm"
)

// ApplicationGitOpsBinding 应用在单个环境的 GitOps 部署源绑定（repo / branch / chart /
// values / ArgoCD 应用名 / 命名空间），与 application_build_configs 同构的按环境模式。
//
// applications.gitops 单槽位只能承载一个环境的绑定，跨环境毕业时第二个环境无处落地
// 导致「毕业即消失」；本表把绑定拆成（应用×环境）多行，applications.gitops 保留为
// 「主绑定」兼容旧读路径（首行回填），所有按 environmentId 解析的读路径改查本表。
type ApplicationGitOpsBinding struct {
	ID            string `gorm:"primaryKey;type:uuid" json:"id"`
	ApplicationID string `gorm:"column:application_id;type:uuid;not null" json:"application_id"`
	EnvironmentID string `gorm:"column:environment_id;type:uuid;not null" json:"environment_id"`

	Namespace         string `gorm:"column:namespace;size:255;not null;default:''" json:"namespace"`
	RepoURL           string `gorm:"column:repo_url;size:500;not null;default:''" json:"repo_url"`
	Revision          string `gorm:"column:revision;size:255;not null;default:''" json:"revision"`
	ChartPath         string `gorm:"column:chart_path;size:500;not null;default:''" json:"chart_path"`
	ValuesPath        string `gorm:"column:values_path;size:500;not null;default:''" json:"values_path"`
	ArgoCDApplication string `gorm:"column:argocd_application;size:255;not null;default:''" json:"argocd_application"`
	Project           string `gorm:"column:project;size:255;not null;default:''" json:"project"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (ApplicationGitOpsBinding) TableName() string { return "application_gitops_bindings" }

func (b *ApplicationGitOpsBinding) BeforeCreate(tx *gorm.DB) error {
	if b.ID == "" {
		b.ID = NewUUID()
	}
	return nil
}

// ToBinding 转换为链路层通用的 GitOpsBinding 形态（部署/values/回滚等消费方不变）。
func (b *ApplicationGitOpsBinding) ToBinding() *GitOpsBinding {
	if b == nil {
		return nil
	}
	return &GitOpsBinding{
		EnvironmentID:     b.EnvironmentID,
		Namespace:         b.Namespace,
		RepoURL:           b.RepoURL,
		Revision:          b.Revision,
		ChartPath:         b.ChartPath,
		ValuesPath:        b.ValuesPath,
		ArgoCDApplication: b.ArgoCDApplication,
		Project:           b.Project,
	}
}
