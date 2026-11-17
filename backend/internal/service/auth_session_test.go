package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/jwtx"
)

// 生产就绪第 16 项：短效 JWT + jti 会话吊销——登出仅吊销当前会话，
// 续期轮换旧 jti；吊销存储故障 fail-closed（503），IssueToken 携带 jti

type failingSessionStore struct{}

func (failingSessionStore) Revoke(context.Context, string, time.Duration) error {
	return errors.New("session store down")
}

func (failingSessionStore) IsRevoked(context.Context, string) (bool, error) {
	return false, errors.New("session store down")
}

func newSessionFixture(t *testing.T) (*AuthService, *jwtx.Manager, middleware.SessionStore, *model.User) {
	t.Helper()
	db := testServiceDB(t)
	mgr := jwtx.NewManager("01234567890123456789012345678901", "ut", time.Hour)
	svc := NewAuthService(&config.Config{}, repository.NewUserRepository(db), mgr)
	store := middleware.NewMemorySessionStore()
	svc.SetSessions(store)
	user := &model.User{
		Username: "ut-sess-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		Email:    "ut-sess@example.com",
		Role:     model.RoleDeveloper,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("创建测试用户失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Where("username LIKE ?", "ut-sess-%").Delete(&model.User{}) })
	return svc, mgr, store, user
}

func jtiOf(t *testing.T, mgr *jwtx.Manager, token string) string {
	t.Helper()
	claims, err := mgr.Parse(token)
	if err != nil {
		t.Fatalf("解析 Token 失败: %v", err)
	}
	if claims.ID == "" {
		t.Fatal("Token 必须携带 jti")
	}
	return claims.ID
}

func TestRevokeCurrentTokenOnlyCurrentSession(t *testing.T) {
	svc, mgr, store, user := newSessionFixture(t)
	ctx := context.Background()
	tokenA, _ := svc.IssueToken(user)
	tokenB, _ := svc.IssueToken(user)

	if err := svc.RevokeCurrentToken(ctx, tokenA); err != nil {
		t.Fatalf("登出吊销失败: %v", err)
	}
	if revoked, _ := store.IsRevoked(ctx, jtiOf(t, mgr, tokenA)); !revoked {
		t.Fatal("当前会话应已吊销")
	}
	if revoked, _ := store.IsRevoked(ctx, jtiOf(t, mgr, tokenB)); revoked {
		t.Fatal("其他会话不应被连带吊销（登出仅影响当前会话）")
	}
}

// 垃圾/过期凭据本就不被接受：登出不报错、不写错误吊销记录
func TestRevokeCurrentTokenIgnoresInvalidToken(t *testing.T) {
	svc, _, _, _ := newSessionFixture(t)
	if err := svc.RevokeCurrentToken(context.Background(), "garbage.token.value"); err != nil {
		t.Fatalf("无效凭据登出不应报错，实际: %v", err)
	}
	if err := svc.RevokeCurrentToken(context.Background(), ""); err != nil {
		t.Fatalf("空凭据登出不应报错，实际: %v", err)
	}
}

func TestRevokeCurrentTokenFailsClosed(t *testing.T) {
	svc, _, _, user := newSessionFixture(t)
	svc.SetSessions(failingSessionStore{})
	token, _ := svc.IssueToken(user)
	err := svc.RevokeCurrentToken(context.Background(), token)
	if errx.Code(err) != errx.Code(errx.ServiceUnavailable("")) {
		t.Fatalf("吊销存储故障应返回 503，实际: %v", err)
	}
}

// 续期轮换：签发新 Token、旧 jti 立即吊销，新 jti 有效
func TestRefreshSessionRotatesJTI(t *testing.T) {
	svc, mgr, store, user := newSessionFixture(t)
	ctx := context.Background()
	oldToken, _ := svc.IssueToken(user)

	newToken, err := svc.RefreshSession(ctx, user.ID, jtiOf(t, mgr, oldToken))
	if err != nil {
		t.Fatalf("续期失败: %v", err)
	}
	oldJTI, newJTI := jtiOf(t, mgr, oldToken), jtiOf(t, mgr, newToken)
	if oldJTI == newJTI {
		t.Fatal("续期必须轮换 jti")
	}
	if revoked, _ := store.IsRevoked(ctx, oldJTI); !revoked {
		t.Fatal("旧 jti 续期后应吊销（防旧凭据续期即无限展期）")
	}
	if revoked, _ := store.IsRevoked(ctx, newJTI); revoked {
		t.Fatal("新 jti 不应被吊销")
	}
}

func TestRefreshSessionFailsClosed(t *testing.T) {
	svc, mgr, _, user := newSessionFixture(t)
	token, _ := svc.IssueToken(user)
	svc.SetSessions(failingSessionStore{})
	if _, err := svc.RefreshSession(context.Background(), user.ID, jtiOf(t, mgr, token)); errx.Code(err) != errx.Code(errx.ServiceUnavailable("")) {
		t.Fatalf("续期吊销失败应 503（不留双活会话），实际: %v", err)
	}
}

func TestRefreshSessionRejectsUnknownUser(t *testing.T) {
	svc, _, _, _ := newSessionFixture(t)
	if _, err := svc.RefreshSession(context.Background(), model.NewUUID(), "jti-x"); errx.Code(err) != errx.Code(errx.Unauthorized("")) {
		t.Fatalf("未知用户续期应 401，实际: %v", err)
	}
}
