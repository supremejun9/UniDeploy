package model

import (
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
	"gorm.io/gorm"
)

const (
	EnvTypeGitOps = "gitops"
	EnvTypeHost   = "host"

	DefaultArgoCDDestinationServer = "https://kubernetes.default.svc"
	DefaultArgoCDProject           = "default"

	BuildkitModeJob    = "job"
	BuildkitModeDaemon = "daemon"
)

// IsValidEnvType 校验环境部署目标类型
func IsValidEnvType(t string) bool {
	return t == EnvTypeGitOps || t == EnvTypeHost
}

type Environment struct {
	ID string `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0002：仅约束未软删环境
	Name string `gorm:"uniqueIndex:idx_environments_name_active,where:deleted_at IS NULL;size:100;not null" json:"name"`
	// EnvType 环境部署目标类型：gitops（K8s/ArgoCD，默认）| host（Docker 主机发布）
	EnvType                 string     `gorm:"column:env_type;size:20;not null;default:'gitops'" json:"env_type"`
	HostTags                StringList `gorm:"column:host_tags;type:jsonb;not null;default:'[]'" json:"host_tags"`
	BuildEnvID              *string    `gorm:"column:build_env_id;type:uuid" json:"build_env_id,omitempty"`
	K8sClusterURL           string     `gorm:"column:k8s_cluster_url;size:255;not null;default:''" json:"k8s_cluster_url"`
	K8sKubeconfig           string     `gorm:"column:k8s_kubeconfig;type:text;not null;default:''" json:"-"`
	ArgoCDURL               string     `gorm:"column:argocd_url;size:255;not null;default:''" json:"argocd_url"`
	ArgoCDToken             string     `gorm:"column:argocd_token;size:500;not null;default:''" json:"-"`
	ArgoCDDestinationServer string     `gorm:"column:argocd_destination_server;size:255;not null;default:'https://kubernetes.default.svc'" json:"argocd_destination_server"`
	ArgoCDProject           string     `gorm:"column:argocd_project;size:255;not null;default:'default'" json:"argocd_project"`
	GitOpsRepoID            string     `gorm:"column:gitops_repo_id;size:64;not null;default:''" json:"gitops_repo_id,omitempty"`
	GitOpsBranch            string     `gorm:"column:gitops_branch;size:255;not null;default:''" json:"gitops_branch,omitempty"`
	// RegistryURL 历史遗留字段（已由应用/环境构建配置 + 镜像凭证取代，保留列兼容旧响应与回滚，不再必填）
	RegistryURL string `gorm:"column:registry_url;size:255;not null;default:''" json:"registry_url"`
	IsActive    bool   `gorm:"column:is_active;default:true" json:"is_active"`
	// 生产部署审批配置
	RequireApproval  bool       `gorm:"column:require_approval;default:false" json:"require_approval"`
	DefaultApprovers StringList `gorm:"column:default_approvers;type:jsonb" json:"default_approvers"`
	// ApprovalStepsConfig 多级审批链配置（R22）：非空时审批按链展开（展开物化到
	// approval_steps），空时走单级 default_approvers 路径（向后兼容，旧数据不迁移）
	ApprovalStepsConfig ApprovalStepConfigList `gorm:"column:approval_steps_config;type:jsonb" json:"approval_steps_config"`
	// 回滚审批独立开关：默认 false（回滚是故障恢复动作，免审批保证 MTTR）；
	// 置 true 时该环境的回滚与部署同样走审批流
	RollbackRequireApproval bool `gorm:"column:rollback_require_approval;default:false" json:"rollback_require_approval"`
	// 生产环境显式标记：角色限制（部署/回滚）与 Pod 生产操作开关均以此为准，
	// 不再依赖环境命名约定（name=="prod"）
	IsProduction bool `gorm:"column:is_production;default:false" json:"is_production"`
	// 环境级应用接入默认配置（S16）：新建应用选择该环境时自动带入，降低新人接入成本
	DefaultRegistryCredentialID string     `gorm:"column:default_registry_credential_id;size:64;not null;default:''" json:"default_registry_credential_id,omitempty"`
	DefaultRegistryProject      string     `gorm:"column:default_registry_project;size:255;not null;default:''" json:"default_registry_project,omitempty"`
	DefaultNamespace            string     `gorm:"column:default_namespace;size:128;not null;default:''" json:"default_namespace,omitempty"`
	DefaultPipelineTemplateID   string     `gorm:"column:default_pipeline_template_id;size:64;not null;default:''" json:"default_pipeline_template_id,omitempty"`
	SortOrder                   int        `gorm:"column:sort_order;not null;default:0" json:"sort_order"`
	PromoteFromEnvID            *string    `gorm:"column:promote_from_env_id;type:uuid" json:"promote_from_env_id,omitempty"`
	AllowCreateNamespace        bool       `gorm:"column:allow_create_namespace;not null;default:true" json:"allow_create_namespace"`
	AllowPodExec                bool       `gorm:"column:allow_pod_exec;not null;default:false" json:"allow_pod_exec"`
	IsFrozen                    bool       `gorm:"column:is_frozen;not null;default:false" json:"is_frozen"`
	FreezeReason                string     `gorm:"column:freeze_reason;size:500;not null;default:''" json:"freeze_reason,omitempty"`
	AllowedDeployRoles          StringList `gorm:"column:allowed_deploy_roles;type:jsonb;not null;default:'[]'" json:"allowed_deploy_roles,omitempty"`
	RequirePromotedArtifact     bool       `gorm:"column:require_promoted_artifact;not null;default:false" json:"require_promoted_artifact"`
	AutoArchiveGitTag           bool       `gorm:"column:auto_archive_git_tag;not null;default:false" json:"auto_archive_git_tag"`
	ArchiveGitTagPrefix         string     `gorm:"column:archive_git_tag_prefix;size:64;not null;default:'release-'" json:"archive_git_tag_prefix,omitempty"`
	AutoSleepEnabled            bool       `gorm:"column:auto_sleep_enabled;not null;default:false" json:"auto_sleep_enabled"`
	AutoSleepCron               string     `gorm:"column:auto_sleep_cron;size:64;not null;default:''" json:"auto_sleep_cron,omitempty"`
	AutoWakeCron                string     `gorm:"column:auto_wake_cron;size:64;not null;default:''" json:"auto_wake_cron,omitempty"`
	KubeconfigExpiresAt         *time.Time `gorm:"column:kubeconfig_expires_at" json:"kubeconfig_expires_at,omitempty"`
	BuildkitMode                string     `gorm:"column:buildkit_mode;size:32;not null;default:'job'" json:"buildkit_mode"`
	BuildkitDaemonAddr          string     `gorm:"column:buildkit_daemon_addr;size:255;not null;default:''" json:"buildkit_daemon_addr,omitempty"`
	// 连通性测试结果（test-connection 时写入，仪表盘复用）
	LastConnectionStatus string         `gorm:"column:last_connection_status;size:20;default:'unknown'" json:"last_connection_status"`
	LastConnectionAt     *time.Time     `gorm:"column:last_connection_at" json:"last_connection_at"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	DeletedAt            gorm.DeletedAt `gorm:"index" json:"-"`
	// Counts 环境关联统计（List 接口装配，非持久化）
	Counts *EnvironmentCounts `gorm:"-" json:"counts,omitempty"`
}

// EnvironmentCounts 环境关联统计
type EnvironmentCounts struct {
	Applications        int64 `json:"applications"`         // 关联的未删除应用数（含 GitOps/接管/部署/构建配置/流水线）
	Deployments         int64 `json:"deployments"`          // 总部署数
	ActiveDeployments   int64 `json:"active_deployments"`   // 在途部署数(pending_approval/approved/pending/running)
	RegisteredTakeovers int64 `json:"registered_takeovers"` // registered 接管绑定数
}

// IsHost 返回该环境是否为非 K8s Docker 主机发布环境
func (e *Environment) IsHost() bool {
	return e != nil && e.EnvType == EnvTypeHost
}

// EffectiveArgoCDDestinationServer 返回 ArgoCD 目标集群地址，未配置时回退本集群默认地址。
func (e *Environment) EffectiveArgoCDDestinationServer() string {
	if e != nil && e.ArgoCDDestinationServer != "" {
		return e.ArgoCDDestinationServer
	}
	return DefaultArgoCDDestinationServer
}

// EffectiveArgoCDProject 返回 ArgoCD AppProject 名称，未配置时回退 default。
func (e *Environment) EffectiveArgoCDProject() string {
	if e != nil && e.ArgoCDProject != "" {
		return e.ArgoCDProject
	}
	return DefaultArgoCDProject
}

func (e *Environment) BeforeCreate(tx *gorm.DB) error {
	if e.ID == "" {
		e.ID = NewUUID()
	}
	if e.EnvType == "" {
		e.EnvType = EnvTypeGitOps
	}
	if e.ArgoCDDestinationServer == "" {
		e.ArgoCDDestinationServer = DefaultArgoCDDestinationServer
	}
	if e.ArgoCDProject == "" {
		e.ArgoCDProject = DefaultArgoCDProject
	}
	if e.BuildkitMode == "" {
		e.BuildkitMode = BuildkitModeJob
	}
	if e.ArchiveGitTagPrefix == "" {
		e.ArchiveGitTagPrefix = "release-"
	}
	if e.HostTags == nil {
		e.HostTags = StringList{}
	}
	if e.AllowedDeployRoles == nil {
		e.AllowedDeployRoles = StringList{}
	}
	return e.encryptSecrets()
}

func (e *Environment) BeforeUpdate(tx *gorm.DB) error {
	return e.encryptSecrets()
}

func (e *Environment) AfterFind(tx *gorm.DB) error {
	return e.decryptSecrets()
}

func (e *Environment) encryptSecrets() error {
	for _, field := range []*string{&e.K8sKubeconfig, &e.ArgoCDToken} {
		encrypted, err := crypto.EncryptIfPlain(*field)
		if err != nil {
			return err
		}
		*field = encrypted
	}
	return nil
}

func (e *Environment) decryptSecrets() error {
	for _, field := range []*string{&e.K8sKubeconfig, &e.ArgoCDToken} {
		decrypted, err := crypto.DecryptIfEncrypted(*field)
		if err != nil {
			return err
		}
		*field = decrypted
	}
	return nil
}
