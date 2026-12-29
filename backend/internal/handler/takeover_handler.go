package handler

import (
	"fmt"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type TakeoverHandler struct {
	svc *service.TakeoverService
}

func NewTakeoverHandler(svc *service.TakeoverService) *TakeoverHandler {
	return &TakeoverHandler{svc: svc}
}

// RegisterApplication
//
//	@Summary		核验接管登记
//	@Description	管理员按原接管任务、环境与对象证据补登记或核对历史登记，不改写外部资源。
//	@Tags			存量接管
//	@Produce		json
//	@Security		BearerAuth
//	@Param			itemID	path		string	true	"任务明细 ID"
//	@Success		200	{object}	response.Envelope{data=model.Application}
//	@Failure		403	{object}	response.ErrorEnvelope
//	@Failure		404	{object}	response.ErrorEnvelope
//	@Failure		409	{object}	response.ErrorEnvelope
//	@Router			/api/v1/takeover/items/{itemID}/register [post]
func (h *TakeoverHandler) RegisterApplication(c *gin.Context) {
	if !middleware.GetUser(c).IsAdmin() {
		response.Fail(c, errx.Forbidden("仅管理员可补登记接管应用"))
		return
	}
	app, err := h.svc.RegisterApplication(c.Request.Context(), c.Param("itemID"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, app)
}

// SyncItem starts the explicitly confirmed ArgoCD synchronization. Completion
// is reported through the existing task detail polling endpoint.
func (h *TakeoverHandler) SyncItem(c *gin.Context) {
	user := middleware.GetUser(c)
	item, err := h.svc.SyncItem(c.Request.Context(), c.Param("itemID"), user.Role, user.Roles...)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, item)
}

// SyncTaskItems 批量触发接管任务中勾选（或全部待同步）明细的 ArgoCD 同步。
//
//	@Summary		批量同步接管应用
//	@Description	批量触发任务内勾选（或全部待同步/失败）明细的 ArgoCD 同步，后台按受控并发执行，单项失败不阻断其余项
//	@Tags			存量接管
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"任务 ID"
//	@Param			body	body		object	false	"可选：item_ids（空则同步全部待同步/失败项）"
//	@Success		200		{object}	response.Envelope{data=service.SyncTaskResult}
//	@Failure		400		{object}	response.ErrorEnvelope
//	@Failure		403		{object}	response.ErrorEnvelope
//	@Router			/api/v1/takeover/tasks/{id}/sync [post]
func (h *TakeoverHandler) SyncTaskItems(c *gin.Context) {
	var in struct {
		ItemIDs []string `json:"item_ids"`
	}
	_ = c.ShouldBindJSON(&in) // body 可选
	user := middleware.GetUser(c)
	res, err := h.svc.SyncTaskItems(c.Request.Context(), c.Param("id"), in.ItemIDs, user.Role, user.Roles...)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// Scan
//
//	@Summary		扫描存量 Deployment
//	@Description	列出指定环境的全部 Deployment，标记已纳管/被管理状态并匹配通用模板
//	@Tags			存量接管
//	@Produce		json
//	@Security		BearerAuth
//	@Param			env_id	query		string	true	"环境 ID"
//	@Success		200		{object}	response.Envelope
//	@Failure		400		{object}	response.ErrorEnvelope	"参数错误"
//	@Failure		404		{object}	response.ErrorEnvelope	"环境不存在"
//	@Failure		502		{object}	response.ErrorEnvelope	"K8s/ArgoCD 连接失败"
//	@Router			/api/v1/takeover/scan [get]
func (h *TakeoverHandler) Scan(c *gin.Context) {
	envID := c.Query("env_id")
	if envID == "" {
		response.Fail(c, errx.Validation("env_id 不能为空"))
		return
	}
	deployments, err := h.svc.Scan(c.Request.Context(), envID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"env_id":      envID,
		"deployments": deployments,
	})
}

// PreviewRequest 预览存量导入清单请求
type PreviewRequest struct {
	EnvID       string   `json:"env_id" binding:"required"`
	Deployments []string `json:"deployments" binding:"required,min=1"`
}

// Preview
//
//	@Summary		预览存量导入清单
//	@Description	清洗指定工作负载并生成原生 YAML + kustomization.yaml 及 krusty 首同步零差异试渲染结果，不写入
//	@Tags			存量接管
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		PreviewRequest	true	"预览请求"
//	@Success		200		{object}	response.Envelope
//	@Failure		400		{object}	response.ErrorEnvelope	"参数错误"
//	@Failure		404		{object}	response.ErrorEnvelope	"环境或 Deployment 不存在"
//	@Router			/api/v1/takeover/preview [post]
func (h *TakeoverHandler) Preview(c *gin.Context) {
	var req PreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("请求体非法: "+err.Error()))
		return
	}
	operator := middleware.GetUser(c).Username
	previews, err := h.svc.Preview(c.Request.Context(), req.EnvID, req.Deployments, operator)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"previews": previews})
}

// ExecuteRequest 执行接管请求
type ExecuteRequest struct {
	EnvID       string   `json:"env_id" binding:"required"`
	Deployments []string `json:"deployments" binding:"required,min=1"`
	Options     struct {
		AutoSync                   bool              `json:"auto_sync"`
		CreateMR                   bool              `json:"create_mr"`
		CommitMessage              string            `json:"commit_message"`
		Overwrite                  bool              `json:"overwrite"`
		AllowPlaintextSensitiveEnv bool              `json:"allow_plaintext_sensitive_env"`
		TargetContainers           map[string]string `json:"target_containers,omitempty"`
		IncludeServices            *bool             `json:"include_services,omitempty"`
		IncludeIngresses           *bool             `json:"include_ingresses,omitempty"`
	} `json:"options"`
}

// Execute
//
//	@Summary		执行接管
//	@Description	创建异步接管任务：反推 → 渲染验证 → 写入模板仓 → 创建 ArgoCD Application
//	@Tags			存量接管
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		ExecuteRequest	true	"接管请求"
//	@Success		200		{object}	response.Envelope
//	@Failure		400		{object}	response.ErrorEnvelope	"参数错误"
//	@Failure		404		{object}	response.ErrorEnvelope	"环境或 Deployment 不存在"
//	@Router			/api/v1/takeover/execute [post]
func (h *TakeoverHandler) Execute(c *gin.Context) {
	var req ExecuteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("请求体非法: "+err.Error()))
		return
	}
	operator := middleware.GetUser(c)
	task, err := h.svc.Execute(c.Request.Context(), service.ExecuteRequest{
		EnvID:       req.EnvID,
		Deployments: req.Deployments,
		Options: service.ExecuteOptions{
			AutoSync:                   req.Options.AutoSync,
			CreateMR:                   req.Options.CreateMR,
			CommitMessage:              req.Options.CommitMessage,
			Overwrite:                  req.Options.Overwrite,
			AllowPlaintextSensitiveEnv: req.Options.AllowPlaintextSensitiveEnv,
			TargetContainers:           req.Options.TargetContainers,
			IncludeServices:            req.Options.IncludeServices,
			IncludeIngresses:           req.Options.IncludeIngresses,
		},
	}, operator.Username, operator.Role, operator.Roles...)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"task_id":   task.ID,
		"status":    task.Status,
		"total":     task.Total,
		"completed": task.Completed,
	})
}

// GetTask
//
//	@Summary		查询接管任务进度
//	@Description	返回任务状态与每个应用的执行明细（前端轮询）
//	@Tags			存量接管
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"任务 ID"
//	@Success		200	{object}	response.Envelope
//	@Failure		404	{object}	response.ErrorEnvelope	"任务不存在"
//	@Router			/api/v1/takeover/tasks/{id} [get]
func (h *TakeoverHandler) GetTask(c *gin.Context) {
	task, items, err := h.svc.GetTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"task": task, "items": items})
}

// takeoverTaskListResult 接管任务列表统一分页信封（与 deployment/artifact 列表同字段名）
type takeoverTaskListResult struct {
	Items    []model.TakeoverTask `json:"items"`
	Total    int64                `json:"total"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
}

// ListTasks
//
//	@Summary		接管任务列表
//	@Description	分页返回接管任务
//	@Tags			存量接管
//	@Produce		json
//	@Security		BearerAuth
//	@Param			page		query		int		false	"页码（默认 1）"
//	@Param			page_size	query		int		false	"每页数量（默认 20，上限 100）"
//	@Success		200			{object}	response.Envelope{data=handler.takeoverTaskListResult}	"成功"
//	@Router			/api/v1/takeover/tasks [get]
func (h *TakeoverHandler) ListTasks(c *gin.Context) {
	page, pageSize := 1, 20
	if v := c.Query("page"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &page); err != nil || page <= 0 {
			response.Fail(c, errx.Validation("page 非法"))
			return
		}
	}
	if v := c.Query("page_size"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &pageSize); err != nil || pageSize <= 0 || pageSize > 100 {
			response.Fail(c, errx.Validation("page_size 非法"))
			return
		}
	}
	tasks, total, err := h.svc.ListTasks(c.Request.Context(), pageSize, (page-1)*pageSize)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, takeoverTaskListResult{Items: tasks, Total: total, Page: page, PageSize: pageSize})
}

// RetryTask
//
//	@Summary		重试失败项
//	@Description	重试任务中 status=failed 的应用（重跑完整流水线）；include_overwrite_skipped=true 时将模板冲突的 skipped 项以 overwrite 重跑；每任务最多重试 3 次
//	@Tags			存量接管
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string	true	"任务 ID"
//	@Param			body	body		object	false	"可选：include_overwrite_skipped"
//	@Success		200	{object}	response.Envelope
//	@Failure		400	{object}	response.ErrorEnvelope	"任务未结束或无失败项"
//	@Router			/api/v1/takeover/tasks/{id}/retry [post]
func (h *TakeoverHandler) RetryTask(c *gin.Context) {
	var in struct {
		IncludeOverwriteSkipped bool `json:"include_overwrite_skipped"`
	}
	_ = c.ShouldBindJSON(&in) // body 可选
	user := middleware.GetUser(c)
	task, err := h.svc.RetryTask(c.Request.Context(), c.Param("id"), user.Username, user.Role, in.IncludeOverwriteSkipped, user.Roles...)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"task_id":   task.ID,
		"status":    task.Status,
		"total":     task.Total,
		"completed": task.Completed,
		"failed":    task.Failed,
	})
}

// ConfirmCleanup
//
//	@Summary		核验历史接管清理
//	@Description	仅管理员可核验原 ArgoCD 对象与 Git 文件已不存在，留审计并更新平台登记；不发起外部删除。
//	@Tags			存量接管
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			itemID	path		string	true	"任务明细 ID"
//	@Param			body	body		ConfirmArgoReceiptRequest	true	"核验依据"
//	@Success		200	{object}	response.Envelope
//	@Failure		403	{object}	response.ErrorEnvelope
//	@Failure		409	{object}	response.ErrorEnvelope
//	@Router			/api/v1/takeover/items/{itemID}/confirm-cleanup [post]
func (h *TakeoverHandler) ConfirmCleanup(c *gin.Context) {
	var req ConfirmArgoReceiptRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("请填写核验依据"))
		return
	}
	if err := h.svc.ConfirmItemCleanup(c.Request.Context(), c.Param("itemID"), middleware.GetUser(c), req.Reason, c.ClientIP()); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// RegisterTaskFailed
//
//	@Summary		批量补登记
//	@Description	对任务内接管成功但未登记应用管理的明细逐个补登记；单项失败不阻断
//	@Tags			存量接管
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"任务 ID"
//	@Success		200	{object}	response.Envelope
//	@Failure		403	{object}	response.ErrorEnvelope	"非管理员"
//	@Router			/api/v1/takeover/tasks/{id}/register-failed [post]
func (h *TakeoverHandler) RegisterTaskFailed(c *gin.Context) {
	if !middleware.GetUser(c).IsAdmin() {
		response.Fail(c, errx.Forbidden("仅管理员可补登记接管应用"))
		return
	}
	registered, failures, err := h.svc.RegisterTaskFailedRegistrations(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"registered": registered,
		"failures":   failures,
	})
}
