package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
)

func inviteUserForAuth(t *testing.T, server *gin.Engine, username string) (userID, initialPassword string) {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/users", adminTok, map[string]any{
		"username": username,
		"email":    username + "@test.local",
		"role":     "developer",
	}), http.StatusCreated, 0)
	var resp struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		InitialPassword string `json:"initial_password"`
	}
	if err := json.Unmarshal(env.Data, &resp); err != nil {
		t.Fatalf("解析邀请结果失败: %v", err)
	}
	return resp.User.ID, resp.InitialPassword
}

// TestChangePasswordAndTokenRevocation 修改密码 → 旧 Token 吊销、新 Token 可用
func TestChangePasswordAndTokenRevocation(t *testing.T) {
	server := newTestServer(t)
	t.Cleanup(func() {
		testDB.Unscoped().Where("username = ?", "pwd-user").Delete(&model.User{})
	})

	userID, initialPassword := inviteUserForAuth(t, server, "pwd-user")
	if userID == "" || initialPassword == "" {
		t.Fatal("邀请用户失败")
	}

	// 登录拿旧 Token（token 经 HttpOnly Set-Cookie 下发，响应体不再返回）
	w := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
		"username": "pwd-user", "password": initialPassword,
	})
	requireEnvelope(t, w, http.StatusOK, 0)
	loginToken := sessionTokenOf(t, w)
	if loginToken == "" {
		t.Fatal("登录未下发会话 Cookie")
	}

	t.Run("旧密码不正确返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/profile/password", loginToken, map[string]any{
			"old_password": "wrong-old-pass1", "new_password": "NewPass456",
		}), http.StatusBadRequest, 40001)
	})

	t.Run("新密码不满足策略返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/profile/password", loginToken, map[string]any{
			"old_password": initialPassword, "new_password": "12345678",
		}), http.StatusBadRequest, 40001)
	})

	var newToken string
	t.Run("修改成功下发新会话 Cookie", func(t *testing.T) {
		w := doRequest(t, server, http.MethodPut, "/api/v1/profile/password", loginToken, map[string]any{
			"old_password": initialPassword, "new_password": "NewPass456",
		})
		requireEnvelope(t, w, http.StatusOK, 0)
		newToken = sessionTokenOf(t, w)
		if newToken == "" {
			t.Fatal("改密成功应下发新会话 Cookie")
		}
	})

	t.Run("旧 Token 已被吊销", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/profile", loginToken, nil), http.StatusUnauthorized, 40101)
	})

	t.Run("新 Token 可用", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/profile", newToken, nil), http.StatusOK, 0)
		// 响应结构为 data={user, permissions}（与前端 fetchProfile 约定一致）
		var profile struct {
			User struct {
				Username string `json:"username"`
			} `json:"user"`
		}
		if err := json.Unmarshal(env.Data, &profile); err != nil {
			t.Fatalf("解析 profile 失败: %v", err)
		}
		if profile.User.Username != "pwd-user" {
			t.Fatalf("新 Token 应可访问 profile，实际 username=%v", profile.User.Username)
		}
	})

	t.Run("会话 Cookie 通道可用", func(t *testing.T) {
		// 浏览器主通道：不带 Authorization 头，仅凭 HttpOnly Cookie 认证
		req := httptest.NewRequest(http.MethodGet, "/api/v1/profile", nil)
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: newToken})
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		requireEnvelope(t, rec, http.StatusOK, 0)
	})

	t.Run("新密码可登录", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": "pwd-user", "password": "NewPass456",
		}), http.StatusOK, 0)
	})
}

// TestDeletedUserTokenRejected 已删除用户的 Token 立即失效
func TestDeletedUserTokenRejected(t *testing.T) {
	server := newTestServer(t)
	t.Cleanup(func() {
		testDB.Unscoped().Where("username = ?", "del-user").Delete(&model.User{})
	})

	userID, initialPassword := inviteUserForAuth(t, server, "del-user")

	w := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
		"username": "del-user", "password": initialPassword,
	})
	requireEnvelope(t, w, http.StatusOK, 0)
	loginToken := sessionTokenOf(t, w)
	if loginToken == "" {
		t.Fatal("登录未下发会话 Cookie")
	}

	// 删除前 Token 可用
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications", loginToken, nil), http.StatusOK, 0)

	// 删除用户
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/users/"+userID, adminTok, nil), http.StatusOK, 0)

	// 删除后旧 Token 立即 401
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications", loginToken, nil), http.StatusUnauthorized, 40101)
}
