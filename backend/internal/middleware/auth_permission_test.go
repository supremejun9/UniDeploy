package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
	"github.com/unideploy/unideploy/pkg/response"
)

// errRevoked 模拟生产 TokenValidator 的「用户不存在/版本不符」语义：
// 必须是 401 AppError（发现 43 后中间件透传 validator 错误，裸 error 会变 500）
var errRevoked = errx.Unauthorized("用户不存在或已被禁用")

const testJWTSecret = "ut-secret-0123456789abcdef0123456789abcdef"

func newTestJWTManager() *jwtx.Manager {
	return jwtx.NewManager(testJWTSecret, "ut-issuer", 15*time.Minute)
}

// fakeUserValidator 以函数注入方式模拟回查（吊销=返回 error）
type fakeUserValidator func(ctx context.Context, userID string, tokenVersion int) (string, string, error)

func (f fakeUserValidator) ValidateTokenUser(ctx context.Context, userID string, tokenVersion int) (string, string, error) {
	return f(ctx, userID, tokenVersion)
}

type fakeTokenAuthenticator struct {
	principal TokenPrincipal
	err       error
	recordCh  chan TokenPrincipal
}

func (f *fakeTokenAuthenticator) AuthenticateToken(_ context.Context, _ string) (TokenPrincipal, error) {
	return f.principal, f.err
}

func (f *fakeTokenAuthenticator) RecordUse(_ context.Context, p TokenPrincipal, _, _ string) {
	f.recordCh <- p
}

// fakeTicketStore 内存一次性票据（携带签发时 token_version）
type fakeTicketStore struct{ m map[string]wsFakeTicket }

type wsFakeTicket struct {
	userID   string
	username string
	role     string
	version  int
	jti      string
}

func (f *fakeTicketStore) Issue(userID, username, role string, tokenVersion int, jti string) (string, error) {
	t := "tk-" + username + "-" + time.Now().Format("150405.000000000")
	f.m[t] = wsFakeTicket{userID: userID, username: username, role: role, version: tokenVersion, jti: jti}
	return t, nil
}

func (f *fakeTicketStore) Consume(ticket string) (string, string, string, int, string, bool) {
	v, ok := f.m[ticket]
	if !ok {
		return "", "", "", 0, "", false
	}
	delete(f.m, ticket)
	return v.userID, v.username, v.role, v.version, v.jti, true
}

type authProbe struct {
	User   CurrentUser `json:"user"`
	Scopes []string    `json:"scopes"`
	Called bool        `json:"called"`
}

// probeRouter 注册指定方法+路径，挂载给定中间件，终局回显认证上下文
func probeRouter(method, path string, middlewares ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	handlers := append(append([]gin.HandlerFunc{}, middlewares...), func(c *gin.Context) {
		c.JSON(http.StatusOK, authProbe{
			User:   GetUser(c),
			Scopes: c.GetStringSlice(CtxTokenScopes),
			Called: true,
		})
	})
	r.Handle(method, path, handlers...)
	return r
}

func doProbe(t *testing.T, r http.Handler, method, target string, token string, useCookie bool) (*httptest.ResponseRecorder, authProbe) {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	if token != "" {
		if useCookie {
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var probe authProbe
	_ = json.Unmarshal(w.Body.Bytes(), &probe)
	return w, probe
}

func assertStatus(t *testing.T, w *httptest.ResponseRecorder, want int, ctx string) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("%s: 状态码期望 %d 实际 %d body=%s", ctx, want, w.Code, w.Body.String())
	}
}

func assertErrCode(t *testing.T, w *httptest.ResponseRecorder, wantCode int) {
	t.Helper()
	var env response.ErrorEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应非错误信封: %v body=%s", err, w.Body.String())
	}
	if env.Code != wantCode {
		t.Fatalf("错误码期望 %d 实际 %d body=%s", wantCode, env.Code, w.Body.String())
	}
}

// okValidator：仅接受 u1@ver3，其余一律吊销
func okValidator(version int) fakeUserValidator {
	return func(_ context.Context, userID string, tokenVersion int) (string, string, error) {
		if userID == "u1" && tokenVersion == version {
			return "alice", "admin", nil
		}
		return "", "", errRevoked
	}
}

func TestAuthRequiresCredentials(t *testing.T) {
	r := probeRouter(http.MethodGet, "/probe", Auth(newTestJWTManager(), okValidator(3), nil))
	w, _ := doProbe(t, r, http.MethodGet, "/probe", "", false)
	assertStatus(t, w, http.StatusUnauthorized, "无凭证")
	assertErrCode(t, w, 40101)
}

func TestAuthAcceptsValidJWT(t *testing.T) {
	m := newTestJWTManager()
	token, err := m.Generate("u1", "alice", "admin", 3)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	for _, tc := range []struct {
		name   string
		cookie bool
	}{
		{"Authorization头", false},
		{"会话Cookie", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil))
			w, probe := doProbe(t, r, http.MethodGet, "/probe", token, tc.cookie)
			assertStatus(t, w, http.StatusOK, tc.name)
			if !probe.Called || probe.User.ID != "u1" || probe.User.Username != "alice" || probe.User.Role != "admin" {
				t.Fatalf("认证上下文不符: %+v", probe)
			}
		})
	}

	t.Run("回查以服务端角色覆盖claims", func(t *testing.T) {
		// token 里 role=viewer，服务端回查返回 admin：以服务端为准（防旧 claims 提权残留）
		token2, _ := m.Generate("u1", "alice", "viewer", 3)
		r := probeRouter(http.MethodGet, "/probe", Auth(m,
			fakeUserValidator(func(_ context.Context, _ string, _ int) (string, string, error) {
				return "alice", "admin", nil
			}), nil))
		w, probe := doProbe(t, r, http.MethodGet, "/probe", token2, false)
		assertStatus(t, w, http.StatusOK, "服务端角色覆盖")
		if probe.User.Role != "admin" {
			t.Fatalf("应以服务端回查角色为准: %+v", probe.User)
		}
	})
}

func TestAuthRejectsBadJWT(t *testing.T) {
	m := newTestJWTManager()
	t.Run("垃圾token", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil))
		w, _ := doProbe(t, r, http.MethodGet, "/probe", "garbage.token.value", false)
		assertStatus(t, w, http.StatusUnauthorized, "垃圾token")
		assertErrCode(t, w, 40101)
	})
	t.Run("错密钥签名token", func(t *testing.T) {
		other := jwtx.NewManager("another-secret-0123456789abcdef0123", "ut-issuer", 15*time.Minute)
		token, _ := other.Generate("u1", "alice", "admin", 3)
		r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil))
		w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
		assertStatus(t, w, http.StatusUnauthorized, "错密钥")
	})
}

func TestAuthRejectsRevokedUser(t *testing.T) {
	m := newTestJWTManager()
	// 旧 token version=2，当前版本已递增到 3（改密吊销语义）
	token, _ := m.Generate("u1", "alice", "admin", 2)
	r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), nil))
	w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusUnauthorized, "版本吊销")
	assertErrCode(t, w, 40101)
}

// 发现 43：回查存储故障回 503 而非伪装成 token 失效（401）
func TestAuthStorageOutageReturns503(t *testing.T) {
	m := newTestJWTManager()
	outage := fakeUserValidator(func(_ context.Context, _ string, _ int) (string, string, error) {
		return "", "", errx.ServiceUnavailableDetail("认证回查存储不可用", errors.New("dial tcp: connection refused"))
	})
	token, _ := m.Generate("u1", "alice", "admin", 3)
	r := probeRouter(http.MethodGet, "/probe", Auth(m, outage, nil))
	w, _ := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusServiceUnavailable, "Bearer存储故障")
	assertErrCode(t, w, 50301)
}

// 发现 43：WS 票据回查存储故障同样 503，不伪装成票据失效
func TestAuthWSStorageOutageReturns503(t *testing.T) {
	m := newTestJWTManager()
	tickets := &fakeTicketStore{m: map[string]wsFakeTicket{}}
	outage := fakeUserValidator(func(_ context.Context, _ string, _ int) (string, string, error) {
		return "", "", errx.ServiceUnavailableDetail("认证回查存储不可用", errors.New("dial tcp: connection refused"))
	})
	tk, err := tickets.Issue("u7", "ws-user", "viewer", 3, "")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	r := probeRouter(http.MethodGet, "/ws", AuthWS(m, outage, tickets))
	w, _ := doProbe(t, r, http.MethodGet, "/ws?ticket="+tk, "", false)
	assertStatus(t, w, http.StatusServiceUnavailable, "票据存储故障")
	assertErrCode(t, w, 50301)
}

func TestAuthAPITokenPath(t *testing.T) {
	m := newTestJWTManager()
	principal := TokenPrincipal{
		UserID: "u9", Username: "bot", Role: "deployer",
		Scopes: []string{model.TokenScopeRead}, TokenID: "t1", TokenPrefix: "unid_abcd",
	}
	fake := &fakeTokenAuthenticator{principal: principal, recordCh: make(chan TokenPrincipal, 1)}

	t.Run("合法APItoken注入scope上下文并异步记录使用", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), fake))
		w, probe := doProbe(t, r, http.MethodGet, "/probe", model.TokenPrefix+"abcdef12", false)
		assertStatus(t, w, http.StatusOK, "API token")
		if !probe.Called || probe.User.ID != "u9" || probe.User.Role != "deployer" {
			t.Fatalf("API token 上下文不符: %+v", probe)
		}
		if len(probe.Scopes) != 1 || probe.Scopes[0] != model.TokenScopeRead {
			t.Fatalf("scope 上下文不符: %+v", probe.Scopes)
		}
		select {
		case p := <-fake.recordCh:
			if p.TokenID != "t1" {
				t.Fatalf("RecordUse 收到错误主体: %+v", p)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("RecordUse 未被异步调用")
		}
	})

	t.Run("非法APItoken拒绝", func(t *testing.T) {
		// 生产实现（service.TokenService）查表失败返回 errx.Unauthorized
		bad := &fakeTokenAuthenticator{err: errx.Unauthorized("API Token 无效"), recordCh: make(chan TokenPrincipal, 1)}
		r := probeRouter(http.MethodGet, "/probe", Auth(m, okValidator(3), bad))
		w, _ := doProbe(t, r, http.MethodGet, "/probe", model.TokenPrefix+"zzzzzzzz", false)
		assertStatus(t, w, http.StatusUnauthorized, "非法API token")
	})
}

func TestTokenScopeGate(t *testing.T) {
	// scope 白名单匹配的是路由模板（FullPath），带参路由须按 :id 模板注册
	cases := []struct {
		name   string
		scopes []string
		method string
		route  string
		target string
		want   int
	}{
		{"JWT登录请求不受限", nil, http.MethodPost, "/api/v1/deployments", "/api/v1/deployments", http.StatusOK},
		{"read放行GET", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/applications", "/api/v1/applications", http.StatusOK},
		{"read拒绝部署提交", []string{model.TokenScopeRead}, http.MethodPost, "/api/v1/deployments", "/api/v1/deployments", http.StatusForbidden},
		{"deploy放行部署提交", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/deployments", "/api/v1/deployments", http.StatusOK},
		{"deploy放行回滚", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/deployments/:id/rollback", "/api/v1/deployments/d1/rollback", http.StatusOK},
		{"deploy放行审批通过", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/deployments/:id/approval/approve", "/api/v1/deployments/d1/approval/approve", http.StatusOK},
		{"deploy放行审批驳回", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/deployments/:id/approval/reject", "/api/v1/deployments/d1/approval/reject", http.StatusOK},
		{"deploy拒绝非白名单POST", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/applications", "/api/v1/applications", http.StatusForbidden},
		{"deploy拒绝DELETE", []string{model.TokenScopeDeploy}, http.MethodDelete, "/api/v1/applications/:id", "/api/v1/applications/a1", http.StatusForbidden},
		{"deploy拒绝改配置POST", []string{model.TokenScopeDeploy}, http.MethodPost, "/api/v1/applications/:id/sync", "/api/v1/applications/a1/sync", http.StatusForbidden},
		{"双scope放行GET", []string{model.TokenScopeRead, model.TokenScopeDeploy}, http.MethodGet, "/api/v1/applications", "/api/v1/applications", http.StatusOK},
		// 5.1：read scope 收敛——管理面/合规面 GET 对 API Token 一律拒绝
		//（API Token 服务自动化集成，用户/审计/凭证/系统设置属管理面，不应经 token 触达）
		{"read拒绝用户列表", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/users", "/api/v1/users", http.StatusForbidden},
		{"read拒绝审计日志", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/audit-logs", "/api/v1/audit-logs", http.StatusForbidden},
		{"read拒绝审计导出", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/audit-logs/export", "/api/v1/audit-logs/export", http.StatusForbidden},
		{"read拒绝角色列表", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/roles", "/api/v1/roles", http.StatusForbidden},
		{"read拒绝系统设置", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/settings/ldap", "/api/v1/settings/ldap", http.StatusForbidden},
		{"read拒绝凭证列表", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/credentials", "/api/v1/credentials", http.StatusForbidden},
		{"read拒绝Token列表", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/tokens", "/api/v1/tokens", http.StatusForbidden},
		// A4：ws-ticket 是进入 WS/SSE 终端的凭证铸造点，API Token（read/deploy/双 scope）一律不得签发
		{"read拒绝ws-ticket签发", []string{model.TokenScopeRead}, http.MethodGet, "/api/v1/ws-ticket", "/api/v1/ws-ticket", http.StatusForbidden},
		{"deploy拒绝ws-ticket签发", []string{model.TokenScopeDeploy}, http.MethodGet, "/api/v1/ws-ticket", "/api/v1/ws-ticket", http.StatusForbidden},
		{"双scope拒绝ws-ticket签发", []string{model.TokenScopeRead, model.TokenScopeDeploy}, http.MethodGet, "/api/v1/ws-ticket", "/api/v1/ws-ticket", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			gate := func(c *gin.Context) { c.Set(CtxTokenScopes, tc.scopes); c.Next() }
			r.Handle(tc.method, tc.route, gate, TokenScopeGate(), func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.target, nil))
			assertStatus(t, w, tc.want, tc.name)
		})
	}
}

func TestAuthWS(t *testing.T) {
	m := newTestJWTManager()
	token, _ := m.Generate("u1", "alice", "admin", 3)
	tickets := &fakeTicketStore{m: map[string]wsFakeTicket{}}
	// u7@v3 有效（票据消费回查语义：以 DB 权威用户名/角色为准）
	u7Validator := fakeUserValidator(func(_ context.Context, userID string, v int) (string, string, error) {
		if userID == "u7" && v == 3 {
			return "ws-user", "viewer", nil
		}
		return "", "", errRevoked
	})

	t.Run("Bearer头放行", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, okValidator(3), tickets))
		w, probe := doProbe(t, r, http.MethodGet, "/ws", token, false)
		assertStatus(t, w, http.StatusOK, "WS Bearer")
		if probe.User.ID != "u1" {
			t.Fatalf("上下文不符: %+v", probe.User)
		}
	})

	t.Run("一次性ticket放行且用后即焚", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, u7Validator, tickets))
		validTicket, err := tickets.Issue("u7", "ws-user", "viewer", 3, "")
		if err != nil {
			t.Fatalf("签发票据失败: %v", err)
		}
		w, probe := doProbe(t, r, http.MethodGet, "/ws?ticket="+validTicket, "", false)
		assertStatus(t, w, http.StatusOK, "WS ticket")
		if probe.User.ID != "u7" || probe.User.Role != "viewer" {
			t.Fatalf("ticket 上下文不符: %+v", probe.User)
		}
		w2, _ := doProbe(t, r, http.MethodGet, "/ws?ticket="+validTicket, "", false)
		assertStatus(t, w2, http.StatusUnauthorized, "票据重放")
	})

	t.Run("无效ticket拒绝", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, u7Validator, tickets))
		w, _ := doProbe(t, r, http.MethodGet, "/ws?ticket=forged", "", false)
		assertStatus(t, w, http.StatusUnauthorized, "无效ticket")
	})

	t.Run("无凭证拒绝", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, u7Validator, tickets))
		w, _ := doProbe(t, r, http.MethodGet, "/ws", "", false)
		assertStatus(t, w, http.StatusUnauthorized, "WS无凭证")
	})
}

// TestAuthWSTicketRevalidation A4：票据消费必须重新鉴权——
// 签发后用户被禁用/删除、token_version 递增都须拒绝握手；
// 角色变更后以回查到的最新角色注入上下文；validator 不可用 fail-closed
func TestAuthWSTicketRevalidation(t *testing.T) {
	m := newTestJWTManager()
	tickets := &fakeTicketStore{m: map[string]wsFakeTicket{}}
	// current 模拟票据签发后的用户态（默认 u7@v3 有效，角色 viewer）
	current := struct {
		valid   bool
		version int
		role    string
	}{valid: true, version: 3, role: "viewer"}
	validator := fakeUserValidator(func(_ context.Context, userID string, v int) (string, string, error) {
		if userID != "u7" || !current.valid || v != current.version {
			return "", "", errRevoked
		}
		return "ws-user", current.role, nil
	})
	issue := func(t *testing.T) string {
		t.Helper()
		tk, err := tickets.Issue("u7", "ws-user", "viewer", 3, "")
		if err != nil {
			t.Fatalf("签发票据失败: %v", err)
		}
		return tk
	}

	t.Run("签发后用户被禁用或删除则握手拒绝", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, validator, tickets))
		tk := issue(t)
		current.valid = false
		w, _ := doProbe(t, r, http.MethodGet, "/ws?ticket="+tk, "", false)
		assertStatus(t, w, http.StatusUnauthorized, "禁用用户票据")
	})

	t.Run("签发后token_version递增则握手拒绝", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, validator, tickets))
		tk := issue(t)
		current.valid = true
		current.version = 4
		defer func() { current.version = 3 }()
		w, _ := doProbe(t, r, http.MethodGet, "/ws?ticket="+tk, "", false)
		assertStatus(t, w, http.StatusUnauthorized, "版本递增票据")
	})

	t.Run("角色变更后使用回查到的最新角色", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, validator, tickets))
		tk := issue(t)
		current.valid = true
		current.role = "admin"
		defer func() { current.role = "viewer" }()
		w, probe := doProbe(t, r, http.MethodGet, "/ws?ticket="+tk, "", false)
		assertStatus(t, w, http.StatusOK, "角色变更")
		if probe.User.ID != "u7" || probe.User.Username != "ws-user" || probe.User.Role != "admin" {
			t.Fatalf("应以回查到的最新角色为准（票据负载角色不可信）: %+v", probe.User)
		}
	})

	t.Run("validator不可用时拒绝（fail-closed）", func(t *testing.T) {
		r := probeRouter(http.MethodGet, "/ws", AuthWS(m, nil, tickets))
		tk := issue(t)
		w, _ := doProbe(t, r, http.MethodGet, "/ws?ticket="+tk, "", false)
		assertStatus(t, w, http.StatusUnauthorized, "validator不可用")
	})
}

func TestRequireRoles(t *testing.T) {
	mk := func(role string) *gin.Engine {
		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/probe", func(c *gin.Context) { c.Set(CtxUserRole, role); c.Next() },
			RequireRoles("admin", "deployer"), func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"ok": true})
			})
		return r
	}
	w := httptest.NewRecorder()
	mk("admin").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
	assertStatus(t, w, http.StatusOK, "admin放行")

	w = httptest.NewRecorder()
	mk("viewer").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
	assertStatus(t, w, http.StatusForbidden, "viewer拒绝")
	assertErrCode(t, w, 40301)
}

type fakePermissionChecker struct {
	ok  bool
	err error
}

func (f *fakePermissionChecker) HasPermission(_ context.Context, _, _ string) (bool, error) {
	return f.ok, f.err
}

func TestPermissionGuardRequire(t *testing.T) {
	build := func(svc PermissionChecker) *gin.Engine {
		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.GET("/probe", func(c *gin.Context) {
			c.Set(CtxUserID, "u1")
			c.Set(CtxUserRole, "viewer")
			c.Next()
		}, NewPermissionGuard(svc).Require("deployments:create"), func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})
		return r
	}

	t.Run("有权限放行", func(t *testing.T) {
		w := httptest.NewRecorder()
		build(&fakePermissionChecker{ok: true}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
		assertStatus(t, w, http.StatusOK, "放行")
	})

	t.Run("无权限403", func(t *testing.T) {
		w := httptest.NewRecorder()
		build(&fakePermissionChecker{ok: false}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
		assertStatus(t, w, http.StatusForbidden, "拒绝")
		assertErrCode(t, w, 40301)
		if !strings.Contains(w.Body.String(), "deployments:create") {
			t.Fatalf("403 应指明缺失权限: %s", w.Body.String())
		}
	})

	t.Run("底层错误500且不透传内部信息", func(t *testing.T) {
		w := httptest.NewRecorder()
		build(&fakePermissionChecker{err: context.DeadlineExceeded}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe", nil))
		assertStatus(t, w, http.StatusInternalServerError, "服务异常")
		if strings.Contains(w.Body.String(), "context") || strings.Contains(w.Body.String(), "DeadlineExceeded") {
			t.Fatalf("不应透传底层错误细节: %s", w.Body.String())
		}
	})
}

func TestPermissionGuardHas(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	c.Set(CtxUserID, "u1")
	c.Set(CtxUserRole, "viewer")

	g := NewPermissionGuard(&fakePermissionChecker{ok: true})
	if !g.Has(c, "any") {
		t.Fatal("有权限应返回 true")
	}
	gErr := NewPermissionGuard(&fakePermissionChecker{ok: true, err: context.DeadlineExceeded})
	if gErr.Has(c, "any") {
		t.Fatal("底层错误时 Has 应返回 false（fail-closed）")
	}
}

// fakeRoleValidator 同时实现 UserRoleResolver：返回多角色并集
type fakeRoleValidator struct {
	role  string
	roles []string
	err   error
}

func (f fakeRoleValidator) ValidateTokenUser(context.Context, string, int) (string, string, error) {
	return "multi-user", f.role, nil
}

func (f fakeRoleValidator) EffectiveRoles(context.Context, string) ([]string, error) {
	return f.roles, f.err
}

// 多角色用户：主角色非 admin 但有效角色并集含 admin 时，admin 判定与
// RequireRoles 均应按并集放行（审计 P1-19 multi-role isAdmin）
func TestEffectiveRolesMultiRoleAdmin(t *testing.T) {
	m := newTestJWTManager()
	token, err := m.Generate("u9", "multi-user", model.RoleDeveloper, 1)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	validator := fakeRoleValidator{role: model.RoleDeveloper, roles: []string{model.RoleDeveloper, model.RoleAdmin}}
	r := probeRouter(http.MethodGet, "/probe", Auth(m, validator, nil), RequireRoles(model.RoleAdmin))
	w, probe := doProbe(t, r, http.MethodGet, "/probe", token, false)
	assertStatus(t, w, http.StatusOK, "有效角色含 admin 应放行")
	if !probe.User.IsAdmin() || !probe.User.HasRole(model.RoleAdmin) {
		t.Fatalf("GetUser 应按有效角色并集判定 admin: %+v", probe.User)
	}
	if probe.User.Role != model.RoleDeveloper {
		t.Fatalf("主角色应保持为 JWT/回查主角色: %s", probe.User.Role)
	}

	viewer := fakeRoleValidator{role: model.RoleDeveloper, roles: []string{model.RoleDeveloper}}
	r2 := probeRouter(http.MethodGet, "/probe", Auth(m, viewer, nil))
	w2, probe2 := doProbe(t, r2, http.MethodGet, "/probe", token, false)
	assertStatus(t, w2, http.StatusOK, "普通开发者请求通过")
	if probe2.User.IsAdmin() {
		t.Fatalf("非 admin 有效角色不应判为 admin: %+v", probe2.User)
	}

	// 有效角色查询失败 fail-closed（503）
	broken := fakeRoleValidator{role: model.RoleDeveloper, err: errors.New("db down")}
	r3 := probeRouter(http.MethodGet, "/probe", Auth(m, broken, nil))
	w3, _ := doProbe(t, r3, http.MethodGet, "/probe", token, false)
	assertStatus(t, w3, http.StatusServiceUnavailable, "角色查询失败应拒绝")
}

// API Token 路径：TokenPrincipal.Roles 多角色并集注入上下文
func TestTokenPrincipalRolesContext(t *testing.T) {
	m := newTestJWTManager()
	tokens := &fakeTokenAuthenticator{
		principal: TokenPrincipal{
			UserID: "u10", Username: "api-user", Role: model.RoleDeveloper,
			Roles: []string{model.RoleDeveloper, model.RoleAdmin}, Scopes: []string{model.TokenScopeRead},
			TokenID: "t1", TokenPrefix: "unid_test",
		},
		recordCh: make(chan TokenPrincipal, 1),
	}
	r := probeRouter(http.MethodGet, "/probe", Auth(m, nil, tokens))
	w, probe := doProbe(t, r, http.MethodGet, "/probe", model.TokenPrefix+"dummy", false)
	assertStatus(t, w, http.StatusOK, "API Token 认证")
	if !probe.User.IsAdmin() || probe.User.Role != model.RoleDeveloper {
		t.Fatalf("API Token 多角色并集应生效: %+v", probe.User)
	}
}
