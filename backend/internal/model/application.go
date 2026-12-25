package model

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
)

// TakeoverBinding records the live GitOps source separately from a source-code repository.
type TakeoverBinding struct {
	Status            string `json:"status"`
	EnvironmentID     string `json:"environment_id"`
	Namespace         string `json:"namespace"`
	ArgoCDApplication string `json:"argocd_application"`
	Project           string `json:"project"`
	RepoURL           string `json:"repo_url"`
	Revision          string `json:"revision"`
	ChartPath         string `json:"chart_path"`
	ValuesPath        string `json:"values_path"`
	// IgnoreFields 用户显式配置的差异免管字段（JSON Pointer，/ 转义为 ~1）：
	// 透传 ArgoCD Application spec.ignoreDifferences，这些字段不再参与漂移检测
	// （Rancher live-only 元数据等）；默认空，checksum/* 注解免管与此列表合并管理
	IgnoreFields []string `json:"ignore_fields,omitempty"`
}

// Equal 绑定等值判定（归属幂等、清理核验等处原先用结构体 == 比较；
// IgnoreFields 引入切片后不可比较，统一收敛到这里；nil 与空切片视为一致）
func (b TakeoverBinding) Equal(o TakeoverBinding) bool {
	if b.Status != o.Status || b.EnvironmentID != o.EnvironmentID || b.Namespace != o.Namespace ||
		b.ArgoCDApplication != o.ArgoCDApplication || b.Project != o.Project || b.RepoURL != o.RepoURL ||
		b.Revision != o.Revision || b.ChartPath != o.ChartPath || b.ValuesPath != o.ValuesPath {
		return false
	}
	return slices.Equal(b.IgnoreFields, o.IgnoreFields)
}

// GitOpsBinding pins a normal application's deployment source independently of its code repository.
type GitOpsBinding struct {
	ID                  string   `json:"id,omitempty"`
	EnvironmentID       string   `json:"environment_id,omitempty"`
	Namespace           string   `json:"namespace,omitempty"`
	RepoURL             string   `json:"repo_url"`
	Revision            string   `json:"revision"`
	KustomizePath       string   `json:"kustomize_path,omitempty"`
	ChartPath           string   `json:"chart_path,omitempty"`
	ValuesPath          string   `json:"values_path,omitempty"`
	WorkloadKind        string   `json:"workload_kind,omitempty"`
	WorkloadName        string   `json:"workload_name,omitempty"`
	TargetContainer     string   `json:"target_container,omitempty"`
	Origin              string   `json:"origin,omitempty"`
	AutoSync            bool     `json:"auto_sync"`
	SelfHeal            bool     `json:"self_heal"`
	HPAManaged          bool     `json:"hpa_managed"`
	IgnoreFields        []string `json:"ignore_fields,omitempty"`
	LastNonzeroReplicas int      `json:"last_nonzero_replicas,omitempty"`
	ArgoCDApplication   string   `json:"argocd_application,omitempty"`
	Project             string   `json:"project,omitempty"`
	LastSyncedCommitSHA string   `json:"last_synced_commit_sha,omitempty"`
}

// Equal 比较两个 GitOpsBinding 是否等价（忽略 nil 与空切片差异）。
func (b GitOpsBinding) Equal(o GitOpsBinding) bool {
	if b.ID != o.ID || b.EnvironmentID != o.EnvironmentID || b.Namespace != o.Namespace ||
		b.RepoURL != o.RepoURL || b.Revision != o.Revision || b.KustomizePath != o.KustomizePath ||
		b.ChartPath != o.ChartPath || b.ValuesPath != o.ValuesPath || b.WorkloadKind != o.WorkloadKind ||
		b.WorkloadName != o.WorkloadName || b.TargetContainer != o.TargetContainer || b.Origin != o.Origin ||
		b.AutoSync != o.AutoSync || b.SelfHeal != o.SelfHeal || b.HPAManaged != o.HPAManaged ||
		b.LastNonzeroReplicas != o.LastNonzeroReplicas || b.ArgoCDApplication != o.ArgoCDApplication ||
		b.Project != o.Project || b.LastSyncedCommitSHA != o.LastSyncedCommitSHA {
		return false
	}
	return slices.Equal(b.IgnoreFields, o.IgnoreFields)
}

// DeploymentNamespace preserves the legacy app-name default for existing applications.
func (a *Application) DeploymentNamespace() string {
	if a.GitOps != nil && a.GitOps.Namespace != "" {
		return a.GitOps.Namespace
	}
	return a.Name
}

// DeploymentLocation 应用的一次部署位置：环境 + 命名空间。
// 同名应用可部署到多个环境/命名空间，因此一个应用对应多条位置记录
type DeploymentLocation struct {
	EnvironmentID   string `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	Namespace       string `json:"namespace"`
	// IsProduction 环境的生产标记：列表页据此把生产环境渲染为红色，
	// 以显式标记为准而非环境名称推断；环境已删除时回退 false
	IsProduction bool `json:"is_production"`
	// EnvType 环境部署形态（gitops / host）：列表页据此区分 K8s 与 Docker 主机应用
	EnvType string `json:"env_type,omitempty"`
}

// ApplicationLatestDeployment 应用最近一次成功发布摘要（列表页「当前版本 / 最近发布」列使用）
type ApplicationLatestDeployment struct {
	ID              string    `json:"id"`
	ImageTag        string    `json:"image_tag"`
	EnvironmentID   string    `json:"environment_id,omitempty"`
	EnvironmentName string    `json:"environment_name,omitempty"`
	DeployedBy      string    `json:"deployed_by,omitempty"`
	DeployedAt      time.Time `json:"deployed_at"`
	// Source 发布记录来源：deployment（ArgoCD 部署记录）或 pipeline（主机 SSH 流水线）
	Source string `json:"source,omitempty"`
}

// ApplicationRuntimeLocation 单个部署位置的集群读取明细（多位置应用的 Tooltip 展示）
type ApplicationRuntimeLocation struct {
	EnvironmentName string `json:"environment_name"`
	Namespace       string `json:"namespace"`
	DesiredReplicas int32  `json:"desired_replicas"`
	ReadyReplicas   int32  `json:"ready_replicas"`
	// NotFound 集群中无此 Deployment（尚未部署或已清理），按 0/0 健康处理
	NotFound bool `json:"not_found"`
	// Error 该位置读取失败原因
	Error string `json:"error,omitempty"`
}

// ApplicationRuntimeStatus 应用聚合运行状态：healthy 要求所有位置 ready == desired
// （未部署按 0/0 健康）；unhealthy 为存在 ready < desired；读取失败且无 unhealthy 时为 unknown
type ApplicationRuntimeStatus struct {
	DesiredReplicas int32                        `json:"desired_replicas"`
	ReadyReplicas   int32                        `json:"ready_replicas"`
	Status          string                       `json:"status"`
	Sleeping        bool                         `json:"sleeping,omitempty"`
	Locations       []ApplicationRuntimeLocation `json:"locations,omitempty"`
}

const (
	RuntimeHealthy   = "healthy"
	RuntimeUnhealthy = "unhealthy"
	RuntimeSleeping  = "sleeping"
	RuntimeUnknown   = "unknown"
)

const (
	ApplicationDeleteSent         = "sent"
	ApplicationDeleteAcknowledged = "acknowledged"
	ApplicationDeleteDone         = "done"
	AuditApplicationResumeDelete  = "application.resume_verified_cleanup"
	AuditApplicationLiveCleanup   = "application.live_cleanup_delete"
)

type ApplicationDeletionTarget struct {
	EnvironmentID  string           `json:"environment_id"`
	Target         DeploymentTarget `json:"target"`
	TakeoverItemID string           `json:"takeover_item_id,omitempty"`
	State          string           `json:"state,omitempty"`
}

type Application struct {
	// v2.0 0085 已在数据库层移除 gitops / takeover / graduation_attempted_at 三列（权威源收敛至 application_gitops_bindings）；
	// gorm:"-" 确保 AutoMigrate 与 0085 迁移零漂移，同时在并行重构过渡期保持旧调用点可编译直至清理完毕。
	GitOps                *GitOpsBinding              `gorm:"-" json:"gitops,omitempty"`
	DeletionPlan          []ApplicationDeletionTarget `gorm:"serializer:json;type:jsonb" json:"-"`
	DeletionClaimUntil    *time.Time                  `json:"-"`
	ExternalWriteUntil    *time.Time                  `json:"-"`
	GraduationAttemptedAt *time.Time                  `gorm:"-" json:"graduation_attempted_at,omitempty"`
	// GitOps 配置只从仓库读取，不将数据库默认值作为接管应用的配置来源。
	DeploymentConfig      *ApplicationDeploymentConfig `gorm:"-" json:"deployment_config,omitempty"`
	DeploymentConfigError string                       `gorm:"-" json:"deployment_config_error,omitempty"`
	// DeploymentConfigSnapshot 部署配置快照(展示层数据源):leader 后台任务定期从
	// GitLab 刷新,读失败时列表/详情回退本快照;编辑入口仍实时读 GitLab,不作为提交基线
	DeploymentConfigSnapshot *ApplicationDeploymentConfig `gorm:"serializer:json;type:jsonb;column:deployment_config_snapshot" json:"-"`
	// DeploymentConfigSyncedAt 快照最近一次从 GitLab 同步成功的时间
	DeploymentConfigSyncedAt *time.Time       `gorm:"column:deployment_config_synced_at" json:"deployment_config_synced_at,omitempty"`
	Takeover                 *TakeoverBinding `gorm:"-" json:"takeover,omitempty"`
	// DeploymentLocations 普通应用优先取历史位置，无历史时回退 GitOps 绑定；接管应用仅取有效登记。
	DeploymentLocations []DeploymentLocation `gorm:"-" json:"deployment_locations,omitempty"`
	// GitOpsBindings 详情接口装配的按环境绑定（非持久化，权威来源 application_gitops_bindings）：
	// 单个环境可能有独立绑定，applications.gitops 仅保留为主绑定兼容旧读路径。
	GitOpsBindings []*GitOpsBinding `gorm:"-" json:"gitops_bindings,omitempty"`
	// RuntimeStatus 列表接口 with_runtime=true 时装配的运行状态（非持久化）：
	// 聚合各部署位置的集群 Deployment 副本数，供列表页状态灯与 Ready 列展示
	RuntimeStatus *ApplicationRuntimeStatus `gorm:"-" json:"runtime_status,omitempty"`
	// LatestDeployment 列表接口装配的最近一次成功发布摘要（非持久化）：
	// 覆盖 ArgoCD 部署记录与主机 SSH 流水线部署，供列表页「当前版本 / 最近发布」列展示
	LatestDeployment *ApplicationLatestDeployment `gorm:"-" json:"latest_deployment,omitempty"`
	// ProjectID 所属项目/业务组（可空，ON DELETE SET NULL 绝不级联删除应用）
	ProjectID *string `gorm:"column:project_id;type:uuid" json:"project_id,omitempty"`
	// ProjectName 列表/详情装配的项目组名称（非持久化）
	ProjectName string `gorm:"-" json:"project_name,omitempty"`
	// EnvVersions 列表接口按需装配的多环境版本矩阵摘要（非持久化）
	EnvVersions []ApplicationEnvVersion `gorm:"-" json:"env_versions,omitempty"`
	ID          string                  `gorm:"primaryKey;type:uuid" json:"id"`
	// 部分唯一索引对齐 migrations/0001：仅约束未删除应用（软删后允许重建同名）
	Name            string `gorm:"uniqueIndex:idx_applications_name,where:deleted_at IS NULL;size:255;not null" json:"name"`
	GitRepo         string `gorm:"column:git_repo;size:500;not null" json:"git_repo"`
	DockerfilePath  string `gorm:"column:dockerfile_path;size:255;default:/Dockerfile" json:"dockerfile_path"`
	DefaultReplicas int    `gorm:"column:default_replicas;default:1" json:"default_replicas"`
	CPURequest      string `gorm:"column:cpu_request;size:50;not null;default:'100m'" json:"cpu_request"`
	MemoryRequest   string `gorm:"column:memory_request;size:50;not null;default:'256Mi'" json:"memory_request"`
	CPULimit        string `gorm:"column:cpu_limit;size:50;default:500m" json:"cpu_limit"`
	MemoryLimit     string `gorm:"column:memory_limit;size:50;default:1Gi" json:"memory_limit"`
	RegistryType    string `gorm:"column:registry_type;size:50;default:''" json:"registry_type"`
	RegistryURL     string `gorm:"column:registry_url;size:500;default:''" json:"registry_url"`
	// RegistryProject 应用表单选择的镜像仓库项目/组织：harbor 为项目名，huaweicloud_swr 为组织名；
	// 保存时据此派生 registry_url，仅作回显与审计保留
	RegistryProject      string `gorm:"column:registry_project;size:255;default:''" json:"registry_project"`
	RegistryCredentialID string `gorm:"column:registry_credential_id;size:64;default:''" json:"registry_credential_id"`
	// DockerfileSource 三选一：repo（仓库内 Dockerfile，默认）/ template（平台模板+参数）/
	// inline（自定义内容存平台）；空值按 repo 处理（存量应用零迁移）
	DockerfileSource string `gorm:"column:dockerfile_source;size:20;default:'repo'" json:"dockerfile_source"`
	// BuildTemplateID template 模式引用的构建模板（模板内容升级不自动波及，
	// 构建按钉住版本的快照解析）
	BuildTemplateID string `gorm:"column:build_template_id;size:64;default:''" json:"build_template_id,omitempty"`
	// BuildTemplateVersion 钉住的模板版本快照号（>0 按版本快照解析；0 兼容历史数据/
	// 旧客户端，保存时按当前模板解析并钉住当前版本）
	BuildTemplateVersion int `gorm:"column:build_template_version;not null;default:0" json:"build_template_version,omitempty"`
	// BuildTemplateParams 模板参数（保存时按模板 schema 校验）
	BuildTemplateParams map[string]string `gorm:"serializer:json;type:jsonb;column:build_template_params" json:"build_template_params,omitempty"`
	// DockerfileInline inline 模式的 Dockerfile 全文
	DockerfileInline string         `gorm:"column:dockerfile_inline;type:text;default:''" json:"dockerfile_inline,omitempty"`
	CreatedBy        string         `gorm:"column:created_by;size:255;not null" json:"created_by"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	DeletedAt        gorm.DeletedAt `gorm:"index" json:"-"`
}

type ApplicationDeploymentConfig struct {
	Replicas   int                         `json:"replicas"`
	Containers []ApplicationContainerLimit `json:"containers"`
}

type ApplicationContainerLimit struct {
	Name          string `json:"name"`
	CPURequest    string `json:"cpu_request,omitempty"`
	MemoryRequest string `json:"memory_request,omitempty"`
	CPULimit      string `json:"cpu_limit"`
	MemoryLimit   string `json:"memory_limit"`
}

var validRegistryTypes = map[string]struct{}{
	"":                {},
	"harbor":          {},
	"dockerhub":       {},
	"huaweicloud_swr": {},
}

func IsValidRegistryType(t string) bool {
	_, ok := validRegistryTypes[t]
	return ok
}

// ValidateRegistryConfig 校验应用的镜像仓库配置；harbor 必须提供 registry_url
// （地址可由「凭证地址 + 所选项目」派生，保存时已回填）
func ValidateRegistryConfig(registryType string, registryURL string) error {
	if !IsValidRegistryType(registryType) {
		return fmt.Errorf("不支持的镜像仓库类型: %s（可选 harbor / dockerhub）", registryType)
	}
	if registryType == "harbor" && strings.TrimSpace(registryURL) == "" {
		return fmt.Errorf("harbor 类型必须配置 registry_url，如 https://harbor.example.com")
	}
	return nil
}

// registryProjectPattern 项目/组织名白名单：拼入仓库地址与 API 路径前先拒绝特殊字符
var registryProjectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidateRegistryProject 校验应用表单选择的项目/组织名（harbor 项目名、SWR 组织名）
func ValidateRegistryProject(registryType string, project string) error {
	if project == "" {
		return nil
	}
	if registryType != "harbor" && registryType != "huaweicloud_swr" {
		return fmt.Errorf("镜像仓库类型 %s 不支持项目选择", registryType)
	}
	if !registryProjectPattern.MatchString(project) {
		return fmt.Errorf("项目名包含非法字符（仅允许字母、数字与 . _ -）: %s", project)
	}
	return nil
}

func (a *Application) BeforeCreate(tx *gorm.DB) error {
	if a.ID == "" {
		a.ID = NewUUID()
	}
	if a.DockerfilePath == "" {
		a.DockerfilePath = "/Dockerfile"
	}
	if a.DefaultReplicas <= 0 {
		a.DefaultReplicas = 1
	}
	if a.CPURequest == "" {
		a.CPURequest = "100m"
	}
	if a.MemoryRequest == "" {
		a.MemoryRequest = "256Mi"
	}
	if a.CPULimit == "" {
		a.CPULimit = "500m"
	}
	if a.MemoryLimit == "" {
		a.MemoryLimit = "1Gi"
	}
	// json 序列化器把 nil map 写成 SQL NULL，会绕过列默认值触发 NOT NULL（23502）
	if a.BuildTemplateParams == nil {
		a.BuildTemplateParams = map[string]string{}
	}
	return nil
}
