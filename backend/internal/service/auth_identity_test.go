package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
)

// 生产就绪第 11 项：OAuth 身份以 (issuer, subject) 唯一绑定——
// 不同 issuer 同名不串号；subject 稳定时 IdP 侧改名不新建账号；
// 未绑定身份不得按同名账号静默接管。

func newOAuthIdentityFixture(t *testing.T, jit bool, issuer string) (*AuthService, *gorm.DB, string) {
	t.Helper()
	db := testServiceDB(t)
	cfg := &config.Config{OAuth2: config.OAuth2Config{
		Enabled:    true,
		AuthURL:    "https://idp.example.com/oauth2/auth",
		Issuer:     issuer,
		JITEnabled: jit,
	}}
	svc := NewAuthService(cfg, repository.NewUserRepository(db),
		jwtx.NewManager("01234567890123456789012345678901", "ut", time.Hour))
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	t.Cleanup(func() {
		db.Unscoped().Where("username LIKE ?", "ut-oauth-%").Delete(&model.User{})
		db.Unscoped().Where("issuer LIKE ?", "https://idp.example.com%").Delete(&model.UserIdentity{})
		db.Unscoped().Where("issuer = ?", "https://other-idp.example.com").Delete(&model.UserIdentity{})
	})
	return svc, db, suffix
}

func oauthInfo(sub, username string) *oauthUserInfo {
	return &oauthUserInfo{Sub: sub, PreferredUsername: username, Email: username + "@example.com"}
}

func TestOAuthLoginRejectsUnboundWithoutJIT(t *testing.T) {
	svc, _, suffix := newOAuthIdentityFixture(t, false, "")
	sub := "sub-unbound-" + suffix
	_, err := svc.loginWithUserInfo(context.Background(), oauthInfo(sub, "ut-oauth-unbound-"+suffix))
	if errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("JIT 关闭且未绑定身份应拒绝（403），实际: %v", err)
	}
	if _, err := svc.users.FindIdentity(context.Background(), "https://idp.example.com", sub); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("被拒登录不得写入身份绑定，实际 err=%v", err)
	}
}

func TestOAuthLoginBindsIssuerSubjectAcrossRename(t *testing.T) {
	svc, _, suffix := newOAuthIdentityFixture(t, true, "")
	ctx := context.Background()
	sub := "sub-stable-" + suffix
	first := "ut-oauth-first-" + suffix

	res, err := svc.loginWithUserInfo(ctx, oauthInfo(sub, first))
	if err != nil {
		t.Fatalf("首次 JIT 登录应成功: %v", err)
	}
	if res.User.AuthSource != model.AuthSourceOAuth2 || res.Token == "" {
		t.Fatalf("JIT 账号应标记 oauth2 且返回 Token，实际 source=%s token=%q", res.User.AuthSource, res.Token)
	}

	// IdP 侧改名：subject 稳定则仍登录同一账号，不新建
	renamed, err := svc.loginWithUserInfo(ctx, oauthInfo(sub, "ut-oauth-renamed-"+suffix))
	if err != nil {
		t.Fatalf("subject 不变的改名登录应成功: %v", err)
	}
	if renamed.User.ID != res.User.ID || renamed.User.Username != first {
		t.Fatalf("改名后应复用原账号: id %s→%s username %s→%s",
			res.User.ID, renamed.User.ID, first, renamed.User.Username)
	}

	// 占用检测：外部身份未绑定但同名账号已存在 → 拒绝，不静默合并
	occupied, err := svc.loginWithUserInfo(ctx, oauthInfo("sub-other-"+suffix, first))
	if errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("同名未绑定身份应拒绝，实际: %v", err)
	}
	if occupied != nil {
		t.Fatalf("同名未绑定身份不得登录成功: %+v", occupied.User)
	}
}

func TestOAuthIssuerScopedBinding(t *testing.T) {
	svc, db, suffix := newOAuthIdentityFixture(t, true, "")
	ctx := context.Background()
	sub := "sub-issuer-" + suffix
	username := "ut-oauth-issuer-" + suffix

	res, err := svc.loginWithUserInfo(ctx, oauthInfo(sub, username))
	if err != nil {
		t.Fatalf("issuer A 首次登录失败: %v", err)
	}

	// 不同 issuer 相同 subject：不得复用 issuer A 的绑定
	other := NewAuthService(&config.Config{OAuth2: config.OAuth2Config{
		Enabled: true,
		AuthURL: "https://idp.example.com/oauth2/auth",
		Issuer:  "https://other-idp.example.com",
	}}, repository.NewUserRepository(db),
		jwtx.NewManager("01234567890123456789012345678901", "ut", time.Hour))
	if _, err := other.loginWithUserInfo(ctx, oauthInfo(sub, "ut-oauth-cross-"+suffix)); errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("跨 issuer 未绑定身份应拒绝（JIT 关闭语义按 issuer 独立），实际: %v", err)
	}

	bound, err := svc.users.FindIdentity(ctx, "https://idp.example.com", sub)
	if err != nil || bound.UserID != res.User.ID {
		t.Fatalf("issuer A 绑定应保持指向原账号，实际 bound=%+v err=%v", bound, err)
	}
}

func TestOAuthJITUsernameFallback(t *testing.T) {
	const dexSub = "CiQwOGE4Njg0Yi1kYjg4LTRiNzMtOTBhOS0zY2QxNjYxZjU0NjYSBWxvY2Fs"
	cases := []struct {
		name string
		info oauthUserInfo
		want string
	}{
		{"preferred_username 优先", oauthUserInfo{PreferredUsername: " alice ", Email: "a@x.com"}, "alice"},
		{"GitHub login 次之", oauthUserInfo{Login: "octocat", Email: "o@x.com"}, "octocat"},
		{"dex 无用户名取邮箱本地部分", oauthUserInfo{Sub: dexSub, Email: "Zhang.San@corp.example.com"}, "zhang.san"},
		{"无邮箱取规范化显示名", oauthUserInfo{Sub: dexSub, Name: "  Li  Si "}, "li--si"},
		{"非法字符被剔除", oauthUserInfo{Sub: dexSub, Email: "+ops!@x.com"}, "ops"},
		{"均不可用回退 subject", oauthUserInfo{Sub: dexSub, Email: "@x.com", Name: "!!!"}, dexSub},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.info.jitUsername(tc.info.subject()); got != tc.want {
				t.Fatalf("期望 %q，实际 %q", tc.want, got)
			}
		})
	}
}

func TestOAuthJITUsesEmailLocalPartForDexSubject(t *testing.T) {
	svc, _, suffix := newOAuthIdentityFixture(t, true, "")
	info := &oauthUserInfo{Sub: "CiQdex" + suffix + "EgVsb2NhbA", Email: "ut-oauth-dex-" + suffix + "@example.com"}
	res, err := svc.loginWithUserInfo(context.Background(), info)
	if err != nil {
		t.Fatalf("JIT 登录应成功: %v", err)
	}
	if res.User.Username != "ut-oauth-dex-"+suffix {
		t.Fatalf("用户名应取邮箱本地部分，实际 %q", res.User.Username)
	}
}
