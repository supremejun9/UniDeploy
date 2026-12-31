package handler

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

const oauthStateCookie = "unideploy_oauth_state"

// SessionCookieName 引用中间件定义，确保签发与校验两端一致
const SessionCookieName = middleware.SessionCookieName

type AuthHandler struct {
	cfg       *config.Config
	svc       *service.AuthService
	limiter   service.LoginLimiter
	perms     *service.PermissionService
	wsTickets middleware.TicketStore
}

func NewAuthHandler(cfg *config.Config, svc *service.AuthService) *AuthHandler {
	return &AuthHandler{
		cfg: cfg,
		svc: svc,
		// 连续 5 次失败锁定 15 分钟（账号+IP 维度）；默认内存实现，
		// 多副本（REDIS_ADDR 非空）经 SetLoginLimiter 覆盖为 Redis 版
		limiter: service.NewLoginLimiter(5, 15*time.Minute, 15*time.Minute),
	}
}

// SetPermissionService 注入权限服务（可选）：注入后登录/Profile 响应附带 permissions 列表，
// 前端按钮级控制以权限键而非硬编码角色判断（自定义角色用户界面可见性正确）
func (h *AuthHandler) SetPermissionService(p *service.PermissionService) {
	h.perms = p
}

// SetLoginLimiter 覆盖登录限流器（多副本注入 Redis 版，计数跨副本共享）
func (h *AuthHandler) SetLoginLimiter(l service.LoginLimiter) {
	if l != nil {
		h.limiter = l
	}
}

// SetWSTickets 注入 WebSocket 一次性票据存储（必填）：供 /ws-ticket 签发
func (h *AuthHandler) SetWSTickets(s middleware.TicketStore) {
	h.wsTickets = s
}

// permissionsOf 计算当前用户权限列表；未注入权限服务时返回 nil（前端回退内置角色映射）
func (h *AuthHandler) permissionsOf(c *gin.Context, userID string) []string {
	if h.perms == nil {
		return nil
	}
	perms, err := h.perms.PermissionList(c.Request.Context(), userID)
	if err != nil {
		return []string{}
	}
	return perms
}

// isAdminOf 计算用户是否具备管理员有效角色（失败时按非管理员处理，不阻断登录）
func (h *AuthHandler) isAdminOf(c *gin.Context, userID string) bool {
	if h.perms == nil {
		return false
	}
	ok, err := h.perms.IsAdmin(c.Request.Context(), userID)
	if err != nil {
		return false
	}
	return ok
}

// rolesOf 返回用户全部有效角色列表（用于前端多角色场景下的 ops/admin 判定）
func (h *AuthHandler) rolesOf(c *gin.Context, userID string) []string {
	if h.perms == nil {
		return nil
	}
	roles, err := h.perms.EffectiveRoles(c.Request.Context(), userID)
	if err != nil {
		return nil
	}
	return roles
}

type LoginRequest struct {
	Username string `json:"username" binding:"required" example:"admin"`
	Password string `json:"password" binding:"required" example:"admin123"`
}

type PublicConfigResponse struct {
	OAuth2Enabled bool `json:"oauth2_enabled" example:"false"`
}

// Login
//
//	@Summary		用户登录
//	@Description	使用用户名密码登录，返回 JWT Token 与用户信息
//	@Tags			认证
//	@Accept			json
//	@Produce		json
//	@Param			request	body		LoginRequest										true	"登录请求"
//	@Success		200		{object}	response.Envelope{data=service.LoginResult}		"成功"
//	@Failure		400		{object}	response.ErrorEnvelope							"参数校验失败"
//	@Failure		401		{object}	response.ErrorEnvelope							"用户名或密码错误"
//	@Router			/api/v1/login [post]
func (h *AuthHandler) Login(c *gin.Context) {
	var req LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		response.Fail(c, errx.Validation("请输入用户名"))
		return
	}
	// 暴力破解防护：账号+IP 维度限流
	key := service.LoginLimitKey(req.Username, c.ClientIP())
	if allowed, remaining := h.limiter.Allowed(key); !allowed {
		response.Fail(c, errx.TooManyRequests(service.LockedErrorText(remaining)))
		return
	}
	result, err := h.svc.Login(c.Request.Context(), req.Username, req.Password)
	if err != nil {
		if errx.IsUnauthorized(err) {
			h.limiter.Fail(key)
		}
		response.Fail(c, err)
		return
	}
	h.limiter.Reset(key)
	// 会话凭证经 HttpOnly Cookie 下发（JS 不可读，防 XSS 窃取）；响应体不再返回 token
	h.setSessionCookie(c, result.Token)
	response.OK(c, gin.H{
		"user":        result.User,
		"permissions": h.permissionsOf(c, result.User.ID),
		"is_admin":    h.isAdminOf(c, result.User.ID),
		"roles":       h.rolesOf(c, result.User.ID),
	})
}

// cookieSecure 计算当前请求下发 Cookie 的 Secure 属性：
// 若显式配置 COOKIE_SECURE 则以配置为准；否则按请求是否经由 HTTPS 传输
// （直连 TLS / X-Forwarded-Proto=https / FRONTEND_URL 为 https://）动态判定。
func (h *AuthHandler) cookieSecure(c *gin.Context) bool {
	if h.cfg != nil && h.cfg.Server.CookieSecure != nil {
		return *h.cfg.Server.CookieSecure
	}
	if c != nil && c.Request != nil {
		if c.Request.TLS != nil {
			return true
		}
		if proto := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(proto, "https") {
			return true
		}
	}
	if h.cfg != nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.cfg.OAuth2.FrontendURL)), "https://") {
		return true
	}
	return false
}

// setSessionCookie 下发会话 Cookie：HttpOnly + SameSite=Strict（防 CSRF），
// HTTPS 场景或显式 COOKIE_SECURE=true 时追加 Secure；有效期与 JWT TTL 一致
func (h *AuthHandler) setSessionCookie(c *gin.Context, token string) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(SessionCookieName, token, int(h.cfg.JWT.TTL/time.Second), "/",
		"", h.cookieSecure(c), true)
}

// clearSessionCookie 清除会话 Cookie（登出）
func (h *AuthHandler) clearSessionCookie(c *gin.Context) {
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(SessionCookieName, "", -1, "/", "", h.cookieSecure(c), true)
}

// sessionToken 取当前请求的原始会话凭据（Authorization 头优先，其次 Cookie），
// 与鉴权中间件的凭证顺序保持一致
func sessionToken(c *gin.Context) string {
	if header := c.GetHeader("Authorization"); strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}
	token, _ := c.Cookie(SessionCookieName)
	return token
}

// Logout
//
//	@Summary		退出登录
//	@Description	吊销当前会话（jti 进入吊销名单，旧凭据立即 401）并清除会话 Cookie；
//	@Description	其他设备的会话不受影响，全部吊销请修改密码（token_version 递增）
//	@Tags			认证
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		503	{object}	response.ErrorEnvelope	"会话吊销存储不可用"
//	@Router			/api/v1/logout [post]
func (h *AuthHandler) Logout(c *gin.Context) {
	// 吊销失败（吊销存储不可用）时不清 Cookie：客户端可重试，避免「浏览器已登出、
	// 凭据仍可用」的错觉。鉴权链路此时同样 503，不会出现隐式授权
	if err := h.svc.RevokeCurrentToken(c.Request.Context(), sessionToken(c)); err != nil {
		response.Fail(c, err)
		return
	}
	h.clearSessionCookie(c)
	response.OK(c, gin.H{"ok": true})
}

// Refresh
//
//	@Summary		续期当前会话（jti 轮换）
//	@Description	为当前登录用户签发新 JWT 并吊销旧会话标识，旧凭据立即失效；
//	@Description	短效 JWT（默认 8h）下用于长会话保活，须以 Cookie 承载
//	@Tags			认证
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"会话已失效"
//	@Failure		503	{object}	response.ErrorEnvelope	"会话续期存储不可用"
//	@Router			/api/v1/auth/refresh [post]
func (h *AuthHandler) Refresh(c *gin.Context) {
	var remaining time.Duration
	if raw, ok := c.Get(middleware.CtxTokenExpiresAt); ok {
		if exp, ok := raw.(time.Time); ok && !exp.IsZero() {
			remaining = time.Until(exp)
		}
	}
	token, err := h.svc.RefreshSession(c.Request.Context(),
		c.GetString(middleware.CtxUserID), c.GetString(middleware.CtxTokenJTI), remaining)
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.setSessionCookie(c, token)
	response.OK(c, gin.H{"ok": true})
}

// WSTicketResponse WebSocket 一次性连接票据
type WSTicketResponse struct {
	Ticket string `json:"ticket" example:"9f2c..."`
}

// WSTicket
//
//	@Summary		签发 WebSocket 连接票据
//	@Description	为当前登录用户签发 60 秒一次性 WS 连接票据：浏览器 WebSocket 无法携带请求头，
//	@Description	以一次性短票据替代在 URL 中暴露长期 JWT（URL 凭证会进访问日志/浏览器历史）
//	@Tags			认证
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=WSTicketResponse}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope						"未认证"
//	@Failure		403	{object}	response.ErrorEnvelope						"API Token 无权签发"
//	@Router			/api/v1/ws-ticket [get]
func (h *AuthHandler) WSTicket(c *gin.Context) {
	// A4：WS 票据仅面向 JWT 登录态签发。票据负载无 scope 概念，API Token 持票
	// 即可桥接进 WS/SSE 终端（部署/日志/容器 exec），与 TokenScopeGate 的
	// sensitiveReadPrefixes 拒绝互为纵深：此处按 scope 上下文再拒一次
	if len(c.GetStringSlice(middleware.CtxTokenScopes)) > 0 {
		response.Fail(c, errx.Forbidden("当前 Token scope 不足以执行该操作"))
		return
	}
	user := middleware.GetUser(c)
	if h.wsTickets == nil {
		response.Fail(c, errx.Internal("票据服务未初始化"))
		return
	}
	// Redis 票据存储不可用时签发失败 fail-closed（客户端重试），不静默发无效票据。
	// 票据随签发时刻的 token_version 存储，消费端回查校验（改密/吊销后旧票据即拒）
	ticket, err := h.wsTickets.Issue(user.ID, user.Username, user.Role,
		c.GetInt(middleware.CtxTokenVersion), c.GetString(middleware.CtxTokenJTI))
	if err != nil {
		logger.L.Warn("WS 票据签发失败", zap.String("user_id", user.ID), zap.Error(err))
		response.Fail(c, errx.Internal("票据签发失败，请稍后重试"))
		return
	}
	response.OK(c, WSTicketResponse{Ticket: ticket})
}

// Profile
//
//	@Summary		获取当前用户信息
//	@Description	根据 Token 返回当前登录用户详情（含有效权限列表 permissions）
//	@Tags			认证
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=model.User}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope				"未认证或用户不存在"
//	@Router			/api/v1/profile [get]
func (h *AuthHandler) Profile(c *gin.Context) {
	user := middleware.GetUser(c)
	profile, err := h.svc.GetProfile(c.Request.Context(), user.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{
		"user":        profile,
		"permissions": h.permissionsOf(c, profile.ID),
		"is_admin":    h.isAdminOf(c, profile.ID),
		"roles":       h.rolesOf(c, profile.ID),
	})
}

type ChangePasswordRequest struct {
	OldPassword string `json:"old_password" binding:"required" example:"oldPass123"`
	NewPassword string `json:"new_password" binding:"required,min=8,max=64" example:"newPass456"`
}

// ChangePassword
//
//	@Summary		修改当前用户密码
//	@Description	校验旧密码与密码策略（8-64 位，含字母和数字）；成功后吊销该用户全部旧 Token，
//	@Description	新凭证经 HttpOnly 会话 Cookie 下发（浏览器后续请求自动携带）
//	@Tags			认证
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body	ChangePasswordRequest	true	"修改密码请求"
//	@Success		200		{object}	response.Envelope	"成功，新会话已写入 Cookie"
//	@Failure		400		{object}	response.ErrorEnvelope	"旧密码不正确或新密码不满足策略"
//	@Router			/api/v1/profile/password [put]
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	var req ChangePasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	token, err := h.svc.ChangePassword(c.Request.Context(), user.ID, req.OldPassword, req.NewPassword)
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.setSessionCookie(c, token)
	response.OK(c, gin.H{"ok": true})
}

// OAuth2Login
//
//	@Summary		OAuth2 登录跳转
//	@Description	302 重定向到身份提供方（如 Keycloak）授权页，携带防 CSRF 的 state
//	@Tags			认证
//	@Success		302	{string}	string				"重定向到身份提供方"
//	@Failure		503	{object}	response.ErrorEnvelope	"OAuth2 未启用或未配置"
//	@Router			/api/v1/auth/oauth2/login [get]
func (h *AuthHandler) OAuth2Login(c *gin.Context) {
	if !h.svc.OAuth2Enabled() {
		response.Fail(c, errx.ServiceUnavailable("OAuth2 未启用或未配置"))
		return
	}
	state := randomState()
	c.SetCookie(oauthStateCookie, state, int(10*time.Minute/time.Second), "/",
		"", h.cookieSecure(c), true)
	c.Redirect(http.StatusFound, h.svc.OAuth2AuthCodeURL(state))
}

// OAuth2Callback
//
//	@Summary		OAuth2 回调
//	@Description	身份提供方回调：校验 state、交换 Token、同步/创建用户，写入会话 Cookie 后重定向到前端 /oauth2/callback
//	@Tags			认证
//	@Param			code	query		string	true	"授权码"
//	@Param			state	query		string	true	"防 CSRF state"
//	@Success		302		{string}	string	"重定向到前端回调页（会话经 HttpOnly Cookie 下发）"
//	@Failure		302		{string}	string	"失败时重定向到前端回调页（#error=...）"
//	@Router			/api/v1/auth/oauth2/callback [get]
func (h *AuthHandler) OAuth2Callback(c *gin.Context) {
	if !h.svc.OAuth2Enabled() {
		response.Fail(c, errx.ServiceUnavailable("OAuth2 未启用或未配置"))
		return
	}
	frontend := h.cfg.OAuth2.FrontendURL
	stateCookie, err := c.Cookie(oauthStateCookie)
	if err != nil || stateCookie == "" || stateCookie != c.Query("state") {
		c.Redirect(http.StatusFound, frontend+"/oauth2/callback#"+encodeFragment(map[string]string{
			"error": "无效的 OAuth2 state，请重试登录",
		}))
		return
	}
	c.SetCookie(oauthStateCookie, "", -1, "/", "", h.cookieSecure(c), true)
	code := c.Query("code")
	if code == "" {
		c.Redirect(http.StatusFound, frontend+"/oauth2/callback#"+encodeFragment(map[string]string{
			"error": "身份提供方未返回授权码",
		}))
		return
	}
	result, err := h.svc.OAuth2Callback(c.Request.Context(), code)
	if err != nil {
		// 底层错误（IdP 响应/DB 异常）只记日志，重定向 fragment 仅携带通用文案
		logger.L.Warn("OAuth2 回调处理失败", zap.Error(err))
		c.Redirect(http.StatusFound, frontend+"/oauth2/callback#"+encodeFragment(map[string]string{
			"error": "OAuth2 登录失败，请重试或联系管理员",
		}))
		return
	}
	// 会话凭证经 HttpOnly Cookie 下发；URL 不携带用户信息（会留在浏览器历史），前端回调页读 profile
	h.setSessionCookie(c, result.Token)
	c.Redirect(http.StatusFound, frontend+"/oauth2/callback")
}

// PublicConfig
//
//	@Summary		前端公共配置
//	@Description	返回登录页所需的公共配置（是否启用 OAuth2 登录）
//	@Tags			系统
//	@Produce		json
//	@Success		200	{object}	response.Envelope{data=PublicConfigResponse}	"成功"
//	@Router			/api/v1/config [get]
func (h *AuthHandler) PublicConfig(c *gin.Context) {
	response.OK(c, PublicConfigResponse{OAuth2Enabled: h.svc.OAuth2Enabled()})
}

func randomState() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}

func encodeFragment(m map[string]string) string {
	v := url.Values{}
	for k, val := range m {
		v.Set(k, val)
	}
	return v.Encode()
}
