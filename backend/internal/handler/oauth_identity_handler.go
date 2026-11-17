package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type BindOAuthIdentityRequest struct {
	Subject string `json:"subject" binding:"required" example:"f3a1c9e2-6b7d-4c1e-9a55-2d0e8b7c4f10"`
}

// BindOAuthIdentity
//
//	@Summary		绑定 SSO 身份
//	@Description	将当前 OAuth2 身份提供方（issuer 取服务端配置，不可指定）下的 subject 绑定到已有用户；存量账号经此迁移为 SSO 登录。操作入审计
//	@Tags			用户
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string									true	"用户 ID（UUID）"
//	@Param			request	body		BindOAuthIdentityRequest				true	"IdP subject（userinfo 的 sub，或 GitHub 风格数值 id）"
//	@Success		200		{object}	response.Envelope{data=model.UserIdentity}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"无 users:manage 权限"
//	@Failure		404		{object}	response.ErrorEnvelope	"用户不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"subject 已绑定其他账号 / 该用户已绑定本身份提供方"
//	@Failure		503		{object}	response.ErrorEnvelope	"OAuth2 未启用"
//	@Router			/api/v1/users/{id}/oauth-identity [post]
func (h *AuthHandler) BindOAuthIdentity(c *gin.Context) {
	var req BindOAuthIdentityRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	operator := middleware.GetUser(c)
	ident, err := h.svc.BindOAuthIdentity(c.Request.Context(), c.Param("id"), req.Subject, operator.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	c.Set(middleware.CtxAuditDetail, map[string]any{"issuer": ident.Issuer, "subject": ident.Subject})
	response.OK(c, ident)
}

// UnbindOAuthIdentity
//
//	@Summary		解绑 SSO 身份
//	@Description	解除用户在当前 OAuth2 身份提供方下的 SSO 身份绑定；解绑后该外部身份无法再登录此账号。操作入审计
//	@Tags			用户
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string									true	"用户 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.UserIdentity}	"成功（返回被解除的绑定）"
//	@Failure		403	{object}	response.ErrorEnvelope	"无 users:manage 权限"
//	@Failure		404	{object}	response.ErrorEnvelope	"该用户未绑定 SSO 身份"
//	@Failure		503	{object}	response.ErrorEnvelope	"OAuth2 未启用"
//	@Router			/api/v1/users/{id}/oauth-identity [delete]
func (h *AuthHandler) UnbindOAuthIdentity(c *gin.Context) {
	operator := middleware.GetUser(c)
	ident, err := h.svc.UnbindOAuthIdentity(c.Request.Context(), c.Param("id"), operator.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	c.Set(middleware.CtxAuditDetail, map[string]any{"issuer": ident.Issuer, "subject": ident.Subject})
	response.OK(c, ident)
}
