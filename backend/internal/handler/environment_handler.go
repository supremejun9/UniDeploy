package handler

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type EnvironmentHandler struct {
	svc *service.EnvironmentService
}

func NewEnvironmentHandler(svc *service.EnvironmentService) *EnvironmentHandler {
	return &EnvironmentHandler{svc: svc}
}

// ListNamespaces returns live namespaces from the selected environment.
func (h *EnvironmentHandler) ListNamespaces(c *gin.Context) {
	names, err := h.svc.ListNamespaces(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, names)
}

type CreateEnvironmentRequest struct {
	Name                    string   `json:"name" binding:"required" example:"dev"`
	EnvType                 string   `json:"env_type" example:"gitops"`
	HostTags                []string `json:"host_tags"`
	BuildEnvID              string   `json:"build_env_id"`
	K8sClusterURL           string   `json:"k8s_cluster_url" example:"https://k8s-dev.example.com:6443"`
	Kubeconfig              string   `json:"kubeconfig" example:"<base64 kubeconfig>"`
	ArgoCDURL               string   `json:"argocd_url" example:"https://argocd-dev.example.com"`
	ArgoCDToken             string   `json:"argocd_token"`
	ArgoCDDestinationServer string   `json:"argocd_destination_server"`
	ArgoCDProject           string   `json:"argocd_project"`
	GitOpsRepoID            string   `json:"gitops_repo_id"`
	GitOpsBranch            string   `json:"gitops_branch"`
	RegistryURL             string   `json:"registry_url" example:"registry.example.com/team"`
	IsActive                *bool    `json:"is_active"`
	RequireApproval         bool     `json:"require_approval" example:"false"`
	DefaultApprovers        []string `json:"default_approvers" example:"zhangsan,lisi"`
	// ApprovalStepsConfig 多级审批链配置（R22，可空）：非空时覆盖单级 default_approvers
	ApprovalStepsConfig model.ApprovalStepConfigList `json:"approval_steps_config"`
	// 回滚审批开关：默认 false（回滚免审批，保证故障恢复 MTTR）
	RollbackRequireApproval bool `json:"rollback_require_approval" example:"false"`
	// 生产环境标记：控制 developer 部署/回滚限制与 Pod 生产操作开关
	IsProduction                *bool      `json:"is_production"`
	DefaultRegistryCredentialID string     `json:"default_registry_credential_id"`
	DefaultRegistryProject      string     `json:"default_registry_project"`
	DefaultNamespace            string     `json:"default_namespace"`
	DefaultPipelineTemplateID   string     `json:"default_pipeline_template_id"`
	SortOrder                   int        `json:"sort_order"`
	PromoteFromEnvID            string     `json:"promote_from_env_id"`
	AllowCreateNamespace        *bool      `json:"allow_create_namespace"`
	AllowPodExec                bool       `json:"allow_pod_exec"`
	IsFrozen                    bool       `json:"is_frozen"`
	FreezeReason                string     `json:"freeze_reason"`
	AllowedDeployRoles          []string   `json:"allowed_deploy_roles"`
	RequirePromotedArtifact     bool       `json:"require_promoted_artifact"`
	KubeconfigExpiresAt         *time.Time `json:"kubeconfig_expires_at"`
	BuildkitMode                string     `json:"buildkit_mode"`
	BuildkitDaemonAddr          string     `json:"buildkit_daemon_addr"`
	AutoArchiveGitTag           bool       `json:"auto_archive_git_tag"`
	ArchiveGitTagPrefix         string     `json:"archive_git_tag_prefix"`
	AutoSleepEnabled            bool       `json:"auto_sleep_enabled"`
	AutoSleepCron               string     `json:"auto_sleep_cron"`
	AutoWakeCron                string     `json:"auto_wake_cron"`
}

type UpdateEnvironmentRequest struct {
	Name                    *string                       `json:"name"`
	EnvType                 *string                       `json:"env_type"`
	HostTags                *[]string                     `json:"host_tags"`
	BuildEnvID              *string                       `json:"build_env_id"`
	K8sClusterURL           *string                       `json:"k8s_cluster_url"`
	Kubeconfig              *string                       `json:"kubeconfig"`
	ArgoCDURL               *string                       `json:"argocd_url"`
	ArgoCDToken             *string                       `json:"argocd_token"`
	ArgoCDDestinationServer *string                       `json:"argocd_destination_server"`
	ArgoCDProject           *string                       `json:"argocd_project"`
	GitOpsRepoID            *string                       `json:"gitops_repo_id"`
	GitOpsBranch            *string                       `json:"gitops_branch"`
	RegistryURL             *string                       `json:"registry_url"`
	IsActive                *bool                         `json:"is_active"`
	RequireApproval         *bool                         `json:"require_approval"`
	DefaultApprovers        *[]string                     `json:"default_approvers"`
	ApprovalStepsConfig     *model.ApprovalStepConfigList `json:"approval_steps_config"`
	// 回滚审批开关：显式传值才修改
	RollbackRequireApproval *bool `json:"rollback_require_approval"`
	// 生产环境标记：显式传值才修改
	IsProduction                *bool      `json:"is_production"`
	DefaultRegistryCredentialID *string    `json:"default_registry_credential_id"`
	DefaultRegistryProject      *string    `json:"default_registry_project"`
	DefaultNamespace            *string    `json:"default_namespace"`
	DefaultPipelineTemplateID   *string    `json:"default_pipeline_template_id"`
	SortOrder                   *int       `json:"sort_order"`
	PromoteFromEnvID            *string    `json:"promote_from_env_id"`
	AllowCreateNamespace        *bool      `json:"allow_create_namespace"`
	AllowPodExec                *bool      `json:"allow_pod_exec"`
	IsFrozen                    *bool      `json:"is_frozen"`
	FreezeReason                *string    `json:"freeze_reason"`
	AllowedDeployRoles          *[]string  `json:"allowed_deploy_roles"`
	RequirePromotedArtifact     *bool      `json:"require_promoted_artifact"`
	KubeconfigExpiresAt         *time.Time `json:"kubeconfig_expires_at"`
	BuildkitMode                *string    `json:"buildkit_mode"`
	BuildkitDaemonAddr          *string    `json:"buildkit_daemon_addr"`
	AutoArchiveGitTag           *bool      `json:"auto_archive_git_tag"`
	ArchiveGitTagPrefix         *string    `json:"archive_git_tag_prefix"`
	AutoSleepEnabled            *bool      `json:"auto_sleep_enabled"`
	AutoSleepCron               *string    `json:"auto_sleep_cron"`
	AutoWakeCron                *string    `json:"auto_wake_cron"`
}

// List
//
//	@Summary		环境列表
//	@Description	返回环境列表，支持按 is_active 筛选；敏感字段（kubeconfig/ArgoCD Token）不回显
//	@Tags			环境
//	@Produce		json
//	@Security		BearerAuth
//	@Param			is_active	query		bool	false	"按启用状态筛选，如 true/false"
//	@Success		200			{object}	response.Envelope{data=[]model.Environment}	"成功"
//	@Failure		400			{object}	response.ErrorEnvelope						"参数错误"
//	@Failure		401			{object}	response.ErrorEnvelope						"未认证"
//	@Router			/api/v1/environments [get]
func (h *EnvironmentHandler) List(c *gin.Context) {
	filter := repository.EnvironmentListFilter{}
	if v := c.Query("is_active"); v != "" {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			response.Fail(c, errx.Validation("is_active 必须为 true/false"))
			return
		}
		filter.IsActive = &parsed
	}
	envs, err := h.svc.List(c.Request.Context(), filter)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, envs)
}

// Create
//
//	@Summary		创建环境
//	@Description	创建环境；kubeconfig 与 ArgoCD Token 将以 AES-256-GCM 加密后落库。仅 admin/ops 可操作
//	@Tags			环境
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateEnvironmentRequest							true	"环境信息"
//	@Success		201		{object}	response.Envelope{data=model.Environment}		"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope							"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope							"仅 admin/ops 可操作"
//	@Failure		409		{object}	response.ErrorEnvelope							"环境名称已存在"
//	@Failure		503		{object}	response.ErrorEnvelope							"未配置加密密钥"
//	@Router			/api/v1/environments [post]
func (h *EnvironmentHandler) Create(c *gin.Context) {
	var req CreateEnvironmentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	env, err := h.svc.Create(c.Request.Context(), service.CreateEnvironmentInput{
		Name:                        req.Name,
		EnvType:                     req.EnvType,
		HostTags:                    req.HostTags,
		BuildEnvID:                  req.BuildEnvID,
		K8sClusterURL:               req.K8sClusterURL,
		KubeconfigB64:               req.Kubeconfig,
		ArgoCDURL:                   req.ArgoCDURL,
		ArgoCDToken:                 req.ArgoCDToken,
		ArgoCDDestinationServer:     req.ArgoCDDestinationServer,
		ArgoCDProject:               req.ArgoCDProject,
		GitOpsRepoID:                req.GitOpsRepoID,
		GitOpsBranch:                req.GitOpsBranch,
		RegistryURL:                 req.RegistryURL,
		IsActive:                    active,
		RequireApproval:             req.RequireApproval,
		DefaultApprovers:            req.DefaultApprovers,
		ApprovalStepsConfig:         req.ApprovalStepsConfig,
		RollbackRequireApproval:     req.RollbackRequireApproval,
		IsProduction:                req.IsProduction,
		DefaultRegistryCredentialID: req.DefaultRegistryCredentialID,
		DefaultRegistryProject:      req.DefaultRegistryProject,
		DefaultNamespace:            req.DefaultNamespace,
		DefaultPipelineTemplateID:   req.DefaultPipelineTemplateID,
		SortOrder:                   req.SortOrder,
		PromoteFromEnvID:            req.PromoteFromEnvID,
		AllowCreateNamespace:        req.AllowCreateNamespace,
		AllowPodExec:                req.AllowPodExec,
		IsFrozen:                    req.IsFrozen,
		FreezeReason:                req.FreezeReason,
		AllowedDeployRoles:          req.AllowedDeployRoles,
		RequirePromotedArtifact:     req.RequirePromotedArtifact,
		KubeconfigExpiresAt:         req.KubeconfigExpiresAt,
		BuildkitMode:                req.BuildkitMode,
		BuildkitDaemonAddr:          req.BuildkitDaemonAddr,
		AutoArchiveGitTag:           req.AutoArchiveGitTag,
		ArchiveGitTagPrefix:         req.ArchiveGitTagPrefix,
		AutoSleepEnabled:            req.AutoSleepEnabled,
		AutoSleepCron:               req.AutoSleepCron,
		AutoWakeCron:                req.AutoWakeCron,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, env)
}

// Update
//
//	@Summary		更新环境
//	@Description	部分更新环境配置，所有字段均可修改；kubeconfig / ArgoCD Token 留空或不传则保持原值不变，非空则重新以 AES-256-GCM 加密存储。仅 admin/ops 可操作
//	@Tags			环境
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"环境 ID（UUID）"
//	@Param			request	body		UpdateEnvironmentRequest					true	"更新字段"
//	@Success		200		{object}	response.Envelope{data=model.Environment}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope						"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope						"仅 admin/ops 可操作"
//	@Failure		404		{object}	response.ErrorEnvelope						"环境不存在"
//	@Failure		409		{object}	response.ErrorEnvelope						"环境名称已存在"
//	@Router			/api/v1/environments/{id} [put]
func (h *EnvironmentHandler) Update(c *gin.Context) {
	rawBody, err := c.GetRawData()
	if err != nil {
		response.Fail(c, errx.Validation("请求体读取失败"))
		return
	}
	var req UpdateEnvironmentRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(rawBody, &rawFields)
	empty := ""
	if v, ok := rawFields["build_env_id"]; ok && string(v) == "null" {
		req.BuildEnvID = &empty
	}
	if v, ok := rawFields["promote_from_env_id"]; ok && string(v) == "null" {
		req.PromoteFromEnvID = &empty
	}
	_, clearExpires := rawFields["kubeconfig_expires_at"]
	clearExpires = clearExpires && string(rawFields["kubeconfig_expires_at"]) == "null"
	env, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateEnvironmentInput{
		Name:                        req.Name,
		EnvType:                     req.EnvType,
		HostTags:                    req.HostTags,
		BuildEnvID:                  req.BuildEnvID,
		K8sClusterURL:               req.K8sClusterURL,
		KubeconfigB64:               req.Kubeconfig,
		ArgoCDURL:                   req.ArgoCDURL,
		ArgoCDToken:                 req.ArgoCDToken,
		ArgoCDDestinationServer:     req.ArgoCDDestinationServer,
		ArgoCDProject:               req.ArgoCDProject,
		GitOpsRepoID:                req.GitOpsRepoID,
		GitOpsBranch:                req.GitOpsBranch,
		RegistryURL:                 req.RegistryURL,
		IsActive:                    req.IsActive,
		RequireApproval:             req.RequireApproval,
		DefaultApprovers:            req.DefaultApprovers,
		ApprovalStepsConfig:         req.ApprovalStepsConfig,
		RollbackRequireApproval:     req.RollbackRequireApproval,
		IsProduction:                req.IsProduction,
		DefaultRegistryCredentialID: req.DefaultRegistryCredentialID,
		DefaultRegistryProject:      req.DefaultRegistryProject,
		DefaultNamespace:            req.DefaultNamespace,
		DefaultPipelineTemplateID:   req.DefaultPipelineTemplateID,
		SortOrder:                   req.SortOrder,
		PromoteFromEnvID:            req.PromoteFromEnvID,
		AllowCreateNamespace:        req.AllowCreateNamespace,
		AllowPodExec:                req.AllowPodExec,
		IsFrozen:                    req.IsFrozen,
		FreezeReason:                req.FreezeReason,
		AllowedDeployRoles:          req.AllowedDeployRoles,
		RequirePromotedArtifact:     req.RequirePromotedArtifact,
		KubeconfigExpiresAt:         req.KubeconfigExpiresAt,
		ClearKubeconfigExpiresAt:    clearExpires,
		BuildkitMode:                req.BuildkitMode,
		BuildkitDaemonAddr:          req.BuildkitDaemonAddr,
		AutoArchiveGitTag:           req.AutoArchiveGitTag,
		ArchiveGitTagPrefix:         req.ArchiveGitTagPrefix,
		AutoSleepEnabled:            req.AutoSleepEnabled,
		AutoSleepCron:               req.AutoSleepCron,
		AutoWakeCron:                req.AutoWakeCron,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, env)
}

// Delete
//
//	@Summary		删除环境（软删除）
//	@Description	软删除环境，保留历史部署记录用于审计。仅 admin/ops 可操作
//	@Tags			环境
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"环境 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅 admin/ops 可操作"
//	@Failure		404	{object}	response.ErrorEnvelope	"环境不存在"
//	@Router			/api/v1/environments/{id} [delete]
func (h *EnvironmentHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// TestConnection
//
//	@Summary		测试环境连通性
//	@Description	通过 kubeconfig 使用 client-go DiscoveryClient 验证 K8s API 连通性，并调用 ArgoCD /api/v1/version 验证 ArgoCD 连通性
//	@Tags			环境
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string													true	"环境 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=service.ConnectionTestResult}	"测试结果（组件失败时 HTTP 仍为 200）"
//	@Failure		403	{object}	response.ErrorEnvelope									"仅 admin/ops 可操作"
//	@Failure		404	{object}	response.ErrorEnvelope									"环境不存在"
//	@Router			/api/v1/environments/{id}/test-connection [post]
func (h *EnvironmentHandler) TestConnection(c *gin.Context) {
	result, err := h.svc.TestConnection(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}
