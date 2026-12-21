package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// [P0-2] 非 admin 持有 users:manage 尝试授予 admin 或在未装配权限服务时授角色，均必须 fail-closed 403
func TestUserHandlerRoleGrantCeiling(t *testing.T) {
	h := NewUserHandler(nil, nil)

	t.Run("非 admin 邀请 admin 角色返回 403", func(t *testing.T) {
		r := gin.New()
		r.POST("/users", func(c *gin.Context) {
			c.Set(middleware.CtxUserID, model.NewUUID())
			c.Set(middleware.CtxUsername, "hr-user")
			c.Set(middleware.CtxUserRole, "hr-custom")
			c.Set(middleware.CtxUserRoles, []string{"hr-custom"})
			h.Invite(c)
		})
		body, _ := json.Marshal(InviteUserRequest{Username: "newbie", Role: model.RoleAdmin})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/users", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("期望 403 Forbidden，实际 %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("非 admin 授予 ops 角色在 perms 未装配时 fail-closed 返回 403", func(t *testing.T) {
		r := gin.New()
		r.PUT("/users/:id/roles", func(c *gin.Context) {
			c.Set(middleware.CtxUserID, model.NewUUID())
			c.Set(middleware.CtxUsername, "hr-user")
			c.Set(middleware.CtxUserRole, "hr-custom")
			c.Set(middleware.CtxUserRoles, []string{"hr-custom"})
			h.SetRoles(c)
		})
		body, _ := json.Marshal(SetRolesRequest{Roles: []string{model.RoleOps}})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/users/"+model.NewUUID()+"/roles", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("期望 403 Forbidden，实际 %d: %s", w.Code, w.Body.String())
		}
	})
}

// [P0-1] 新注册的应用维度 Pod 网络测试写路由必须纳入审计覆盖（ValidateAuditCoverage 零漏报）
func TestNewWriteRoutesAuditCoverage(t *testing.T) {
	r := gin.New()
	r.POST("/api/v1/applications/:id/pods/:namespace/:name/network-test", func(c *gin.Context) {})
	r.GET("/api/v1/users/options", func(c *gin.Context) {})
	if missing := middleware.ValidateAuditCoverage(r.Routes()); len(missing) > 0 {
		t.Fatalf("新增写路由未纳入审计覆盖: %v", missing)
	}
}
