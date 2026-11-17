package integration

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

func uniqueName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func assertHTTPStatus(t *testing.T, err error, want int) {
	t.Helper()
	var appErr *errx.AppError
	if !errx.As(err, &appErr) {
		t.Fatalf("期望 HTTP %d 业务错误，实际 %v", want, err)
	}
	if appErr.HTTPStatus != want {
		t.Fatalf("期望 HTTP %d，实际 %d（%s）", want, appErr.HTTPStatus, appErr.Message)
	}
}

// 账号接管：IdP 侧 preferred_username 与本地账号同名、subject 不同，
// 不得登录到该本地账号
func TestOAuth2SameUsernameDoesNotTakeOverLocalAccount(t *testing.T) {
	victim := seedLocalUser(t, uniqueName("b11-victim"), model.RoleAdmin)
	idp := startFakeOIDCWith(t, map[string]any{
		"sub":                uniqueName("attacker-sub"),
		"preferred_username": victim.Username,
		"email":              "attacker@evil.example",
	})
	res, err := newOAuthService(t, idp.URL).OAuth2Callback(context.Background(), "code")
	if err == nil {
		t.Fatalf("同名不同 subject 的 IdP 用户被登录为本地账号 %s（user_id=%s）", res.User.Username, res.User.ID)
	}
	assertHTTPStatus(t, err, http.StatusForbidden)
	var n int64
	testDB.Model(&model.UserIdentity{}).Where("user_id = ?", victim.ID).Count(&n)
	if n != 0 {
		t.Fatalf("被拒登录不应为同名账号写入绑定，实际 %d 条", n)
	}
}

func withIssuer(issuer string) func(*config.OAuth2Config) {
	return func(c *config.OAuth2Config) { c.Issuer = issuer }
}

func withJIT(enabled bool) func(*config.OAuth2Config) {
	return func(c *config.OAuth2Config) { c.JITEnabled = enabled }
}

func uniqueIssuer() string {
	return "https://" + uniqueName("sso") + ".example.com/realms/corp"
}

func identityCount(t *testing.T, issuer, subject string) int64 {
	t.Helper()
	var n int64
	testDB.Model(&model.UserIdentity{}).Where("issuer = ? AND subject = ?", issuer, subject).Count(&n)
	return n
}

// 不同 issuer 下相同 subject 是两个独立身份，不串号
func TestOAuth2DifferentIssuerSameSubjectIsolated(t *testing.T) {
	sub := uniqueName("shared-sub")
	idpA := startFakeOIDCWith(t, map[string]any{"sub": sub, "preferred_username": uniqueName("b11-a")})
	idpB := startFakeOIDCWith(t, map[string]any{"sub": sub, "preferred_username": uniqueName("b11-b")})

	resA, err := newOAuthService(t, idpA.URL, withIssuer(uniqueIssuer())).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("issuer A 首登失败: %v", err)
	}
	resB, err := newOAuthService(t, idpB.URL, withIssuer(uniqueIssuer())).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("issuer B 首登失败: %v", err)
	}
	if resA.User.ID == resB.User.ID {
		t.Fatalf("不同 issuer 的同一 subject 登录到了同一账号 %s", resA.User.ID)
	}
}

// subject 稳定时 IdP 侧改名仍登录原账号，不新建账号，平台用户名不被改写
func TestOAuth2RenameKeepsBoundAccount(t *testing.T) {
	issuer := uniqueIssuer()
	sub := uniqueName("stable-sub")
	oldName := uniqueName("b11-old")
	idp1 := startFakeOIDCWith(t, map[string]any{"sub": sub, "preferred_username": oldName, "email": "old@example.com"})
	first, err := newOAuthService(t, idp1.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("首登失败: %v", err)
	}
	if first.User.AuthSource != model.AuthSourceOAuth2 {
		t.Fatalf("JIT 开通账号 auth_source=%q，期望 %q", first.User.AuthSource, model.AuthSourceOAuth2)
	}
	if identityCount(t, issuer, sub) != 1 {
		t.Fatal("JIT 开通后应写入 1 条身份绑定")
	}

	idp2 := startFakeOIDCWith(t, map[string]any{"sub": sub, "preferred_username": uniqueName("b11-new"), "email": "new@example.com"})
	second, err := newOAuthService(t, idp2.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("改名后登录失败: %v", err)
	}
	if second.User.ID != first.User.ID {
		t.Fatalf("改名后登录到了新账号 %s（原 %s）", second.User.ID, first.User.ID)
	}
	if second.User.Username != oldName {
		t.Fatalf("平台用户名被 IdP 改名覆盖为 %q", second.User.Username)
	}
	if second.User.Email != "new@example.com" {
		t.Fatalf("邮箱未同步，实际 %q", second.User.Email)
	}
}

// sub 缺省回退数值 id；sub/id 均缺省拒绝（不以用户名充当 subject）
func TestOAuth2SubjectFallbackAndMissing(t *testing.T) {
	issuer := uniqueIssuer()
	id := time.Now().UnixNano()
	idp := startFakeOIDCWith(t, map[string]any{"id": id, "login": uniqueName("b11-gh")})
	if _, err := newOAuthService(t, idp.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code"); err != nil {
		t.Fatalf("数值 id 首登失败: %v", err)
	}
	if identityCount(t, issuer, fmt.Sprintf("%d", id)) != 1 {
		t.Fatal("数值 id 应作为 subject 写入绑定")
	}

	noID := startFakeOIDCWith(t, map[string]any{"preferred_username": uniqueName("b11-noid")})
	_, err := newOAuthService(t, noID.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code")
	assertHTTPStatus(t, err, http.StatusUnauthorized)
}

// JIT 关闭时未绑定身份拒绝登录，且不建账号
func TestOAuth2UnboundWithJITDisabledDenied(t *testing.T) {
	name := uniqueName("b11-nojit")
	idp := startFakeOIDCWith(t, map[string]any{"sub": uniqueName("nojit-sub"), "preferred_username": name})
	_, err := newOAuthService(t, idp.URL, withIssuer(uniqueIssuer()), withJIT(false)).OAuth2Callback(context.Background(), "code")
	assertHTTPStatus(t, err, http.StatusForbidden)
	var n int64
	testDB.Unscoped().Model(&model.User{}).Where("username = ?", name).Count(&n)
	if n != 0 {
		t.Fatalf("JIT 关闭时不应建账号，实际 %d", n)
	}
}

// 绑定账号被软删后，该外部身份不得再登录
func TestOAuth2SoftDeletedBoundUserDenied(t *testing.T) {
	issuer := uniqueIssuer()
	idp := startFakeOIDCWith(t, map[string]any{"sub": uniqueName("del-sub"), "preferred_username": uniqueName("b11-del")})
	res, err := newOAuthService(t, idp.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code")
	if err != nil {
		t.Fatalf("首登失败: %v", err)
	}
	if err := testDB.Delete(&model.User{}, "id = ?", res.User.ID).Error; err != nil {
		t.Fatalf("软删用户失败: %v", err)
	}
	_, err = newOAuthService(t, idp.URL, withIssuer(issuer)).OAuth2Callback(context.Background(), "code")
	assertHTTPStatus(t, err, http.StatusForbidden)
}

// 管理员绑定/解绑：冲突 409、未绑定解绑 404、用户不存在 404、解绑后不可再登录
func TestOAuth2AdminBindUnbind(t *testing.T) {
	issuer := uniqueIssuer()
	sub := uniqueName("bind-sub")
	alice := seedLocalUser(t, uniqueName("b11-alice"), model.RoleDeveloper)
	bob := seedLocalUser(t, uniqueName("b11-bob"), model.RoleDeveloper)
	idp := startFakeOIDCWith(t, map[string]any{"sub": sub, "preferred_username": alice.Username})
	svc := newOAuthService(t, idp.URL, withIssuer(issuer), withJIT(false))
	ctx := context.Background()

	ident, err := svc.BindOAuthIdentity(ctx, alice.ID, "  "+sub+"  ", "admin")
	if err != nil {
		t.Fatalf("绑定失败: %v", err)
	}
	if ident.Issuer != issuer || ident.Subject != sub {
		t.Fatalf("绑定 issuer/subject 不符: %+v", ident)
	}
	res, err := svc.OAuth2Callback(ctx, "code")
	if err != nil || res.User.ID != alice.ID {
		t.Fatalf("绑定后应登录 alice，err=%v", err)
	}

	_, err = svc.BindOAuthIdentity(ctx, bob.ID, sub, "admin")
	assertHTTPStatus(t, err, http.StatusConflict)
	_, err = svc.BindOAuthIdentity(ctx, alice.ID, uniqueName("other-sub"), "admin")
	assertHTTPStatus(t, err, http.StatusConflict)
	_, err = svc.BindOAuthIdentity(ctx, model.NewUUID(), uniqueName("ghost-sub"), "admin")
	assertHTTPStatus(t, err, http.StatusNotFound)
	_, err = svc.BindOAuthIdentity(ctx, bob.ID, "   ", "admin")
	assertHTTPStatus(t, err, http.StatusBadRequest)

	if _, err := svc.UnbindOAuthIdentity(ctx, alice.ID, "admin"); err != nil {
		t.Fatalf("解绑失败: %v", err)
	}
	_, err = svc.UnbindOAuthIdentity(ctx, alice.ID, "admin")
	assertHTTPStatus(t, err, http.StatusNotFound)
	_, err = svc.OAuth2Callback(ctx, "code")
	assertHTTPStatus(t, err, http.StatusForbidden)
}

// OAuth2 未启用时绑定/解绑接口不可用
func TestOAuth2BindDisabled(t *testing.T) {
	user := seedLocalUser(t, uniqueName("b11-off"), model.RoleDeveloper)
	svc := newOAuthService(t, "http://127.0.0.1:1", func(c *config.OAuth2Config) { c.Enabled = false })
	_, err := svc.BindOAuthIdentity(context.Background(), user.ID, "x", "admin")
	assertHTTPStatus(t, err, http.StatusServiceUnavailable)
	_, err = svc.UnbindOAuthIdentity(context.Background(), user.ID, "admin")
	assertHTTPStatus(t, err, http.StatusServiceUnavailable)
}
