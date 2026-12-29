package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type PipelineTemplateHandler struct {
	svc     *service.PipelineTemplateService
	members *service.ApplicationMemberService
}

func NewPipelineTemplateHandler(
	svc *service.PipelineTemplateService,
	members *service.ApplicationMemberService,
) *PipelineTemplateHandler {
	return &PipelineTemplateHandler{
		svc:     svc,
		members: members,
	}
}

type CreatePipelineTemplateRequest struct {
	Name          string                       `json:"name" binding:"required"`
	Scene         string                       `json:"scene"`
	TargetEnvType string                       `json:"target_env_type"`
	Description   string                       `json:"description"`
	Nodes         []model.PipelineTemplateNode `json:"nodes" binding:"required"`
	IsActive      *bool                        `json:"is_active"`
}

type UpdatePipelineTemplateRequest struct {
	Name          *string                       `json:"name"`
	Scene         *string                       `json:"scene"`
	TargetEnvType *string                       `json:"target_env_type"`
	Description   *string                       `json:"description"`
	Nodes         *[]model.PipelineTemplateNode `json:"nodes"`
	IsActive      *bool                         `json:"is_active"`
}

type ClonePipelineTemplateRequest struct {
	Name string `json:"name"`
}

type ApplyPipelineTemplateRequest struct {
	TemplateID string `json:"template_id" binding:"required"`
}

type SaveAsPipelineTemplateRequest struct {
	Name          string `json:"name" binding:"required"`
	Scene         string `json:"scene"`
	TargetEnvType string `json:"target_env_type"`
	Description   string `json:"description"`
}

type BatchApplyPipelineTemplateRequest struct {
	EnvID               string   `json:"env_id" binding:"required"`
	ApplicationIDs      []string `json:"application_ids" binding:"required,min=1"`
	OverwriteCustomized bool     `json:"overwrite_customized"`
	PreserveAppConfig   *bool    `json:"preserve_app_config"`
}

func (h *PipelineTemplateHandler) List(c *gin.Context) {
	list, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, list)
}

func (h *PipelineTemplateHandler) ListOptions(c *gin.Context) {
	list, err := h.svc.ListOptions(c.Request.Context(), c.Query("env_type"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, list)
}

func (h *PipelineTemplateHandler) Create(c *gin.Context) {
	var req CreatePipelineTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	tmpl, err := h.svc.Create(c.Request.Context(), service.SavePipelineTemplateInput{
		Name:          req.Name,
		Scene:         req.Scene,
		TargetEnvType: req.TargetEnvType,
		Description:   req.Description,
		Nodes:         req.Nodes,
		IsActive:      req.IsActive,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, tmpl)
}

func (h *PipelineTemplateHandler) Update(c *gin.Context) {
	var req UpdatePipelineTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	tmpl, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdatePipelineTemplateInput{
		Name:          req.Name,
		Scene:         req.Scene,
		TargetEnvType: req.TargetEnvType,
		Description:   req.Description,
		Nodes:         req.Nodes,
		IsActive:      req.IsActive,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, tmpl)
}

func (h *PipelineTemplateHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

func (h *PipelineTemplateHandler) Clone(c *gin.Context) {
	var req ClonePipelineTemplateRequest
	_ = c.ShouldBindJSON(&req)
	tmpl, err := h.svc.Clone(c.Request.Context(), c.Param("id"), req.Name, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, tmpl)
}

func (h *PipelineTemplateHandler) ApplyTemplate(c *gin.Context) {
	pipelineID := c.Param("id")
	if h.members != nil {
		user := middleware.GetUser(c)
		if err := h.members.RequirePipelineVisible(c.Request.Context(), pipelineID, user.ID, user.IsAdmin()); err != nil {
			response.Fail(c, err)
			return
		}
	}
	var req ApplyPipelineTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	res, err := h.svc.ApplyTemplate(c.Request.Context(), pipelineID, req.TemplateID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *PipelineTemplateHandler) SaveAsTemplate(c *gin.Context) {
	var req SaveAsPipelineTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	tmpl, err := h.svc.SaveAsTemplate(c.Request.Context(), c.Param("id"), service.SaveAsTemplateInput{
		Name:          req.Name,
		Scene:         req.Scene,
		TargetEnvType: req.TargetEnvType,
		Description:   req.Description,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, tmpl)
}

func (h *PipelineTemplateHandler) BatchTargets(c *gin.Context) {
	envID := c.Query("env_id")
	if envID == "" {
		response.Fail(c, errx.Validation("env_id 不能为空"))
		return
	}
	res, err := h.svc.BatchTargets(c.Request.Context(), c.Param("id"), envID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *PipelineTemplateHandler) BatchApply(c *gin.Context) {
	var req BatchApplyPipelineTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	res, err := h.svc.BatchApply(c.Request.Context(), c.Param("id"), service.BatchApplyTemplateInput{
		EnvID:               req.EnvID,
		ApplicationIDs:      req.ApplicationIDs,
		OverwriteCustomized: req.OverwriteCustomized,
		PreserveAppConfig:   req.PreserveAppConfig,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
