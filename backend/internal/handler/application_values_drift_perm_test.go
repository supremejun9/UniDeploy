package handler

import (
	"bytes"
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
)

// TestGitOpsSyncPolicyAndIgnoreFieldsEnforceEnvPermission 验证 P1-9：
// UpdateGitOpsSyncPolicy / PutGitOpsIgnoreFields / AppendDriftIgnoreFields 必须执行 CheckEnvPermission（EnvActionEditConfig），
// 拦截封网环境（409）与角色受限环境（403）。
func TestGitOpsSyncPolicyAndIgnoreFieldsEnforceEnvPermission(t *testing.T) {
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		t.Fatal(err)
	}
	db, err := testdb.Open("ut_handler_gitops_perm", nil)
	if err != nil {
		if testdb.IsMigrateError(err) {
			t.Fatal(err)
		}
		t.Skipf("跳过数据库测试（TEST_DB_URL 不可达）: %v", err)
	}
	if err := db.AutoMigrate(
		&model.User{}, &model.Application{}, &model.ApplicationMember{},
		&model.Environment{}, &model.ApplicationGitOpsBinding{},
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
		Name:          "gp-frozen-" + suffix,
		IsActive:      true,
		IsFrozen:      true,
		FreezeReason:  "封网禁改策略",
		K8sClusterURL: "https://k8s.local",
		ArgoCDURL:     "https://argo.local",
		RegistryURL:   "https://harbor.local",
	}
	gatedEnv := &model.Environment{
		Name:               "gp-gated-" + suffix,
		IsActive:           true,
		AllowedDeployRoles: model.StringList{model.RoleQA, model.RoleOps},
		K8sClusterURL:      "https://k8s.local",
		ArgoCDURL:          "https://argo.local",
		RegistryURL:        "https://harbor.local",
	}
	app := &model.Application{Name: "gp-app-" + suffix, GitRepo: "https://git.local/gp.git", CreatedBy: "admin"}
	devOwner := &model.User{Username: "gp-owner-" + suffix, Email: "gp-owner-" + suffix + "@test.local", Role: model.RoleDeveloper}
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
	for _, env := range []*model.Environment{frozenEnv, gatedEnv} {
		b := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     env.ID,
			Namespace:         app.Name,
			RepoURL:           "https://git.local/gitops.git",
			Revision:          "main",
			KustomizePath:     "envs/" + env.Name + "/" + app.Name,
			ArgoCDApplication: app.Name + "-" + env.Name,
		}
		if err := tx.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}

	appsRepo := repository.NewApplicationRepository(tx)
	envsRepo := repository.NewEnvironmentRepository(tx)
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
	h := NewApplicationHandler(appSvc, memberSvc)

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
		r.PUT("/api/v1/applications/:id/gitops/sync-policy", h.UpdateGitOpsSyncPolicy)
		r.PUT("/api/v1/applications/:id/gitops/ignore-fields", h.PutGitOpsIgnoreFields)
		r.POST("/api/v1/dashboard/drift/ignore-fields", h.AppendDriftIgnoreFields)
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. UpdateGitOpsSyncPolicy：封网 409、受限角色 403
	if w := callAs(devOwner, http.MethodPut, "/api/v1/applications/"+app.ID+"/gitops/sync-policy",
		`{"environment_id":"`+frozenEnv.ID+`","auto_sync":true}`); w.Code != http.StatusConflict {
		t.Fatalf("UpdateGitOpsSyncPolicy on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodPut, "/api/v1/applications/"+app.ID+"/gitops/sync-policy",
		`{"environment_id":"`+gatedEnv.ID+`","auto_sync":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("UpdateGitOpsSyncPolicy on gated env expected 403, got %d: %s", w.Code, w.Body.String())
	}

	// 2. PutGitOpsIgnoreFields：封网 409、受限角色 403
	if w := callAs(devOwner, http.MethodPut, "/api/v1/applications/"+app.ID+"/gitops/ignore-fields",
		`{"environment_id":"`+frozenEnv.ID+`","fields":["/spec/replicas"]}`); w.Code != http.StatusConflict {
		t.Fatalf("PutGitOpsIgnoreFields on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodPut, "/api/v1/applications/"+app.ID+"/gitops/ignore-fields",
		`{"environment_id":"`+gatedEnv.ID+`","fields":["/spec/replicas"]}`); w.Code != http.StatusForbidden {
		t.Fatalf("PutGitOpsIgnoreFields on gated env expected 403, got %d: %s", w.Code, w.Body.String())
	}

	// 3. AppendDriftIgnoreFields：封网 409、受限角色 403
	if w := callAs(devOwner, http.MethodPost, "/api/v1/dashboard/drift/ignore-fields",
		`{"environment":"`+frozenEnv.Name+`","application":"`+app.Name+`-`+frozenEnv.Name+`","fields":["/spec/replicas"]}`); w.Code != http.StatusConflict {
		t.Fatalf("AppendDriftIgnoreFields on frozen env expected 409, got %d: %s", w.Code, w.Body.String())
	}
	if w := callAs(devOwner, http.MethodPost, "/api/v1/dashboard/drift/ignore-fields",
		`{"environment":"`+gatedEnv.Name+`","application":"`+app.Name+`-`+gatedEnv.Name+`","fields":["/spec/replicas"]}`); w.Code != http.StatusForbidden {
		t.Fatalf("AppendDriftIgnoreFields on gated env expected 403, got %d: %s", w.Code, w.Body.String())
	}
}
