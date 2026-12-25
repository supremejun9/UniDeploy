package handler

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type BuildCredentialHandler struct {
	svc *service.BuildCredentialService
}

func NewBuildCredentialHandler(svc *service.BuildCredentialService) *BuildCredentialHandler {
	return &BuildCredentialHandler{svc: svc}
}

type CreateBuildCredentialRequest struct {
	Name      string     `json:"name" binding:"required" example:"nexus-maven"`
	Type      string     `json:"type" binding:"required" example:"maven_settings"`
	Secret    string     `json:"secret" binding:"required" example:"<settings>...</settings>"`
	Host      string     `json:"host" example:"gitlab.example.com"`
	Remarks   string     `json:"remarks" example:"公司 Nexus 私服账号"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type UpdateBuildCredentialRequest struct {
	Name      *string    `json:"name" example:"nexus-maven"`
	Type      *string    `json:"type" example:"maven_settings"`
	Secret    *string    `json:"secret" example:"<settings>...</settings>"`
	Host      *string    `json:"host" example:"gitlab.example.com"`
	Remarks   *string    `json:"remarks" example:"公司 Nexus 私服账号"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// List
//
//	@Summary	构建凭证列表
//	@Description	返回 Native 构建凭证列表（Secret 不回显）
//	@Tags		构建凭证
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]model.BuildCredential}	"成功"
//	@Failure	403	{object}	response.ErrorEnvelope	"需要 settings:manage 权限"
//	@Router		/api/v1/settings/build-credentials [get]
func (h *BuildCredentialHandler) List(c *gin.Context) {
	creds, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, creds)
}

// Create
//
//	@Summary	创建构建凭证
//	@Description	新增 Native 构建凭证（Maven settings.xml / NPM .npmrc / Git 令牌），内容加密存储
//	@Tags		构建凭证
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		request	body		CreateBuildCredentialRequest							true	"凭证信息"
//	@Success	201		{object}	response.Envelope{data=model.BuildCredential}	"创建成功"
//	@Failure	400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure	409		{object}	response.ErrorEnvelope	"凭证名称已存在"
//	@Router		/api/v1/settings/build-credentials [post]
func (h *BuildCredentialHandler) Create(c *gin.Context) {
	var req CreateBuildCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	cred, err := h.svc.Create(c.Request.Context(), service.SaveBuildCredentialInput{
		Name:      req.Name,
		Type:      req.Type,
		Secret:    req.Secret,
		Host:      req.Host,
		Remarks:   req.Remarks,
		ExpiresAt: req.ExpiresAt,
	}, c.GetString(middleware.CtxUserID))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, cred)
}

// Update
//
//	@Summary	更新构建凭证
//	@Description	部分更新构建凭证；secret 留空表示沿用已保存值
//	@Tags		构建凭证
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id		path		string												true	"凭证 ID（UUID）"
//	@Param		request	body		UpdateBuildCredentialRequest							true	"更新字段"
//	@Success	200		{object}	response.Envelope{data=model.BuildCredential}	"成功"
//	@Failure	404		{object}	response.ErrorEnvelope	"凭证不存在"
//	@Router		/api/v1/settings/build-credentials/{id} [put]
func (h *BuildCredentialHandler) Update(c *gin.Context) {
	rawBody, err := c.GetRawData()
	if err != nil {
		response.Fail(c, errx.Validation("请求体读取失败"))
		return
	}
	var req UpdateBuildCredentialRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(rawBody, &rawFields)
	clearExpires := false
	if v, ok := rawFields["expires_at"]; ok && strings.TrimSpace(string(v)) == "null" {
		clearExpires = true
	}
	cred, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateBuildCredentialInput{
		Name:           req.Name,
		Type:           req.Type,
		Secret:         req.Secret,
		Host:           req.Host,
		Remarks:        req.Remarks,
		ExpiresAt:      req.ExpiresAt,
		ClearExpiresAt: clearExpires,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cred)
}

// Delete
//
//	@Summary	删除构建凭证
//	@Description	删除 Native 构建凭证；已被流水线绑定时拒绝删除
//	@Tags		构建凭证
//	@Produce	json
//	@Security	BearerAuth
//	@Param		id	path		string					true	"凭证 ID（UUID）"
//	@Success	200	{object}	response.Envelope	"成功"
//	@Failure	409	{object}	response.ErrorEnvelope	"凭证已被流水线绑定"
//	@Router		/api/v1/settings/build-credentials/{id} [delete]
func (h *BuildCredentialHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ListOptions
//
//	@Summary	构建凭证轻量选项
//	@Description	返回流水线配置凭证下拉的轻量选项（不含 Secret）；登录用户可读
//	@Tags		构建凭证
//	@Produce	json
//	@Security	BearerAuth
//	@Success	200	{object}	response.Envelope{data=[]service.BuildCredentialOption}	"成功"
//	@Router		/api/v1/settings/build-credential-options [get]
func (h *BuildCredentialHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}

// References GET /api/v1/settings/build-credentials/:id/references
func (h *BuildCredentialHandler) References(c *gin.Context) {
	res, err := h.svc.ListReferences(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
