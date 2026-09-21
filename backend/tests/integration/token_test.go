package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// createAPIToken 通过 API 创建个人 token 并返回明文（仅此一次）
func createAPIToken(t *testing.T, server *gin.Engine, name string, scopes []string) (secret string, tokenID string) {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/tokens", developerTok, map[string]any{
		"name":   name,
		"scopes": scopes,
	}), http.StatusCreated, 0)
	var created struct {
		Secret string `json:"secret"`
		Token  struct {
			ID string `json:"id"`
		} `json:"token"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil {
		t.Fatalf("解析创建结果失败: %v", err)
	}
	if !strings.HasPrefix(created.Secret, "unid_") || len(created.Secret) != len("unid_")+64 {
		t.Fatalf("明文 token 应为 unid_+64 hex，实际长度 %d", len(created.Secret))
	}
	return created.Secret, created.Token.ID
}

func TestAPITokenLifecycleAndScopes(t *testing.T) {
	server := newTestServer(t)
	engine := server

	t.Run("创建 token 仅返回一次明文", func(t *testing.T) {
		secret, id := createAPIToken(t, server, "ci-token", []string{"read", "deploy"})
		if secret == "" || id == "" {
			t.Fatal("应返回明文与 token ID")
		}
		// 列表不回传明文/哈希
		env := requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/tokens", developerTok, nil), http.StatusOK, 0)
		var tokens []map[string]any
		if err := json.Unmarshal(env.Data, &tokens); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(tokens) != 1 {
			t.Fatalf("应有 1 个 token，实际 %d", len(tokens))
		}
		if _, has := tokens[0]["token_hash"]; has {
			t.Fatal("列表不应返回 token 哈希")
		}
	})

	readOnly, _ := createAPIToken(t, server, "read-token", []string{"read"})
	t.Run("read scope 可访问 GET", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/applications", readOnly, nil), http.StatusOK, 0)
	})

	t.Run("read scope 调 POST /deployments 得 403", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, engine, http.MethodPost, "/api/v1/deployments", readOnly, map[string]any{
			"application_id": "00000000-0000-0000-0000-00000000e001",
			"environment_id": "00000000-0000-0000-0000-00000000e002",
			"image_tag":      "v1",
		}), http.StatusForbidden, 40301)
	})

	t.Run("scope 未覆盖的写操作 403", func(t *testing.T) {
		// read scope 尝试创建应用（POST，非 deploy scope 路由）
		requireEnvelope(t, doRequest(t, engine, http.MethodPost, "/api/v1/applications", readOnly, map[string]any{
			"name":     "nope",
			"git_repo": "https://git.example.com/x.git",
		}), http.StatusForbidden, 40301)
	})

	t.Run("deploy scope 放行部署提交", func(t *testing.T) {
		deploySecret, _ := createAPIToken(t, server, "deploy-token", []string{"deploy"})
		// scope gate 放行后进入业务校验：不存在的应用 → 404（而非 403 scope 拒绝）
		requireEnvelope(t, doRequest(t, engine, http.MethodPost, "/api/v1/deployments", deploySecret, map[string]any{
			"application_id": "00000000-0000-0000-0000-00000000e010",
			"environment_id": "00000000-0000-0000-0000-00000000e011",
			"image_tag":      "v1",
		}), http.StatusNotFound, 40401)
	})

	t.Run("无效 token 凭证被拒", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/applications", "unid_"+strings.Repeat("0", 64), nil), http.StatusUnauthorized, 40101)
	})

	t.Run("删除后 token 即时失效且不可越权删除", func(t *testing.T) {
		secret, id := createAPIToken(t, server, "revoke-me", []string{"read"})
		requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/applications", secret, nil), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, engine, http.MethodDelete, "/api/v1/tokens/"+id, developerTok, nil), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/applications", secret, nil), http.StatusUnauthorized, 40101)
		// 他人 token：admin 删除 developer 的 token 返回 404（归属防护）
		_, otherID := createAPIToken(t, server, "other-token", []string{"read"})
		requireEnvelope(t, doRequest(t, engine, http.MethodDelete, "/api/v1/tokens/"+otherID, adminTok, nil), http.StatusNotFound, 40401)
	})

	t.Run("token 创建/使用入审计库", func(t *testing.T) {
		secret, _ := createAPIToken(t, server, "audit-token", []string{"read"})
		requireEnvelope(t, doRequest(t, engine, http.MethodGet, "/api/v1/applications", secret, nil), http.StatusOK, 0)
		// 审计为异步写入，轮询等待
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			var count int64
			if err := testDB.Model(&model.AuditLog{}).
				Where("action IN ? AND actor_username = ?", []string{"token.create", "token.use"}, "dev-user").
				Count(&count).Error; err == nil && count >= 2 {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("10 秒内未出现 token.create 与 token.use 审计记录")
	})
}

// TestAPITokenDisabledUser 验收标准（任务包 09 R21）：禁用用户 token 即时 401
func TestAPITokenDisabledUser(t *testing.T) {
	server := newTestServer(t)

	// 专用用户（避免污染 TestMain 的固定用户）：直接建库记录 + service 层签发 token
	user := model.User{
		ID:       "00000000-0000-0000-0000-00000000a100",
		Username: "token-disabled-user",
		Role:     model.RoleDeveloper,
	}
	if err := testDB.Create(&user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	t.Cleanup(func() {
		testDB.Unscoped().Delete(&model.APIToken{}, "user_id = ?", user.ID)
		testDB.Unscoped().Where("id = ?", user.ID).Delete(&model.User{})
	})

	tokenSvc := service.NewTokenService(repository.NewAPITokenRepository(testDB), repository.NewUserRepository(testDB))
	created, err := tokenSvc.Create(context.Background(), user.ID, service.CreateInput{
		Name:   "it",
		Scopes: []string{"read"},
	})
	if err != nil {
		t.Fatalf("签发 token 失败: %v", err)
	}
	// 用户有效时 token 可用
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications", created.Secret, nil), http.StatusOK, 0)

	// 软删（禁用）用户：token 即时 401（API Token 不看 token_version，仅看用户有效性）
	if err := testDB.Delete(&model.User{}, "id = ?", user.ID).Error; err != nil {
		t.Fatalf("禁用用户失败: %v", err)
	}
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications", created.Secret, nil), http.StatusUnauthorized, 40101)
}
