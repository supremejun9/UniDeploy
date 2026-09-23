package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// TokenHandler 个人 API Token（R21）：登录用户管理自己的 token，无新权限点
type TokenHandler struct {
	svc *service.TokenService
}

func NewTokenHandler(svc *service.TokenService) *TokenHandler {
	return &TokenHandler{svc: svc}
}

type createTokenRequest struct {
	Name   string   `json:"name" binding:"required"`
	Scopes []string `json:"scopes" binding:"required"`
	// ExpiresAt 过期时间（RFC3339，可空=永不过期）
	ExpiresAt *time.Time `json:"expires_at"`
}

// Create
//
//	@Summary		创建个人 API Token
//	@Description	生成 API Token；明文仅在本次响应返回一次（unid_ 前缀，服务端只存哈希）
//	@Tags			个人 Token
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		createTokenRequest	true	"Token 参数"
//	@Success		201		{object}	response.Envelope{data=service.TokenCreated}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Router			/api/v1/tokens [post]
func (h *TokenHandler) Create(c *gin.Context) {
	var req createTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	created, err := h.svc.Create(c.Request.Context(), middleware.GetUser(c).ID, service.CreateInput{
		Name:      req.Name,
		Scopes:    req.Scopes,
		ExpiresAt: req.ExpiresAt,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, created)
}

// List
//
//	@Summary		个人 API Token 列表
//	@Description	返回当前用户自己的 token（不含明文与哈希）
//	@Tags			个人 Token
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]model.APIToken}	"成功"
//	@Router			/api/v1/tokens [get]
func (h *TokenHandler) List(c *gin.Context) {
	tokens, err := h.svc.List(c.Request.Context(), middleware.GetUser(c).ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, tokens)
}

// Delete
//
//	@Summary		删除个人 API Token
//	@Description	软删自己的 token（删除即吊销）；仅限本人
//	@Tags			个人 Token
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Token ID"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"Token 不存在"
//	@Router			/api/v1/tokens/{id} [delete]
func (h *TokenHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), middleware.GetUser(c).ID, c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
