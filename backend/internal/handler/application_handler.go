package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model" // Swagger response types
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type ApplicationHandler struct {
	svc     *service.ApplicationService
	members *service.ApplicationMemberService
}

func NewApplicationHandler(svc *service.ApplicationService, members *service.ApplicationMemberService) *ApplicationHandler {
	return &ApplicationHandler{svc: svc, members: members}
}

type CreateApplicationRequest struct {
	EnvironmentID        string `json:"environment_id"`
	Namespace            string `json:"namespace"`
	Name                 string `json:"name" binding:"required" example:"user-service"`
	GitRepo              string `json:"git_repo" binding:"required" example:"https://git.example.com/team/user-service.git"`
	DockerfilePath       string `json:"dockerfile_path" example:"/Dockerfile"`
	DefaultReplicas      int    `json:"default_replicas" example:"1"`
	CPURequest           string `json:"cpu_request" example:"100m"`
	MemoryRequest        string `json:"memory_request" example:"256Mi"`
	CPULimit             string `json:"cpu_limit" example:"500m"`
	MemoryLimit          string `json:"memory_limit" example:"1Gi"`
	ServicePort          int    `json:"service_port" example:"8080"`
	CreateService        bool   `json:"create_service" example:"false"`
	IngressHost          string `json:"ingress_host" example:"user.dev.example.com"`
	IngressClass         string `json:"ingress_class" example:"nginx"`
	RegistryType         string `json:"registry_type" example:"harbor"`
	RegistryURL          string `json:"registry_url" example:"https://harbor.example.com/team"`
	RegistryProject      string `json:"registry_project" example:"team"`
	RegistryCredentialID string `json:"registry_credential_id" example:"c1b2c3d4-..."`
	// DockerfileSource 三选一：repo（仓库内，默认）/ template（平台模板）/ inline（自定义内容）
	DockerfileSource     string                  `json:"dockerfile_source" example:"repo"`
	BuildTemplateID      string                  `json:"build_template_id" example:"t1b2c3d4-..."`
	BuildTemplateVersion int                     `json:"build_template_version" example:"1"`
	BuildTemplateParams  map[string]string       `json:"build_template_params"`
	DockerfileInline     string                  `json:"dockerfile_inline"`
	ProjectID            *string                 `json:"project_id"`
	HostDeployConfig     *service.HostDeployInit `json:"host_deploy_config,omitempty"`
}

type UpdateApplicationRequest struct {
	Name            *string `json:"name" example:"user-service"`
	GitRepo         *string `json:"git_repo" example:"https://git.example.com/team/user-service.git"`
	ProjectID       *string `json:"project_id"`
	DefaultReplicas *int    `json:"default_replicas" example:"2"`
	CPURequest      *string `json:"cpu_request" example:"100m"`
	MemoryRequest   *string `json:"memory_request" example:"256Mi"`
	CPULimit        *string `json:"cpu_limit" example:"1000m"`
	MemoryLimit     *string `json:"memory_limit" example:"2Gi"`
}

// updateApplicationOldFieldSet 是原先挂在 PUT /applications/{id} 上但已迁移到
// /applications/{id}/build-config?environment_id=xxx 或 deployment-config 的字段。
// 仍在发送这些字段的旧客户端应当立即报错而不是被静默忽略。
var updateApplicationOldFieldSet = map[string]string{
	// 镜像仓库 / Dockerfile / 构建模板 → 按环境 build-config
	"registry_type":          "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"registry_url":           "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"registry_project":       "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"registry_credential_id": "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"dockerfile_path":        "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"dockerfile_source":      "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"dockerfile_inline":      "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"build_template_id":      "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"build_template_version": "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	"build_template_params":  "PUT /api/v1/applications/{id}/build-config?environment_id=xxx",
	// 部署副本和资源限制 → 按环境 deployment-config
	// （UpdateApplicationRequest 仍持有 default_replicas/cpu_limit/memory_limit 以便与
	// UpdateApplicationInput 对齐；真正的运行时编辑请走 deployment-config，service 层已拒绝非空值）
}

// scanOldFields 扫描 JSON body 中是否出现 knownOldFields 的 key，返回命中列表和
// 第一个命中字段对应的迁移目标 endpoint。body 必须是 valid JSON。
func scanOldFields(body []byte, knownOldFields map[string]string) ([]string, string) {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ""
	}
	var bad []string
	for key := range knownOldFields {
		if _, hit := raw[key]; hit {
			bad = append(bad, key)
		}
	}
	// map 遍历无序：排序后保证错误文案稳定，便于调用方与测试断言
	sort.Strings(bad)
	where := ""
	if len(bad) > 0 {
		where = knownOldFields[bad[0]]
	}
	return bad, where
}

// requireVisible 归属判定（R01）：应用不存在或当前用户（非 admin）无归属时统一 404
func (h *ApplicationHandler) requireVisible(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), applicationID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// requireManageable 成员管理判定（R01）：仅应用 owner 与 admin 可增删成员
func (h *ApplicationHandler) requireManageable(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireManageable(c.Request.Context(), applicationID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// List
//
//	@Summary		应用列表
//	@Description	分页返回应用列表，支持按名称 / Git 仓库模糊搜索与部署环境、命名空间筛选；非 admin 仅返回自己参与的应用
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q				query		string	false	"搜索关键字（名称或仓库地址）"
//	@Param			environment_id	query		string	false	"按部署环境 ID 筛选（部署记录或接管绑定命中）"
//	@Param			namespace		query		string	false	"按命名空间筛选（普通应用为应用名，接管应用取绑定）"
//	@Param			page			query		int		false	"页码"	default(1)
//	@Param			page_size		query		int		false	"每页数量（1-100）"	default(10)
//	@Success		200				{object}	response.Envelope{data=repository.ApplicationListResult}	"成功"
//	@Failure		401				{object}	response.ErrorEnvelope									"未认证"
//	@Router			/api/v1/applications [get]
//
// List
//
//	@Summary		应用列表
//	@Description	分页返回应用清单；with_runtime=true 时附带各部署位置聚合运行状态（ready/desired 副本与健康状态，15s 缓存）及全量健康计数，status 可按 healthy/unhealthy 过滤（内存分页）
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q				query	string	false	"按名称/仓库模糊搜索"
//	@Param			environment_id	query	string	false	"按部署环境筛选"
//	@Param			namespace		query	string	false	"按命名空间筛选"
//	@Param			with_runtime	query	bool	false	"装配运行状态与健康计数"
//	@Param			status			query	string	false	"按健康状态过滤：healthy / unhealthy"
//	@Param			page			query	int		false	"页码"
//	@Param			page_size		query	int		false	"每页条数"
//	@Success		200	{object}	response.Envelope{data=repository.ApplicationListResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope										"未认证"
//	@Router			/api/v1/applications [get]
func (h *ApplicationHandler) List(c *gin.Context) {
	page, pageSize := parsePagination(c, 10)
	user := middleware.GetUser(c)
	isAdmin := user.IsAdmin()
	projectID := strings.TrimSpace(c.Query("project_id"))
	if projectID != "" && projectID != "unassigned" {
		if _, err := uuid.Parse(projectID); err != nil {
			response.Fail(c, errx.Validation("project_id 参数格式非法"))
			return
		}
	}
	filter := repository.ApplicationListFilter{
		Query:         c.Query("q"),
		EnvironmentID: c.Query("environment_id"),
		Namespace:     c.Query("namespace"),
		ProjectID:     projectID,
		Page:          page,
		PageSize:      pageSize,
	}
	// 非 admin 只能看到自己参与（直属或项目组继承）的应用（R01 归属过滤）
	if !isAdmin {
		filter.MemberUserID = user.ID
	}
	withRuntime, _ := strconv.ParseBool(c.DefaultQuery("with_runtime", "false"))
	withMatrix, _ := strconv.ParseBool(c.DefaultQuery("with_matrix", "false"))
	opts := service.ApplicationListOptions{WithRuntime: withRuntime, WithMatrix: withMatrix, Status: c.Query("status")}
	result, err := h.svc.List(c.Request.Context(), filter, opts)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// ListDeploymentLocations
//
//	@Summary		应用部署位置筛选选项
//	@Description	返回去重后的部署环境与命名空间选项：普通应用来自部署记录，接管应用来自登记绑定
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=repository.DeploymentLocationOptions}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope											"未认证"
//	@Router			/api/v1/applications/deployment-locations [get]
func (h *ApplicationHandler) ListDeploymentLocations(c *gin.Context) {
	user := middleware.GetUser(c)
	opts, err := h.svc.ListDeploymentLocationOptions(c.Request.Context(), user.ID, user.IsAdmin(), strings.TrimSpace(c.Query("environment_id")))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, opts)
}

// Options
//
//	@Summary		应用下拉选项
//	@Description	返回 id+name 轻量应用列表（上限 1000），按用户归属过滤；供各页应用下拉数据源，替代客户端串行分页遍历
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]repository.ApplicationOption}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope									"未认证"
//	@Router			/api/v1/applications/options [get]
func (h *ApplicationHandler) Options(c *gin.Context) {
	user := middleware.GetUser(c)
	opts, err := h.svc.ListOptions(c.Request.Context(), user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, opts)
}

// Create
//
//	@Summary		创建应用
//	@Description	创建应用及 owner，在配置的 GitOps 仓库初始化基础 values 并记录部署来源；已有兼容文件复用，操作人取自 JWT
//	@Tags			应用
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateApplicationRequest							true	"应用信息"
//	@Success		201		{object}	response.Envelope{data=model.Application}			"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope								"参数校验失败"
//	@Failure		401		{object}	response.ErrorEnvelope								"未认证"
//	@Failure		409		{object}	response.ErrorEnvelope								"应用名称已存在"
//	@Router			/api/v1/applications [post]
func (h *ApplicationHandler) Create(c *gin.Context) {
	var req CreateApplicationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	if err := service.ValidateAppName(req.Name); err != nil {
		response.Fail(c, err)
		return
	}
	app, err := h.svc.Create(c.Request.Context(), service.CreateApplicationInput{
		EnvironmentID:        req.EnvironmentID,
		Namespace:            req.Namespace,
		Name:                 req.Name,
		GitRepo:              req.GitRepo,
		DockerfilePath:       req.DockerfilePath,
		DefaultReplicas:      req.DefaultReplicas,
		CPURequest:           req.CPURequest,
		MemoryRequest:        req.MemoryRequest,
		CPULimit:             req.CPULimit,
		MemoryLimit:          req.MemoryLimit,
		ServicePort:          req.ServicePort,
		CreateService:        req.CreateService,
		IngressHost:          req.IngressHost,
		IngressClass:         req.IngressClass,
		RegistryType:         req.RegistryType,
		RegistryURL:          req.RegistryURL,
		RegistryProject:      req.RegistryProject,
		RegistryCredentialID: req.RegistryCredentialID,
		DockerfileSource:     req.DockerfileSource,
		BuildTemplateID:      req.BuildTemplateID,
		BuildTemplateVersion: req.BuildTemplateVersion,
		BuildTemplateParams:  req.BuildTemplateParams,
		DockerfileInline:     req.DockerfileInline,
		ProjectID:            req.ProjectID,
		HostDeployConfig:     req.HostDeployConfig,
	}, user.Username, user.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, app)
}

// Get
//
//	@Summary		应用详情
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string										true	"应用 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.Application}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope						"未认证"
//	@Failure		404	{object}	response.ErrorEnvelope						"应用不存在"
//	@Router			/api/v1/applications/{id} [get]
func (h *ApplicationHandler) Get(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	app, err := h.svc.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, app)
}

// Update
//
//	@Summary		更新应用
//	@Description	部分更新应用配置，仅提交的字段会被修改
//	@Tags			应用
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"应用 ID（UUID）"
//	@Param			request	body		UpdateApplicationRequest					true	"更新字段"
//	@Success		200		{object}	response.Envelope{data=model.Application}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope						"参数校验失败"
//	@Failure		401		{object}	response.ErrorEnvelope						"未认证"
//	@Failure		404		{object}	response.ErrorEnvelope						"应用不存在"
//	@Failure		409	{object}	response.ErrorEnvelope						"应用名称已存在"
//	@Router			/api/v1/applications/{id} [put]
func (h *ApplicationHandler) Update(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	// 旧字段前置扫描：body 里出现 registry_* / dockerfile_* / build_template_*
	// 等已迁移字段时立即报错，避免调用方误以为"改成功了其实没改"的静默失效。
	// 限制请求体上限，避免 GetRawData 无界读取
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	body, err := c.GetRawData()
	if err != nil {
		response.Fail(c, errx.Validation("请求体读取失败或内容过大"))
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewBuffer(body))
	if bad, where := scanOldFields(body, updateApplicationOldFieldSet); len(bad) > 0 {
		response.Fail(c, errx.Validation(
			"以下字段已从 PUT /applications/{id} 迁移："+strings.Join(bad, ", ")+
				"；请改用 "+where,
		))
		return
	}
	var req UpdateApplicationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if req.Name != nil {
		if err := service.ValidateAppName(strings.TrimSpace(*req.Name)); err != nil {
			response.Fail(c, err)
			return
		}
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(body, &rawFields)
	clearProjectID := false
	if v, ok := rawFields["project_id"]; ok && strings.TrimSpace(string(v)) == "null" {
		clearProjectID = true
	}
	app, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateApplicationInput{
		Name:            req.Name,
		GitRepo:         req.GitRepo,
		ProjectID:       req.ProjectID,
		ClearProjectID:  clearProjectID,
		DefaultReplicas: req.DefaultReplicas,
		CPURequest:      req.CPURequest,
		MemoryRequest:   req.MemoryRequest,
		CPULimit:        req.CPULimit,
		MemoryLimit:     req.MemoryLimit,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, app)
}

// DeleteApplicationRequest 应用删除请求（body 可选：兼容原单段确认，不传即仅软删平台记录）
type DeleteApplicationRequest struct {
	// CleanupArgo 仅核验并收尾已有的外部清理清单，不发起新的外部删除。
	CleanupArgo  *bool  `json:"cleanup_argo"`
	Confirmation string `json:"confirmation"`
	Reason       string `json:"reason"`
	// CleanupArgoEnvIDs / CleanupGitEnvIDs 可选实时清理：按环境分别勾选删除 ArgoCD 应用与 GitOps values 目录（仅自建应用）
	CleanupArgoEnvIDs []string `json:"cleanup_argo_env_ids"`
	CleanupGitEnvIDs  []string `json:"cleanup_git_env_ids"`
	// CleanupConfirmed 防误删确认：必须等于应用名
	CleanupConfirmed string `json:"cleanup_confirmed"`
	// DestroyWorkload 仅管理员显式开启且 ConfirmName == app.Name 时对 ArgoCD Application 执行 cascade=true 级联销毁集群工作负载
	DestroyWorkload bool   `json:"destroy_workload"`
	ConfirmName     string `json:"confirm_name"`
}

// Delete
//
//	@Summary		删除应用（软删除）
//	@Description	软删除应用、成员与流水线配置，保留部署历史。暂停新外部清理；管理员仅可提交原清单 confirmation 和核验依据 reason，完成已有清理的核验及平台收尾。
//	@Tags			应用
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string						true	"应用 ID（UUID）"
//	@Param			request	body		DeleteApplicationRequest	false	"删除参数（body 可选）"
//	@Success		200		{object}	response.Envelope			"成功"
//	@Failure		400		{object}	response.ErrorEnvelope		"删除参数或清理确认无效"
//	@Failure		401		{object}	response.ErrorEnvelope		"未认证"
//	@Failure		403		{object}	response.ErrorEnvelope		"当前角色无权执行该操作"
//	@Failure		404		{object}	response.ErrorEnvelope		"应用不存在"
//	@Failure		409		{object}	response.ErrorEnvelope		"清理清单已变化或删除未完成"
//	@Router			/api/v1/applications/{id} [delete]
func (h *ApplicationHandler) Delete(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	var input service.DeleteApplicationInput
	if c.Request.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
		dec.DisallowUnknownFields()
		var req DeleteApplicationRequest
		if err := dec.Decode(&req); err != nil || req.CleanupArgo == nil || dec.Decode(new(any)) != io.EOF {
			response.Fail(c, errx.Validation("删除参数无效，未删除应用"))
			return
		}
		input.CleanupArgo, input.Confirmation, input.Reason = *req.CleanupArgo, req.Confirmation, req.Reason
		input.User, input.IP = middleware.GetUser(c), c.ClientIP()
		liveCleanup := len(req.CleanupArgoEnvIDs) > 0 || len(req.CleanupGitEnvIDs) > 0
		if !input.CleanupArgo && (input.Confirmation != "" || input.Reason != "") && !liveCleanup {
			response.Fail(c, errx.Validation("清理确认仅用于核验已有清理清单"))
			return
		}
		if input.CleanupArgo && liveCleanup {
			response.Fail(c, errx.Validation("原清单核验与实时清理不可同时使用"))
			return
		}
		confirmedName := strings.TrimSpace(req.CleanupConfirmed)
		if confirmedName == "" {
			confirmedName = strings.TrimSpace(req.ConfirmName)
		}
		if liveCleanup && (confirmedName == "" || strings.TrimSpace(req.Reason) == "") {
			response.Fail(c, errx.Validation("实时清理需输入应用名确认并填写清理依据"))
			return
		}
		input.CleanupArgoEnvIDs, input.CleanupGitEnvIDs = req.CleanupArgoEnvIDs, req.CleanupGitEnvIDs
		input.CleanupConfirmed, input.Reason = confirmedName, req.Reason
		input.DestroyWorkload, input.ConfirmName = req.DestroyWorkload, req.ConfirmName
	}
	if err := h.svc.Delete(c.Request.Context(), c.Param("id"), input); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ManagedArgoApps
//
//	@Summary		应用在管 ArgoCD 清单
//	@Description	仅返回数据库已保存的历史清理清单、清理阶段与确认摘要；无历史清单时返回空列表，不访问 ArgoCD。
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"应用 ID（UUID）"
//	@Success		200		{object}	response.Envelope{data=service.ApplicationDeletionPreview}	"成功"
//	@Failure		409		{object}	response.ErrorEnvelope	"历史归属证据不完整"
//	@Failure		401		{object}	response.ErrorEnvelope							"未认证"
//	@Failure		404		{object}	response.ErrorEnvelope							"应用不存在"
//	@Router			/api/v1/applications/{id}/managed-argo-apps [get]
func (h *ApplicationHandler) ManagedArgoApps(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	apps, err := h.svc.ManagedArgoApplications(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, apps)
}

// LiveCleanupTargets
//
//	@Summary		应用实时清理目标预览
//	@Description	按当前 GitOps 绑定推导删除时可同步清理的环境目标（ArgoCD 应用 + values 目录）；接管/历史清单应用返回 blocked，不访问 ArgoCD。
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string														true	"应用 ID（UUID）"
//	@Success		200		{object}	response.Envelope{data=service.LiveCleanupPreview}			"成功"
//	@Failure		401		{object}	response.ErrorEnvelope										"未认证"
//	@Failure		404		{object}	response.ErrorEnvelope										"应用不存在"
//	@Router			/api/v1/applications/{id}/live-cleanup-targets [get]
func (h *ApplicationHandler) LiveCleanupTargets(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	preview, err := h.svc.LiveCleanupTargets(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, preview)
}

// RuntimeConfigs
//
//	@Summary		应用实际运行配置
//	@Description	按部署位置读取集群 Deployment 的实际副本数与资源限制(只读运维视角,与 GitOps 期望配置并排展示、互不替代)
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string								true	"应用 ID（UUID）"
//	@Success		200		{object}	response.Envelope{data=[]service.ApplicationRuntimeConfig}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/runtime-config [get]
func (h *ApplicationHandler) RuntimeConfigs(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	items, err := h.svc.RuntimeConfigs(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// ListImages
//
//	@Summary		应用镜像 Tag 列表
//	@Description	按应用的 registry_type/registry_url 从 Harbor v2 API 或 Docker Hub 拉取 Tag，按推送时间倒序，默认最多 50 个
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string					true	"应用 ID（UUID）"
//	@Param			limit	query	int						false	"返回数量上限"	default(50)
//	@Success		200		{object}	response.Envelope{data=[]registry.TagInfo}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"应用未配置镜像仓库"
//	@Failure		401		{object}	response.ErrorEnvelope	"镜像仓库认证失败"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用或镜像仓库不存在"
//	@Router			/api/v1/applications/{id}/images [get]
func (h *ApplicationHandler) ListImages(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(registry.DefaultTagLimit)))
	tags, err := h.svc.ListImageTags(c.Request.Context(), c.Param("id"), c.Query("environment_id"), limit)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, tags)
}

// ListMembers
//
//	@Summary		应用成员列表
//	@Description	返回应用成员（含角色）；成员与 admin 可读
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string										true	"应用 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=[]repository.ApplicationMemberView}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/members [get]
func (h *ApplicationHandler) ListMembers(c *gin.Context) {
	user := middleware.GetUser(c)
	members, err := h.members.List(c.Request.Context(), c.Param("id"), user.ID, user.IsAdmin())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, members)
}

// AddMemberRequest 添加应用成员请求
type AddMemberRequest struct {
	UserID string `json:"user_id" binding:"required" example:"<uuid>"`
	Role   string `json:"role" binding:"required" example:"member"`
}

// AddMember
//
//	@Summary		添加应用成员
//	@Description	为应用添加 owner/member 成员；仅应用 owner 与 admin 可操作
//	@Tags			应用
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"应用 ID（UUID）"
//	@Param			request	body		AddMemberRequest							true	"成员信息"
//	@Success		200		{object}	response.Envelope{data=repository.ApplicationMemberView}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅应用 owner 可管理成员"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/members [post]
func (h *ApplicationHandler) AddMember(c *gin.Context) {
	var req AddMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	member, err := h.members.AddMember(c.Request.Context(), c.Param("id"), user.ID, user.IsAdmin(), req.UserID, req.Role)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, member)
}

// RemoveMember
//
//	@Summary		移除应用成员
//	@Description	移除应用成员（软删）；仅应用 owner 与 admin 可操作
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string					true	"应用 ID（UUID）"
//	@Param			userId	path	string					true	"被移除用户 ID（UUID）"
//	@Success		200		{object}	response.Envelope	"成功"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅应用 owner 可管理成员"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/members/{userId} [delete]
func (h *ApplicationHandler) RemoveMember(c *gin.Context) {
	user := middleware.GetUser(c)
	if err := h.members.RemoveMember(c.Request.Context(), c.Param("id"), user.ID, user.IsAdmin(), c.Param("userId")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
