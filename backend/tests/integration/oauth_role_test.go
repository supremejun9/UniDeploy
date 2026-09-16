package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// startFakeOIDC 模拟 IdP：/token 签发固定 access_token，/userinfo 返回
// 指定用户名与 groups（按 Authorization 校验模拟真实令牌流程）
func startFakeOIDC(t *testing.T, username string, groups []string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fake-access-token","token_type":"Bearer","expires_in":3600}`))
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		payload, err := json.Marshal(map[string]any{
			"sub":                username,
			"preferred_username": username,
			"email":              username + "@example.com",
			"groups":             groups,
		})
		if err != nil {
			t.Fatalf("编码 userinfo 失败: %v", err)
		}
		_, _ = w.Write(payload)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// newOAuthService 构造启用 OAuth2 的 AuthService：端点指向 fake IdP，
// AdminGroups 与 JIT 开通已启用（未配置邮箱白名单 = 不限制）
func newOAuthService(t *testing.T, idpURL string) *service.AuthService {
	t.Helper()
	cfg := &config.Config{}
	cfg.OAuth2.Enabled = true
	cfg.OAuth2.ClientID = "test-client"
	cfg.OAuth2.ClientSecret = "test-secret"
	cfg.OAuth2.AuthURL = idpURL + "/auth"
	cfg.OAuth2.TokenURL = idpURL + "/token"
	cfg.OAuth2.UserInfoURL = idpURL + "/userinfo"
	cfg.OAuth2.RedirectURL = "http://localhost/callback"
	cfg.OAuth2.AdminGroups = []string{"platform-admins"}
	cfg.OAuth2.JITEnabled = true
	return service.NewAuthService(cfg, repository.NewUserRepository(testDB), testJWT)
}

func seedLocalUser(t *testing.T, username string, role string) *model.User {
	t.Helper()
	u := &model.User{Username: username, Email: username + "@example.com", Role: role, AuthSource: model.AuthSourceLocal}
	if err := testDB.Create(u).Error; err != nil {
		t.Fatalf("创建本地用户失败: %v", err)
	}
	return u
}

func roleOfUser(t *testing.T, userID string) string {
	t.Helper()
	var u model.User
	if err := testDB.Where("id = ?", userID).First(&u).Error; err != nil {
		t.Fatalf("查询用户失败: %v", err)
	}
	return u.Role
}

func userRoleCount(t *testing.T, userID string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.UserRole{}).Where("user_id = ?", userID).Count(&n).Error; err != nil {
		t.Fatalf("查询 user_roles 失败: %v", err)
	}
	return n
}

// 场景 1：首次 SSO 登录按 IdP groups 定角色（命中 AdminGroups → admin，否则 developer）
func TestOAuth2FirstLoginRolesByGroups(t *testing.T) {
	idpAdmin := startFakeOIDC(t, "sso-first-admin", []string{"platform-admins", "developers"})
	res, err := newOAuthService(t, idpAdmin.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("首次 SSO 登录失败: %v", err)
	}
	if res.User.Role != model.RoleAdmin {
		t.Fatalf("AdminGroups 命中应开通为 admin，实际 %s", res.User.Role)
	}
	if got := roleOfUser(t, res.User.ID); got != model.RoleAdmin {
		t.Fatalf("落库角色应为 admin，实际 %s", got)
	}

	idpDev := startFakeOIDC(t, "sso-first-dev", []string{"developers"})
	res2, err := newOAuthService(t, idpDev.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("首次 SSO 登录失败: %v", err)
	}
	if res2.User.Role != model.RoleDeveloper {
		t.Fatalf("groups 未命中 AdminGroups 应开通为 developer，实际 %s", res2.User.Role)
	}
}

// 场景 2：已有账号再次 SSO 登录，users.role 保持本地值——
// IdP groups 命中 admin 不提权，未命中也不降级
func TestOAuth2ExistingLoginKeepsRole(t *testing.T) {
	dev := seedLocalUser(t, "sso-existing-dev", model.RoleDeveloper)
	localAdmin := seedLocalUser(t, "sso-existing-admin", model.RoleAdmin)

	// developer 账号 + groups 含 admin 组：不应被提权
	idpPromote := startFakeOIDC(t, "sso-existing-dev", []string{"platform-admins"})
	res, err := newOAuthService(t, idpPromote.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("SSO 登录失败: %v", err)
	}
	if res.User.Role != model.RoleDeveloper {
		t.Fatalf("已有账号不应被 groups 提权，期望 developer，实际 %s", res.User.Role)
	}
	if got := roleOfUser(t, dev.ID); got != model.RoleDeveloper {
		t.Fatalf("落库角色应保持 developer，实际 %s", got)
	}

	// admin 账号 + groups 未命中：不应被降级（修复前此处会被打回 developer）
	idpDemote := startFakeOIDC(t, "sso-existing-admin", []string{"developers"})
	res2, err := newOAuthService(t, idpDemote.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("SSO 登录失败: %v", err)
	}
	if res2.User.Role != model.RoleAdmin {
		t.Fatalf("管理员账号不应被 groups 降级，期望 admin，实际 %s", res2.User.Role)
	}
	if got := roleOfUser(t, localAdmin.ID); got != model.RoleAdmin {
		t.Fatalf("落库角色应保持 admin，实际 %s", got)
	}
}

// 场景 3：管理员手动提权与自定义角色（user_roles）均不被 SSO 登录覆盖
func TestOAuth2LoginPreservesPromotionAndCustomRoles(t *testing.T) {
	// 手动提权：developer → ops（等价管理员改角色）
	promoted := seedLocalUser(t, "sso-promoted", model.RoleDeveloper)
	if err := testDB.Model(&model.User{}).Where("id = ?", promoted.ID).
		Update("role", model.RoleOps).Error; err != nil {
		t.Fatalf("模拟提权失败: %v", err)
	}

	// 自定义角色用户：users.role 回退位 + user_roles 关联
	custom := seedLocalUser(t, "sso-custom", model.RoleDeveloper)
	customRole := &model.Role{Name: "sso-auditor", Permissions: model.StringList{model.PermApplicationsView}}
	if err := testDB.Create(customRole).Error; err != nil {
		t.Fatalf("创建自定义角色失败: %v", err)
	}
	if err := testDB.Create(&model.UserRole{UserID: custom.ID, RoleID: customRole.ID}).Error; err != nil {
		t.Fatalf("绑定自定义角色失败: %v", err)
	}

	// 两者 SSO 登录时 groups 均命中 AdminGroups：本地角色与自定义角色都必须原样保留
	idpPromoted := startFakeOIDC(t, "sso-promoted", []string{"platform-admins"})
	res, err := newOAuthService(t, idpPromoted.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("SSO 登录失败: %v", err)
	}
	if res.User.Role != model.RoleOps {
		t.Fatalf("手动提权的 ops 不应被 groups 覆盖为 admin，实际 %s", res.User.Role)
	}
	if got := roleOfUser(t, promoted.ID); got != model.RoleOps {
		t.Fatalf("落库角色应保持 ops，实际 %s", got)
	}

	idpCustom := startFakeOIDC(t, "sso-custom", []string{"platform-admins"})
	res2, err := newOAuthService(t, idpCustom.URL).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("SSO 登录失败: %v", err)
	}
	if res2.User.Role != model.RoleDeveloper {
		t.Fatalf("自定义角色用户的 users.role 不应被覆盖，实际 %s", res2.User.Role)
	}
	if got := roleOfUser(t, custom.ID); got != model.RoleDeveloper {
		t.Fatalf("落库角色应保持 developer，实际 %s", got)
	}
	if n := userRoleCount(t, custom.ID); n != 1 {
		t.Fatalf("自定义角色关联应保留 1 条，实际 %d", n)
	}
}
