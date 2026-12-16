package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

const (
	CtxUserID   = "auth.userID"
	CtxUsername = "auth.username"
	CtxUserRole = "auth.role"
	// CtxTokenScopes API Token 的 scope 列表（JWT 登录请求该值为空，R21）
	CtxTokenScopes = "auth.tokenScopes"
	// CtxTokenVersion JWT 签发时的用户 token_version（A4：签发 WS 票据时随票据存储，
	// 消费端回查校验；API Token 路径不设置——票据签发对 API Token 直接拒绝）
	CtxTokenVersion = "auth.tokenVersion"
	// CtxTokenJTI JWT 会话标识：登吊销名单按 jti 逐会话撤销（token_version 负责全局撤销）；
	// WS 票据负载携带该值，消费端一致回查
	CtxTokenJTI = "auth.tokenJTI"
)

type CurrentUser struct {
	ID       string
	Username string
	Role     string
}

// UserValidator Token 签名有效后的用户有效性回查（吊销/删除即拒）
type UserValidator interface {
	ValidateTokenUser(ctx context.Context, userID string, tokenVersion int) (username string, role string, err error)
}

// TokenPrincipal API Token 认证成功后的主体信息（R21）
type TokenPrincipal struct {
	UserID   string
	Username string
	Role     string
	Scopes   []string
	TokenID  string
	// Prefix 明文前缀（unid_+8 字符），用于审计与日志识别
	TokenPrefix string
	// FirstUse 创建后的首次使用（审计防刷量：仅首次记录）
	FirstUse bool
}

// TokenAuthenticator API Token 认证器：查表校验 + 使用记录（R21）
type TokenAuthenticator interface {
	AuthenticateToken(ctx context.Context, token string) (TokenPrincipal, error)
	// RecordUse 记录一次使用（更新 last_used_at；首次使用写审计），
	// 实现方须异步安全：失败只记日志，不影响业务请求
	RecordUse(ctx context.Context, principal TokenPrincipal, ip string, requestID string)
}

// SessionCookieName 登录会话 Cookie：JWT 经 HttpOnly Cookie 下发，
// JS 不可读（防 XSS 窃取）；集成测试/CLI 可改用 Authorization 头
const SessionCookieName = "unideploy_token"

// Auth JWT/API Token 认证中间件。sessions 可选：启用后每个 JWT 请求回查
// 会话吊销名单（登出即时失效）；未启用（单测/旧装配）时仅 token_version 全局吊销生效
func Auth(m *jwtx.Manager, validator UserValidator, tokens TokenAuthenticator, sessions ...SessionStore) gin.HandlerFunc {
	store := firstSessionStore(sessions)
	return func(c *gin.Context) {
		// 凭证顺序：Authorization 头（非浏览器客户端）→ 会话 Cookie（浏览器）
		header := c.GetHeader("Authorization")
		token := ""
		if strings.HasPrefix(header, "Bearer ") {
			token = strings.TrimPrefix(header, "Bearer ")
		} else {
			token, _ = c.Cookie(SessionCookieName)
		}
		if token == "" {
			response.Fail(c, errx.Unauthorized("缺少认证凭证"))
			return
		}
		// API Token（unid_ 前缀，R21）：查表认证路径，绕过 JWT token_version，
		// 保留用户禁用检查；scope 由 TokenScopeGate 中间件在路由层执行
		if tokens != nil && strings.HasPrefix(token, model.TokenPrefix) {
			principal, err := tokens.AuthenticateToken(c.Request.Context(), token)
			if err != nil {
				response.Fail(c, err)
				return
			}
			c.Set(CtxUserID, principal.UserID)
			c.Set(CtxUsername, principal.Username)
			c.Set(CtxUserRole, principal.Role)
			c.Set(CtxTokenScopes, principal.Scopes)
			// 使用记录（last_used_at + 首次使用审计）异步写入，不阻塞请求
			ip := c.ClientIP()
			requestID := c.GetString("request_id")
			go func(p TokenPrincipal) {
				defer func() {
					if r := recover(); r != nil {
						logger.L.Error("token 使用记录 panic", zap.Any("panic", r))
					}
				}()
				tokens.RecordUse(context.Background(), p, ip, requestID)
			}(principal)
			c.Next()
			return
		}
		claims, ok := parseBearer(c, m, token)
		if !ok {
			return
		}
		if !checkTokenUser(c, validator, claims) {
			return
		}
		if !checkSessionRevoked(c, store, claims.ID) {
			return
		}
		setAuthContext(c, claims)
		c.Next()
	}
}

// firstSessionStore 取可选会话存储（多参数为装配兼容；仅第一个生效）
func firstSessionStore(sessions []SessionStore) SessionStore {
	if len(sessions) > 0 {
		return sessions[0]
	}
	return nil
}

// checkSessionRevoked 回查 jti 吊销名单：已撤销 401；存储故障 503 fail-closed
// （缓存不可用时宁拒勿放——否则登出后旧会话仍可继续访问）
func checkSessionRevoked(c *gin.Context, store SessionStore, jti string) bool {
	if store == nil || jti == "" {
		return true
	}
	revoked, err := store.IsRevoked(c.Request.Context(), jti)
	if err != nil {
		response.Fail(c, errx.ServiceUnavailableDetail("会话状态校验失败，请稍后重试", err))
		return false
	}
	if revoked {
		response.Fail(c, errx.Unauthorized("会话已登出，请重新登录"))
		return false
	}
	return true
}

// TokenScopeGate API Token scope 准入门（R21）：
// JWT 登录请求（无 scope 上下文）不受限；API Token 请求按两档 scope 放行：
//   - read：业务只读 GET（5.1 收敛：管理面/合规面 GET 对 API Token 一律拒绝，
//     见 sensitiveReadPrefixes——用户/审计/凭证/系统设置不应经自动化 token 触达）
//   - deploy：部署提交 / 回滚 / 审批操作（POST）
//
// 其余写操作（PUT/DELETE/其他 POST）对 API Token 一律 403（最小权限默认拒绝）。
// 用户角色权限仍由既有 perm.Require 检查，scope 是其之上的第二道门
func TokenScopeGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		scopes := c.GetStringSlice(CtxTokenScopes)
		if len(scopes) == 0 {
			c.Next()
			return
		}
		allowed := false
		if c.Request.Method == http.MethodGet {
			allowed = hasScope(scopes, model.TokenScopeRead) && !isSensitiveReadPath(c.FullPath())
		} else if isDeployScopeRoute(c.Request.Method, c.FullPath()) {
			allowed = hasScope(scopes, model.TokenScopeDeploy)
		}
		if !allowed {
			response.Fail(c, errx.Forbidden("当前 Token scope 不足以执行该操作"))
			return
		}
		c.Next()
	}
}

// sensitiveReadPrefixes API Token 不可触达的管理面/合规面 GET 前缀（5.1）：
// 用户、角色、审计、系统设置（含 LDAP/Jenkins/构建凭证）、制品库凭证、Token 管理。
// 有意不新增「管理 scope」——API Token 面向自动化集成，管理操作应经人登入执行
var sensitiveReadPrefixes = []string{
	"/api/v1/users",
	"/api/v1/roles",
	"/api/v1/settings",
	// LDAP 用户列表是顶层别名路由（router.go /ldap/users），与 settings 同级敏感
	"/api/v1/ldap",
	"/api/v1/audit-logs",
	"/api/v1/credentials",
	"/api/v1/tokens",
	// A4：ws-ticket 是进入 WS/SSE 终端的凭证铸造点，票据本身无 scope 概念，
	// API Token（read/deploy 任一 scope）一律不得签发
	"/api/v1/ws-ticket",
}

func isSensitiveReadPath(fullPath string) bool {
	for _, prefix := range sensitiveReadPrefixes {
		if strings.HasPrefix(fullPath, prefix) {
			return true
		}
	}
	return false
}

// isDeployScopeRoute deploy scope 允许的写路由（FullPath 为路由模板）
func isDeployScopeRoute(method string, path string) bool {
	if method != http.MethodPost {
		return false
	}
	switch path {
	case "/api/v1/deployments",
		"/api/v1/deployments/:id/rollback",
		"/api/v1/deployments/:id/approval/approve",
		"/api/v1/deployments/:id/approval/reject":
		return true
	}
	return false
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// AuthWS WebSocket 握手专用认证：浏览器 WebSocket 无法自定义请求头。
// 凭证顺序：1) Authorization 头（服务端客户端/集成测试）；
// 2) ticket 查询参数（浏览器 WS 两步握手：先调 /ws-ticket 换一次性票据）。
// 不再接受 URL 中的长期 JWT——URL 凭证会泄漏到访问日志/代理/浏览器历史
// AuthWS 同 Auth：sessions 可选，启用后 JWT 头与票据负载的 jti 均回查吊销名单
func AuthWS(m *jwtx.Manager, validator UserValidator, tickets TicketStore, sessions ...SessionStore) gin.HandlerFunc {
	store := firstSessionStore(sessions)
	return func(c *gin.Context) {
		if header := c.GetHeader("Authorization"); strings.HasPrefix(header, "Bearer ") {
			claims, ok := parseBearer(c, m, strings.TrimPrefix(header, "Bearer "))
			if !ok {
				return
			}
			if !checkTokenUser(c, validator, claims) {
				return
			}
			if !checkSessionRevoked(c, store, claims.ID) {
				return
			}
			setAuthContext(c, claims)
			c.Next()
			return
		}
		if t := c.Query("ticket"); t != "" {
			if tickets == nil {
				response.Fail(c, errx.Unauthorized("票据服务未初始化"))
				return
			}
			userID, _, _, tokenVersion, jti, ok := tickets.Consume(t)
			if !ok {
				response.Fail(c, errx.Unauthorized("连接票据无效或已过期，请重新获取"))
				return
			}
			// A4：票据负载中的用户名/角色是签发时刻的快照，不可信——
			// 消费端必须回查：禁用/删除/token_version 递增即拒，
			// 并以回查到的最新用户名与角色注入上下文（防签发后角色变更残留旧权限）。
			// validator 不可用视为无法重新鉴权，fail-closed 拒绝握手
			if validator == nil {
				response.Fail(c, errx.Unauthorized("连接票据无效或已过期，请重新获取"))
				return
			}
			// 透传 validator 错误：用户不存在/版本不符 401，存储故障 503
			//（E5 发现 43：存储故障不得伪装成票据失效）
			username, role, err := validator.ValidateTokenUser(c.Request.Context(), userID, tokenVersion)
			if err != nil {
				response.Fail(c, err)
				return
			}
			// 票据签发后用户可能已登出：jti 吊销即拒，与 JWT 头路径一致校验
			if !checkSessionRevoked(c, store, jti) {
				return
			}
			c.Set(CtxUserID, userID)
			c.Set(CtxUsername, username)
			c.Set(CtxUserRole, role)
			c.Next()
			return
		}
		response.Fail(c, errx.Unauthorized("缺少认证凭证"))
	}
}

func parseBearer(c *gin.Context, m *jwtx.Manager, token string) (*jwtx.Claims, bool) {
	if token == "" {
		response.Fail(c, errx.Unauthorized("缺少认证凭证"))
		return nil, false
	}
	claims, err := m.Parse(token)
	if err != nil {
		response.Fail(c, errx.Unauthorized("Token 无效或已过期"))
		return nil, false
	}
	return claims, true
}

// checkTokenUser 回查用户存在性与 Token 版本（吊销语义），失败时已写入响应。
// 透传 validator 错误：认证失败 401、存储故障 503（E5 发现 43，
// 存储故障伪装成「Token 无效或已过期」会误导客户端重登录与监控归因）
func checkTokenUser(c *gin.Context, validator UserValidator, claims *jwtx.Claims) bool {
	if validator == nil {
		return true
	}
	username, role, err := validator.ValidateTokenUser(c.Request.Context(), claims.UserID, claims.TokenVersion)
	if err != nil {
		response.Fail(c, err)
		return false
	}
	claims.Username = username
	claims.Role = role
	return true
}

func setAuthContext(c *gin.Context, claims *jwtx.Claims) {
	c.Set(CtxUserID, claims.UserID)
	c.Set(CtxUsername, claims.Username)
	c.Set(CtxUserRole, claims.Role)
	// A4：token_version 随上下文携带，供 WS 票据签发端写入票据负载
	c.Set(CtxTokenVersion, claims.TokenVersion)
	c.Set(CtxTokenJTI, claims.ID)
}

func GetUser(c *gin.Context) CurrentUser {
	return CurrentUser{
		ID:       c.GetString(CtxUserID),
		Username: c.GetString(CtxUsername),
		Role:     c.GetString(CtxUserRole),
	}
}

func RequireRoles(roles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		role := c.GetString(CtxUserRole)
		for _, allowed := range roles {
			if role == allowed {
				c.Next()
				return
			}
		}
		response.Fail(c, errx.Forbidden("当前角色无权执行该操作"))
	}
}
