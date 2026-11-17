package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type BaseImageHandler struct {
	svc *service.BaseImageService
}

func NewBaseImageHandler(svc *service.BaseImageService) *BaseImageHandler {
	return &BaseImageHandler{svc: svc}
}

type CreateBaseImageRequest struct {
	Name     string `json:"name" binding:"required" example:"jdk21-native"`
	ImageRef string `json:"image_ref" binding:"required" example:"harbor.example.com/base/jdk:21"`
	Remarks  string `json:"remarks" example:"JDK 21 原生构建基础镜像"`
}

type UpdateBaseImageRequest struct {
	Name     *string `json:"name" example:"jdk21-native"`
	ImageRef *string `json:"image_ref" example:"harbor.example.com/base/jdk:21"`
	Remarks  *string `json:"remarks" example:"JDK 21 原生构建基础镜像"`
}

// List
//
//	@Summary	基础镜像列表
//	@Description	返回 Native 基础镜像库条目列表
//	@Tags		基础镜像
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]model.BaseImage}	"成功"
//	@Failure	403	{object}	response.ErrorEnvelope	"需要 settings:manage 权限"
//	@Router		/api/v1/settings/base-images [get]
func (h *BaseImageHandler) List(c *gin.Context) {
	images, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, images)
}

// Create
//
//	@Summary	创建基础镜像
//	@Description	新增 Native 基础镜像库条目（名称 + 镜像地址 + 备注）
//	@Tags		基础镜像
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		request	body		CreateBaseImageRequest							true	"镜像信息"
//	@Success	201		{object}	response.Envelope{data=model.BaseImage}	"创建成功"
//	@Failure	400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure	409		{object}	response.ErrorEnvelope	"镜像名称已存在"
//	@Router		/api/v1/settings/base-images [post]
func (h *BaseImageHandler) Create(c *gin.Context) {
	var req CreateBaseImageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	image, err := h.svc.Create(c.Request.Context(), service.SaveBaseImageInput{
		Name:     req.Name,
		ImageRef: req.ImageRef,
		Remarks:  req.Remarks,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, image)
}

// Update
//
//	@Summary	更新基础镜像
//	@Description	部分更新基础镜像库条目
//	@Tags		基础镜像
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string											true	"镜像 ID（UUID）"
//	@Param		request	body		UpdateBaseImageRequest							true	"更新字段"
//	@Success	200		{object}	response.Envelope{data=model.BaseImage}	"成功"
//	@Failure	404		{object}	response.ErrorEnvelope	"基础镜像不存在"
//	@Router		/api/v1/settings/base-images/{id} [put]
func (h *BaseImageHandler) Update(c *gin.Context) {
	var req UpdateBaseImageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	image, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateBaseImageInput{
		Name:     req.Name,
		ImageRef: req.ImageRef,
		Remarks:  req.Remarks,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, image)
}

// Delete
//
//	@Summary	删除基础镜像
//	@Description	删除基础镜像库条目；镜像地址已被流水线引用时拒绝删除
//	@Tags		基础镜像
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string					true	"镜像 ID（UUID）"
//	@Success	200	{object}	response.Envelope	"成功"
//	@Failure	409	{object}	response.ErrorEnvelope	"镜像地址已被流水线引用"
//	@Router		/api/v1/settings/base-images/{id} [delete]
func (h *BaseImageHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ListOptions
//
//	@Summary	基础镜像轻量选项
//	@Description	返回流水线配置基础镜像下拉的轻量选项；登录用户可读
//	@Tags		基础镜像
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]service.BaseImageOption}	"成功"
//	@Router		/api/v1/settings/base-image-options [get]
func (h *BaseImageHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}
