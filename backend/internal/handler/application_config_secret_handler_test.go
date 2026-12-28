package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/k8s"
)

// TestSecretUpdateDeleteSyncEnforceEnvPermission 验证 P0-4：
// UpdateSecret / DeleteSecret / SyncSecret 必须加载目标 Secret 所在环境并强制执行 CheckEnvPermission（EnvActionEditConfig），
// 封网环境返回 409、受限角色返回 403，未落库修改且不触发集群同步。
func TestSecretUpdateDeleteSyncEnforceEnvPermission(t *testing.T) {
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		t.Fatal(err)
	}
	db, err := testdb.Open("ut_handler_secret_perm", nil)
	if err != nil {
		if testdb.IsMigrateError(err) {
			t.Fatal(err)
		}
		t.Skipf("跳过数据库测试（TEST_DB_URL 不可达）: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Application{}, &model.ApplicationMember{},
		&model.Environment{}, &model.ApplicationSecret{}, &model.ApplicationGitOpsBinding{},
		&model.DeploymentRecord{}, &model.Pipeline{},
	); err != nil {
		t.Fatal(err)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	suffix := model.NewUUID()[:6]
	frozenEnv := &model.Environment{
		Name:          "sec-frozen-" + suffix,
		IsActive:      true,
		IsFrozen:      true,
		FreezeReason:  "大促封网窗口",
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     "https://argo.local",
		RegistryURL:   "https://harbor.local",
	}
	gatedEnv := &model.Environment{
		Name:               "sec-gated-" + suffix,
		IsActive:           true,
		AllowedDeployRoles: model.StringList{model.RoleQA, model.RoleOps},
		K8sClusterURL:      "https://k8s.local",
		ArgoCDURL:          "https://argo.local",
		RegistryURL:        "https://harbor.local",
	}
	app := &model.Application{Name: "sec-app-" + suffix, GitRepo: "https://git.local/sec.git", CreatedBy: "admin"}
	devOwner := &model.User{Username: "sec-owner-" + suffix, Email: "sec-owner-" + suffix + "@test.local", Role: model.RoleDeveloper}
	for _, row := range []any{frozenEnv, gatedEnv, app, devOwner} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Create(&model.ApplicationMember{
		ApplicationID: app.ID, UserID: devOwner.ID, Role: model.AppMemberRoleOwner,
	}).Error; err != nil {
		t.Fatal(err)
	}

	frozenSec := &model.ApplicationSecret{
		ApplicationID: app.ID, EnvironmentID: frozenEnv.ID, SecretName: "db-frozen", CreatedBy: "admin", UpdatedBy: "admin",
	}
	_ = frozenSec.SetPlainData(map[string]string{"DB_PASS": "old"})
	gatedSec := &model.ApplicationSecret{
		ApplicationID: app.ID, EnvironmentID: gatedEnv.ID, SecretName: "db-gated", CreatedBy: "admin", UpdatedBy: "admin",
	}
	_ = gatedSec.SetPlainData(map[string]string{"DB_PASS": "old"})
	for _, sec := range []*model.ApplicationSecret{frozenSec, gatedSec} {
		if err := tx.Create(sec).Error; err != nil {
			t.Fatal(err)
		}
	}

	appsRepo := repository.NewApplicationRepository(tx)
	envsRepo := repository.NewEnvironmentRepository(tx)
	secRepo := repository.NewApplicationSecretRepository(tx)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	memberSvc := service.NewApplicationMemberService(
		repository.NewApplicationMemberRepository(tx),
		appsRepo,
		repository.NewDeploymentRepository(tx),
		repository.NewPipelineRepository(tx),
		repository.NewUserRepository(tx),
	)
	appSvc := service.NewApplicationService(appsRepo, nil, nil, envsRepo, nil, nil, nil)
	appSvc.SetMemberGate(memberSvc)
	appSvc.SetGitOpsBindingRepo(bindingsRepo)

	syncCalls := 0
	secSvc := service.NewApplicationConfigSecretService(appSvc, secRepo, appsRepo, envsRepo, bindingsRepo)
	secSvc.ApplySecretFn = func(context.Context, []byte, string, string, corev1.SecretType, map[string][]byte, string, k8s.SecretApplyOptions) error {
		syncCalls++
		return nil
	}
	h := NewApplicationConfigSecretHandler(secSvc, appSvc, memberSvc)

	gin.SetMode(gin.TestMode)
	callAs := func(u *model.User, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(middleware.CtxUserID, u.ID)
			c.Set(middleware.CtxUsername, u.Username)
			c.Set(middleware.CtxUserRole, u.Role)
			c.Set(middleware.CtxUserRoles, []string{u.Role})
			c.Next()
		})
		r.PUT("/api/v1/applications/:id/secrets/:secretId", h.UpdateSecret)
		r.DELETE("/api/v1/applications/:id/secrets/:secretId", h.DeleteSecret)
		r.POST("/api/v1/applications/:id/secrets/:secretId/sync", h.SyncSecret)
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. 封网环境：Update / Delete / Sync 全部返回 409 Conflict
	frozenBase := "/api/v1/applications/" + app.ID + "/secrets/" + frozenSec.ID
	if w := callAs(devOwner, http.MethodPut, frozenBase, `{"data":{"DB_PASS":"new"}}`); w.Code != http.StatusConflict {
		t.Fatalf("UpdateSecret on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodDelete, frozenBase, ""); w.Code != http.StatusConflict {
		t.Fatalf("DeleteSecret on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodPost, frozenBase+"/sync", ""); w.Code != http.StatusConflict {
		t.Fatalf("SyncSecret on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}

	// 2. 角色控版环境（仅允许 qa/ops）：developer（即便是应用 owner）执行 Update / Delete / Sync 全部返回 403 Forbidden
	gatedBase := "/api/v1/applications/" + app.ID + "/secrets/" + gatedSec.ID
	if w := callAs(devOwner, http.MethodPut, gatedBase, `{"data":{"DB_PASS":"new"}}`); w.Code != http.StatusForbidden {
		t.Fatalf("UpdateSecret on role-restricted env expected 403, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodDelete, gatedBase, ""); w.Code != http.StatusForbidden {
		t.Fatalf("DeleteSecret on role-restricted env expected 403, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodPost, gatedBase+"/sync", ""); w.Code != http.StatusForbidden {
		t.Fatalf("SyncSecret on role-restricted env expected 403, got %d: %s", w.Code, w.Body.String())
	}
	if syncCalls != 0 {
		t.Fatalf("rejected requests must not sync to cluster, got syncCalls=%d", syncCalls)
	}
}
