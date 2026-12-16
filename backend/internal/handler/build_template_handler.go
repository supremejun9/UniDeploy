package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type BuildTemplateHandler struct {
	svc *service.BuildTemplateService
}

func NewBuildTemplateHandler(svc *service.BuildTemplateService) *BuildTemplateHandler {
	return &BuildTemplateHandler{svc: svc}
}

type CreateBuildTemplateRequest struct {
	Name         string                     `json:"name" binding:"required" example:"java-springboot"`
	Category     string                     `json:"category" example:"java-springboot"`
	ParamsSchema []model.BuildTemplateParam `json:"params_schema"`
	Content      string                     `json:"content" binding:"required"`
	Remarks      string                     `json:"remarks" example:"内置：Spring Boot 单模块 jar"`
}

type UpdateBuildTemplateRequest struct {
	Name         *string                     `json:"name"`
	Category     *string                     `json:"category"`
	ParamsSchema *[]model.BuildTemplateParam `json:"params_schema"`
	Content      *string                     `json:"content"`
	Remarks      *string                     `json:"remarks"`
}

type PreviewBuildTemplateRequest struct {
	Params map[string]string `json:"params"`
}

// List
//
//	@Summary	构建模板列表
//	@Description	返回平台托管 Dockerfile 模板列表
//	@Tags		构建模板
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]model.BuildTemplate}	"成功"
//	@Failure	403	{object}	response.ErrorEnvelope	"需要 settings:manage 权限"
//	@Router		/api/v1/settings/build-templates [get]
func (h *BuildTemplateHandler) List(c *gin.Context) {
	templates, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, templates)
}

// ListOptions
//
//	@Summary	构建模板下拉选项
//	@Description	应用表单选择平台模板用：id/名称/分类/版本/参数 schema，不含正文
//	@Tags		构建模板
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]service.BuildTemplateOption}	"成功"
//	@Router		/api/v1/settings/build-template-options [get]
func (h *BuildTemplateHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}

// Create
//
//	@Summary	创建构建模板
//	@Description	新增平台托管 Dockerfile 模板（版本从 1 起）
//	@Tags		构建模板
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		request	body		CreateBuildTemplateRequest						true	"模板信息"
//	@Success	201		{object}	response.Envelope{data=model.BuildTemplate}	"创建成功"
//	@Failure	400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure	409		{object}	response.ErrorEnvelope	"模板名称已存在"
//	@Router		/api/v1/settings/build-templates [post]
func (h *BuildTemplateHandler) Create(c *gin.Context) {
	var req CreateBuildTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	tmpl, err := h.svc.Create(c.Request.Context(), service.SaveBuildTemplateInput{
		Name:         req.Name,
		Category:     req.Category,
		ParamsSchema: req.ParamsSchema,
		Content:      req.Content,
		Remarks:      req.Remarks,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, tmpl)
}

// Update
//
//	@Summary	更新构建模板
//	@Description	部分更新模板；内容或参数变更时版本号 +1（应用侧快照感知）
//	@Tags		构建模板
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string											true	"模板 ID（UUID）"
//	@Param		request	body		UpdateBuildTemplateRequest						true	"更新字段"
//	@Success	200		{object}	response.Envelope{data=model.BuildTemplate}	"成功"
//	@Failure	404		{object}	response.ErrorEnvelope	"构建模板不存在"
//	@Router		/api/v1/settings/build-templates/{id} [put]
func (h *BuildTemplateHandler) Update(c *gin.Context) {
	var req UpdateBuildTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	tmpl, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateBuildTemplateInput{
		Name:         req.Name,
		Category:     req.Category,
		ParamsSchema: req.ParamsSchema,
		Content:      req.Content,
		Remarks:      req.Remarks,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, tmpl)
}

// Delete
//
//	@Summary	删除构建模板
//	@Description	删除模板；内置模板与被应用绑定的模板拒绝删除
//	@Tags		构建模板
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string					true	"模板 ID（UUID）"
//	@Success	200	{object}	response.Envelope	"成功"
//	@Failure	409	{object}	response.ErrorEnvelope	"模板不可删除"
//	@Router		/api/v1/settings/build-templates/{id} [delete]
func (h *BuildTemplateHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ListVersions
//
//	@Summary	构建模板版本历史
//	@Description	返回模板各版本不可变快照（正文与参数 schema，新版本在前）
//	@Tags		构建模板
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string													true	"模板 ID（UUID）"
//	@Success	200	{object}	response.Envelope{data=[]model.BuildTemplateVersion}	"成功"
//	@Failure	404	{object}	response.ErrorEnvelope									"构建模板不存在"
//	@Router		/api/v1/settings/build-templates/{id}/versions [get]
func (h *BuildTemplateHandler) ListVersions(c *gin.Context) {
	versions, err := h.svc.ListVersions(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, versions)
}

// Preview
//
//	@Summary	模板试渲染预览
//	@Description	按参数校验模板并返回将注入的 build-arg 键值
//	@Tags		构建模板
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string											true	"模板 ID（UUID）"
//	@Param		request	body		PreviewBuildTemplateRequest						true	"参数"
//	@Success	200		{object}	response.Envelope{data=service.TemplatePreview}	"成功"
//	@Failure	400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Router		/api/v1/settings/build-templates/{id}/preview [post]
func (h *BuildTemplateHandler) Preview(c *gin.Context) {
	var req PreviewBuildTemplateRequest
	if err := c.ShouldBindJSON(&req); err != nil && err.Error() != "EOF" {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	preview, err := h.svc.Preview(c.Request.Context(), c.Param("id"), req.Params)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, preview)
}
