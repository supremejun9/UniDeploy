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

// 实时可选清理：自建 GitOps 应用删除时勾选环境 → 校验 ArgoCD spec 一致 → 删应用（级联）
// → 删 GitOps values 目录 → 平台账删；spec 不一致时整体保留
func TestDeleteWithLiveCleanup(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	name := "ut-live-del"
	envName := "enva"
	valuesPath := "apps/" + envName + "/" + name + "/values.yaml"

	var argoDeletes atomic.Int32
	argoDeleted := atomic.Bool{}
	repo := model.GitLabRepo{Name: "cfg-live-del", URL: "", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	boundRepoURL := func() string { return repo.URL }
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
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
			// 真实 ArgoCD API 响应顶层无 project 字段（仅 spec.project），metadata 携带 uid
			"metadata": map[string]any{"name": name + "-" + envName, "uid": "ut-live-uid"},
			"spec": map[string]any{
				"project":     envName,
				"destination": map[string]any{"namespace": name, "server": "https://k8s.example.test"},
				"source": map[string]any{
					"repoURL": boundRepoURL(), "targetRevision": "main", "path": "templates/generic",
					"helm": map[string]any{"valueFiles": []string{valuesPath}},
				},
			},
		})
	}))
	defer argoSrv.Close()

	var gitCommits atomic.Int32
	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/tree"):
			if r.URL.Query().Get("page") != "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "values.yaml", "type": "blob", "path": valuesPath},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			actions, _ := body["actions"].([]any)
			if len(actions) == 0 {
				t.Error("commit without actions")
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
	env := &model.Environment{Name: envName, K8sClusterURL: "https://k8s.example.test", K8sKubeconfig: "test", ArgoCDURL: argoSrv.URL}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(env) })
	app := model.Application{Name: name, CreatedBy: "ut", GitOps: &model.GitOpsBinding{
		EnvironmentID: env.ID, Namespace: name, RepoURL: repo.URL, Revision: "main",
		ChartPath: "templates/generic", ValuesPath: valuesPath, Project: envName,
	}}
	if err := db.Create(&app).Error; err != nil {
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
	if err != nil || len(preview.Targets) != 1 || preview.Targets[0].ArgoApp != name+"-"+envName || preview.Targets[0].ValuesDir != "apps/"+envName+"/"+name || preview.Blocked != "" {
		t.Fatalf("preview mismatch: %+v err=%v", preview, err)
	}

	// spec 不一致：repoURL 被改 → 整体保留
	repoMismatch := &model.Application{ID: app.ID}
	_ = repoMismatch
	argoSrvMismatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": name + "-" + envName},
			"spec": map[string]any{"project": envName,
				"destination": map[string]any{"namespace": name},
				"source":      map[string]any{"repoURL": "https://other.example.test/x.git", "path": "templates/generic"}},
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

	// spec 一致：完整删除走幂等（ArgoCD 已删跳过）+ 删 Git 目录 + 平台账删
	if err := svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupArgoEnvIDs: []string{env.ID},
		CleanupGitEnvIDs: []string{env.ID}, CleanupConfirmed: name, Reason: "UT-201",
		User: middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}}); err != nil {
		t.Fatalf("live cleanup delete failed: %v", err)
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

// 非管理员不可实时清理；确认名不匹配拒绝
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
	if err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatalf("non-admin should be rejected, got %v", err)
	}
	err = svc.Delete(ctx, app.ID, DeleteApplicationInput{CleanupGitEnvIDs: []string{"e1"},
		CleanupConfirmed: "wrong", Reason: "x", User: middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}})
	if err == nil || !strings.Contains(err.Error(), "应用名") {
		t.Fatalf("wrong confirm name should be rejected, got %v", err)
	}
}
