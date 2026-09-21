package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/ldap"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type LDAPHandler struct {
	svc *service.LDAPService
}

func NewLDAPHandler(svc *service.LDAPService) *LDAPHandler {
	return &LDAPHandler{svc: svc}
}

type LDAPConfigRequest struct {
	Enabled           bool   `json:"enabled" example:"true"`
	Host              string `json:"host" example:"ldap.example.com"`
	Port              int    `json:"port" example:"389"`
	UseTLS            bool   `json:"use_tls" example:"false"`
	BaseDN            string `json:"base_dn" example:"dc=example,dc=com"`
	BindDN            string `json:"bind_dn" example:"cn=admin,dc=example,dc=com"`
	BindPassword      string `json:"bind_password" example:"secret"`
	UserFilter        string `json:"user_filter" example:"(uid=%s)"`
	SyncFilter        string `json:"sync_filter" example:"(objectClass=person)"`
	UsernameAttr      string `json:"username_attr" example:"uid"`
	EmailAttr         string `json:"email_attr" example:"mail"`
	SyncIntervalHours int    `json:"sync_interval_hours" example:"24"`
}

// GetConfig
//
//	@Summary		LDAP 配置
//	@Description	返回 LDAP 对接配置
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=ldap.Config}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/settings/ldap [get]
func (h *LDAPHandler) GetConfig(c *gin.Context) {
	cfg, err := h.svc.GetConfig(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cfg)
}

// UpdateConfig
//
//	@Summary		更新 LDAP 配置
//	@Description	保存 LDAP 配置；enabled=true 时会先做连接校验（失败返回 400）
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		LDAPConfigRequest						true	"LDAP 配置"
//	@Success		200		{object}	response.Envelope{data=ldap.Config}		"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"连接校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/ldap [put]
func (h *LDAPHandler) UpdateConfig(c *gin.Context) {
	var req LDAPConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdateConfig(c.Request.Context(), &ldap.Config{
		Enabled:           req.Enabled,
		Host:              req.Host,
		Port:              req.Port,
		UseTLS:            req.UseTLS,
		BaseDN:            req.BaseDN,
		BindDN:            req.BindDN,
		BindPassword:      req.BindPassword,
		UserFilter:        req.UserFilter,
		SyncFilter:        req.SyncFilter,
		UsernameAttr:      req.UsernameAttr,
		EmailAttr:         req.EmailAttr,
		SyncIntervalHours: req.SyncIntervalHours,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// Test
//
//	@Summary		测试 LDAP 连接
//	@Description	使用已保存的配置连接 LDAP 并校验 Bind DN 与用户搜索
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope	"连接成功"
//	@Failure		400	{object}	response.ErrorEnvelope	"未配置或连接失败"
//	@Router			/api/v1/ldap/test [post]
func (h *LDAPHandler) Test(c *gin.Context) {
	if err := h.svc.Test(c.Request.Context(), nil); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "message": "LDAP 连接成功"})
}

// Sync
//
//	@Summary		同步 LDAP 用户
//	@Description	拉取 LDAP 用户并同步到平台（已存在跳过，缺失创建 developer 账号）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=handler.LDAPSyncResult}	"同步完成"
//	@Failure		400	{object}	response.ErrorEnvelope	"LDAP 未启用"
//	@Failure		503	{object}	response.ErrorEnvelope	"LDAP 不可达"
//	@Router			/api/v1/ldap/sync [post]
func (h *LDAPHandler) Sync(c *gin.Context) {
	created, skipped, err := h.svc.SyncUsers(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, LDAPSyncResult{Created: created, Skipped: skipped})
}

// LDAPSyncResult LDAP 同步结果
type LDAPSyncResult struct {
	Created int `json:"created"`
	Skipped int `json:"skipped"`
}

// ListLDAPUsers
//
//	@Summary		LDAP 用户列表
//	@Description	列出 LDAP 中的用户及平台同步状态（provisioned）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]handler.LDAPUserView}	"成功"
//	@Failure		400	{object}	response.ErrorEnvelope	"LDAP 未启用"
//	@Router			/api/v1/ldap/users [get]
func (h *LDAPHandler) ListLDAPUsers(c *gin.Context) {
	users, err := h.svc.ListLDAPUsers(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, users)
}

// LDAPUserView LDAP 用户视图
type LDAPUserView struct {
	Username    string `json:"username"`
	Email       string `json:"email"`
	DN          string `json:"dn"`
	Provisioned bool   `json:"provisioned"`
}
