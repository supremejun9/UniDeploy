package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
)

// 实时可选清理：自建 GitOps 应用删除时勾选环境 → 校验 ArgoCD Kustomize spec 一致
// → ① 先非级联删除 ArgoCD Application（cascade=false）并确认 404 不存在
// → ② 再清理 GitLab envs/<env>/<app>/ 目录下全部文件 → 平台账删；spec 不一致时整体保留
func TestDeleteWithLiveCleanup(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	name := "ut-live-del"
	envName := "enva"
	kustDir := "envs/" + envName + "/" + name

	var argoDeletes atomic.Int32
	argoDeleted := atomic.Bool{}
	repo := model.GitLabRepo{Name: "cfg-live-del", URL: "", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	boundRepoURL := func() string { return repo.URL }
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if r.URL.Query().Get("cascade") != "false" {
				t.Errorf("ArgoCD delete must be non-cascading (cascade=false), got query=%s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			argoDeletes.Add(1)
			argoDeleted.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/applications/"+name+"-"+envName) {
			t.Errorf("unexpected argo request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if argoDeleted.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":5,"message":"not found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": name + "-" + envName, "uid": "ut-live-uid"},
			"spec": map[string]any{
				"project":     envName,
				"destination": map[string]any{"namespace": name, "server": "https://k8s.example.test"},
				"source": map[string]any{
					"repoURL": boundRepoURL(), "targetRevision": "main", "path": kustDir,
				},
			},
		})
	}))
	defer argoSrv.Close()

	var gitCommits atomic.Int32
	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !argoDeleted.Load() && r.Method == http.MethodPost {
			t.Errorf("Git cleanup must only execute AFTER ArgoCD Application non-cascading delete is confirmed")
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/tree"):
			if r.URL.Query().Get("page") != "" && r.URL.Query().Get("page") != "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "kustomization.yaml", "type": "blob", "path": kustDir + "/kustomization.yaml"},
				{"name": "deployment.yaml", "type": "blob", "path": kustDir + "/deployment.yaml"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			actions, _ := body["actions"].([]any)
			if len(actions) != 2 {
				t.Errorf("expected 2 delete actions in %s, got %d", kustDir, len(actions))
			}
			gitCommits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1"})
		default:
			t.Errorf("unexpected git request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer gitSrv.Close()

	repo.URL = gitSrv.URL + "/team/config.git"
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&repo) })
	env := &model.Environment{Name: envName, K8sClusterURL: "https://k8s.example.test", K8sKubeconfig: "test", ArgoCDURL: argoSrv.URL, IsActive: true}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(env) })
	app := model.Application{Name: name, CreatedBy: "ut", GitOps: &model.GitOpsBinding{
		EnvironmentID: env.ID, Namespace: name, RepoURL: repo.URL, Revision: "main",
		KustomizePath: kustDir, ValuesPath: kustDir + "/kustomization.yaml", Project: envName,
	}}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	bindingRow := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: env.ID, Namespace: name, RepoURL: repo.URL, Revision: "main",
		KustomizePath: kustDir, ValuesPath: kustDir + "/kustomization.yaml", Project: envName, ArgoCDApplication: name + "-" + envName,
	}
	if err := db.Create(&bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Delete(&app)
	})

	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), envs: repository.NewEnvironmentRepository(db),
		gitlabs: repository.NewGitLabRepoRepository(db), gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
		audits: repository.NewAuditRepository(db), argo: DefaultArgoCDClientFactory,
		registry: registry.NewManager("", "", "", "")}

	// 预览：一条目标，无 blocked
	preview, err := svc.LiveCleanupTargets(ctx, app.ID)
	if err != nil || len(preview.Targets) != 1 || preview.Targets[0].ArgoApp != name+"-"+envName || preview.Targets[0].ValuesDir != kustDir || preview.Blocked != "" {
		t.Fatalf("preview mismatch: %+v err=%v", preview, err)
	}

	// spec 不一致：repoURL 被改 → 整体保留
	argoSrvMismatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": name + "-" + envName, "uid": "ut-live-uid"},
			"spec": map[string]any{"project": envName,
				"destination": map[string]any{"namespace": name},
				"source":      map[string]any{"repoURL": "https://other.example.test/x.git", "path": kustDir}},
		})
	}))
	defer argoSrvMismatch.Close()
	env.ArgoCDURL = argoSrvMismatch.URL
	_ = db.Save(env)
	err = svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupArgoEnvIDs: []string{env.ID},
		CleanupGitEnvIDs: []string{env.ID}, CleanupConfirmed: name, Reason: "UT-202",
		User: middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}})
	if err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("mismatch should abort cleanup, got %v", err)
	}
	if _, err := svc.apps.FindByID(ctx, app.ID); err != nil {
		t.Fatalf("app must survive mismatched cleanup: %v", err)
	}

	// 仅删 ArgoCD：Git 目录保留（gitCommits=0）
	env.ArgoCDURL = argoSrv.URL
	_ = db.Save(env)
	if err := svc.cleanupLiveTargets(ctx, app.ID, DeleteApplicationInput{CleanupArgoEnvIDs: []string{env.ID},
		CleanupConfirmed: name, Reason: "UT-203", User: middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}}); err != nil {
		t.Fatalf("argo-only cleanup failed: %v", err)
	}
	if argoDeletes.Load() != 1 || gitCommits.Load() != 0 {
		t.Fatalf("argo-only: argoDeletes=%d gitCommits=%d", argoDeletes.Load(), gitCommits.Load())
	}

	// spec 一致：运维角色完整删除走幂等（ArgoCD 已删跳过）+ 删 Git 目录 + 平台账删
	if err := svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupArgoEnvIDs: []string{env.ID},
		CleanupGitEnvIDs: []string{env.ID}, CleanupConfirmed: name, Reason: "UT-201",
		User: middleware.CurrentUser{ID: model.NewUUID(), Username: "ops-user", Role: model.RoleOps}}); err != nil {
		t.Fatalf("ops live cleanup delete failed: %v", err)
	}
	if argoDeletes.Load() != 1 || gitCommits.Load() != 1 {
		t.Fatalf("argoDeletes=%d gitCommits=%d", argoDeletes.Load(), gitCommits.Load())
	}
	if _, err := svc.apps.FindByID(ctx, app.ID); err == nil {
		t.Fatal("app should be soft-deleted after live cleanup")
	}
	var audits int64
	db.Model(&model.AuditLog{}).Where("action = ? AND resource_id = ?", model.AuditApplicationLiveCleanup, app.ID).Count(&audits)
	if audits != 2 {
		t.Fatalf("live cleanup audit = %d", audits)
	}
}

// 非管理员/运维不可实时清理；确认名不匹配拒绝（含多角色 ops 放行校验）
func TestDeleteLiveCleanupGuards(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	app := model.Application{Name: "ut-live-guard", CreatedBy: "ut", GitOps: &model.GitOpsBinding{EnvironmentID: "e1"}}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&app) })
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), envs: repository.NewEnvironmentRepository(db)}
	err := svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupArgoEnvIDs: []string{"e1"},
		CleanupConfirmed: "ut-live-guard", Reason: "x", User: middleware.CurrentUser{ID: model.NewUUID(), Username: "dev", Role: model.RoleDeveloper}})
	if err == nil || !strings.Contains(err.Error(), "管理员或运维") {
		t.Fatalf("developer should be rejected, got %v", err)
	}
	// 运维角色与多角色含 ops 的用户均通过角色门禁（进入应用名确认校验）
	for _, u := range []middleware.CurrentUser{
		{ID: model.NewUUID(), Username: "ops", Role: model.RoleOps},
		{ID: model.NewUUID(), Username: "multi-ops", Role: model.RoleDeveloper, Roles: []string{model.RoleDeveloper, model.RoleOps}},
		{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin},
	} {
		err = svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupGitEnvIDs: []string{"e1"},
			CleanupConfirmed: "wrong", Reason: "x", User: u})
		if err == nil || !strings.Contains(err.Error(), "应用名") {
			t.Fatalf("user %s wrong confirm name should be rejected with name check, got %v", u.Username, err)
		}
	}
}

// 纯单测（不依赖 DB）：验证实时清理角色门禁与审计构造允许 admin/ops（含多角色）并拒绝 developer
func TestLiveCleanupRoleAndAuditGuards(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		user    middleware.CurrentUser
		allowed bool
	}{
		{"admin", middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}, true},
		{"ops", middleware.CurrentUser{ID: model.NewUUID(), Username: "ops", Role: model.RoleOps}, true},
		{"multi-ops", middleware.CurrentUser{ID: model.NewUUID(), Username: "u", Role: model.RoleDeveloper, Roles: []string{model.RoleDeveloper, model.RoleOps}}, true},
		{"multi-admin", middleware.CurrentUser{ID: model.NewUUID(), Username: "u", Role: model.RoleDeveloper, Roles: []string{model.RoleDeveloper, model.RoleAdmin}}, true},
		{"developer", middleware.CurrentUser{ID: model.NewUUID(), Username: "dev", Role: model.RoleDeveloper}, false},
	}
	for _, tc := range cases {
		if got := canLiveCleanupUser(tc.user); got != tc.allowed {
			t.Errorf("%s: canLiveCleanupUser=%v, want %v", tc.name, got, tc.allowed)
		}
		audit, err := newLiveCleanupAudit(ctx, tc.user, model.AuditApplicationLiveCleanup, "application", "app-1", "工单 OPS-1", "127.0.0.1")
		if tc.allowed {
			if err != nil || audit == nil {
				t.Errorf("%s: newLiveCleanupAudit failed: audit=%v err=%v", tc.name, audit, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "管理员或运维") {
			t.Errorf("%s: expected forbidden error, got %v", tc.name, err)
		}
	}
	// 原历史清单核验审计仍保持仅管理员可用
	if _, err := newLifecycleAudit(ctx, middleware.CurrentUser{ID: model.NewUUID(), Username: "ops", Role: model.RoleOps},
		model.AuditApplicationResumeDelete, "application", "app-1", "工单 OPS-2", "127.0.0.1"); err == nil {
		t.Error("newLifecycleAudit must remain admin-only")
	}
}
