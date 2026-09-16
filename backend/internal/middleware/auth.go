package middleware

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/response"
)

const (
	CtxUserID   = "auth.userID"
	CtxUsername = "auth.username"
	CtxUserRole = "auth.role"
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

// SessionCookieName 登录会话 Cookie：JWT 经 HttpOnly Cookie 下发，
// JS 不可读（防 XSS 窃取）；集成测试/CLI 可改用 Authorization 头
const SessionCookieName = "unideploy_token"

func Auth(m *jwtx.Manager, validator UserValidator) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 凭证顺序：Authorization 头（非浏览器客户端）→ 会话 Cookie（浏览器）
		token := ""
		if header := c.GetHeader("Authorization"); strings.HasPrefix(header, "Bearer ") {
			token = strings.TrimPrefix(header, "Bearer ")
		} else {
			token, _ = c.Cookie(SessionCookieName)
		}
		claims, ok := parseBearer(c, m, token)
		if !ok {
			return
		}
		if !checkTokenUser(c, validator, claims) {
			return
		}
		setAuthContext(c, claims)
		c.Next()
	}
}

// AuthWS WebSocket 握手专用认证：浏览器 WebSocket 无法自定义请求头。
// 凭证顺序：1) Authorization 头（服务端客户端/集成测试）；
// 2) ticket 查询参数（浏览器 WS 两步握手：先调 /ws-ticket 换一次性票据）。
// 不再接受 URL 中的长期 JWT——URL 凭证会泄漏到访问日志/代理/浏览器历史
func AuthWS(m *jwtx.Manager, validator UserValidator, tickets *WSTicketStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		if header := c.GetHeader("Authorization"); strings.HasPrefix(header, "Bearer ") {
			claims, ok := parseBearer(c, m, strings.TrimPrefix(header, "Bearer "))
			if !ok {
				return
			}
			if !checkTokenUser(c, validator, claims) {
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
			userID, username, role, ok := tickets.Consume(t)
			if !ok {
				response.Fail(c, errx.Unauthorized("连接票据无效或已过期，请重新获取"))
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

// checkTokenUser 回查用户存在性与 Token 版本（吊销语义），失败时已写入响应
func checkTokenUser(c *gin.Context, validator UserValidator, claims *jwtx.Claims) bool {
	if validator == nil {
		return true
	}
	username, role, err := validator.ValidateTokenUser(c.Request.Context(), claims.UserID, claims.TokenVersion)
	if err != nil {
		response.Fail(c, errx.Unauthorized("Token 无效或已过期"))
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
