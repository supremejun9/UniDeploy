package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

func TestTakeoverBindingValidation(t *testing.T) {
	env := &model.Environment{ID: "env-id", Name: "dev"}
	item := &model.TakeoverItem{AppName: "office-bpm", Namespace: "kr-local", ArgoCDAppName: "office-bpm-dev"}
	render := func() map[string]any {
		live, rerr := takeover.RenderTakeoverApplication(takeover.ArgoAppConfig{
			Name:                 item.ArgoCDAppName,
			Project:              "dev",
			AppName:              item.AppName,
			SystemNamespace:      "argocd",
			DestinationNamespace: item.Namespace,
			RepoURL:              "https://git.example.com/gitops.git",
			Branch:               "master",
			KustomizePath:        "envs/dev/office-bpm",
			EnvironmentName:      "dev",
		})
		if rerr != nil {
			t.Fatalf("渲染失败: %v", rerr)
		}
		return live
	}
	for _, tc := range []struct {
		name    string
		mutate  func(map[string]any)
		invalid bool
	}{
		{"valid", func(m map[string]any) {}, false},
		{"wrong namespace", func(m map[string]any) {
			m["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "other"
		}, true},
		{"not takeover", func(m map[string]any) {
			delete(m["metadata"].(map[string]any)["labels"].(map[string]any), takeover.LabelTakeover)
		}, true},
		{"wrong kustomize path", func(m map[string]any) {
			m["spec"].(map[string]any)["source"].(map[string]any)["path"] = "envs/dev/other"
		}, true},
		{"unexpected helm source", func(m map[string]any) {
			m["spec"].(map[string]any)["source"].(map[string]any)["helm"] = map[string]any{"valueFiles": []any{"values.yaml"}}
		}, true},
		{"missing source", func(m map[string]any) { delete(m["spec"].(map[string]any), "source") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := render()
			tc.mutate(live)
			b, err := takeoverBinding(live, item, env)
			if (err != nil) != tc.invalid {
				t.Fatalf("binding=%+v err=%v", b, err)
			}
			if !tc.invalid && (b.Project != "dev" || b.Namespace != "kr-local" || b.ChartPath != "envs/dev/office-bpm") {
				t.Fatalf("wrong binding: %+v", b)
			}
		})
	}
}

func TestTakeoverRegistrationPersistence(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Application{}, &model.ApplicationMember{}, &model.TakeoverTask{}, &model.TakeoverItem{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"new", "deleted", "conflict", "failed"} {
		t.Run(scenario, func(t *testing.T) {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			defer tx.Rollback()
			name := fmt.Sprintf("register-%d", time.Now().UnixNano())
			user := model.User{Username: name, Role: "admin"}
			mustCreate(t, tx, &user)
			task := model.TakeoverTask{EnvID: model.NewUUID(), CreatedBy: name, Status: "success"}
			mustCreate(t, tx, &task)
			kustDir := "envs/zh/" + name
			item := model.TakeoverItem{TaskID: task.ID, AppName: name, Namespace: "kr-local", Status: "success", ArgoCDAppName: name + "-zh", KustomizePath: kustDir, ChartPath: kustDir}
			if scenario == "failed" {
				item.Status = "failed"
			}
			mustCreate(t, tx, &item)
			var oldID string
			if scenario == "deleted" || scenario == "conflict" {
				old := model.Application{Name: name, GitRepo: "https://source.example/repo.git", CreatedBy: "old-owner"}
				mustCreate(t, tx, &old)
				oldID = old.ID
				if scenario == "deleted" {
					if err := tx.Delete(&old).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			binding := model.TakeoverBinding{EnvironmentID: task.EnvID, Namespace: "kr-local", ArgoCDApplication: item.ArgoCDAppName, RepoURL: "https://git.example/gitops.git", Revision: "master", ChartPath: kustDir, ValuesPath: kustDir + "/kustomization.yaml", Project: "zh"}
			repo := repository.NewTakeoverRepository(tx)
			app, err := repo.RegisterApplication(context.Background(), item.ID, binding, "fixture-uid", "https://argo.example")
			if scenario == "conflict" || scenario == "failed" {
				if err == nil {
					t.Fatal("expected conflict")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if app.ID == oldID || app.GitRepo != "" || len(app.GitOpsBindings) != 1 || app.GitOpsBindings[0].Origin != model.GitOpsOriginImported {
				t.Fatalf("bad v2.0 direct imported binding registration: %+v", app)
			}
			again, err := repo.RegisterApplication(context.Background(), item.ID, binding, "fixture-uid", "https://argo.example")
			if err != nil || again.ID != app.ID {
				t.Fatalf("not idempotent: %v", err)
			}
			var count int64
			tx.Model(&model.Application{}).Where("name = ?", name).Count(&count)
			if count != 1 {
				t.Fatalf("app count %d", count)
			}
			tx.Model(&model.ApplicationMember{}).Where("application_id = ? AND user_id = ? AND role = ?", app.ID, user.ID, "owner").Count(&count)
			if count != 1 {
				t.Fatalf("owner count %d", count)
			}
			if err := tx.First(&item, "id = ?", item.ID).Error; err != nil {
				t.Fatal(err)
			}
			if item.ApplicationID != app.ID {
				t.Fatal("missing item link")
			}
			binding.Namespace = "other"
			if _, err := repo.RegisterApplication(context.Background(), item.ID, binding, "fixture-uid", "https://argo.example"); err == nil {
				t.Fatal("must not overwrite binding")
			}
		})
	}
}

func TestRegisterTaskFailedRegistrations(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Environment{}, &model.Application{}, &model.ApplicationMember{}, &model.TakeoverTask{}, &model.TakeoverItem{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := fmt.Sprintf("batch-reg-%d", time.Now().UnixNano())
	kustDir := "envs/" + name + "/" + name
	cfg := takeover.ArgoAppConfig{
		Name:                 name + "-zh",
		Project:              "dev",
		AppName:              name,
		SystemNamespace:      "argocd",
		DestinationNamespace: "kr-local",
		RepoURL:              "https://git.example/gitops.git",
		Branch:               "master",
		KustomizePath:        kustDir,
		EnvironmentName:      name,
	}
	missingAppName := name + "-missing-zh"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" {
			t.Errorf("unexpected external call: %s %s", r.Method, r.URL)
			w.WriteHeader(404)
			return
		}
		switch r.URL.Path {
		case "/api/v1/applications/" + cfg.Name:
			manifest, merr := takeover.RenderTakeoverApplication(cfg)
			if merr != nil {
				t.Errorf("渲染失败: %v", merr)
			}
			manifest["metadata"].(map[string]any)["uid"] = "batch-registration-fixture-uid"
			_ = json.NewEncoder(w).Encode(manifest)
		case "/api/v1/applications/" + missingAppName:
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected external call: %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	env := model.Environment{Name: name, ArgoCDURL: server.URL, K8sClusterURL: "https://unused.invalid", IsActive: true}
	mustCreate(t, tx, &env)
	task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: "success"}
	mustCreate(t, tx, &task)
	registeredAppID := model.NewUUID()
	registered := model.TakeoverItem{TaskID: task.ID, AppName: name + "-done", Namespace: "kr-local", Status: "success", ArgoCDAppName: "unused-zh", ApplicationID: registeredAppID}
	pending := model.TakeoverItem{TaskID: task.ID, AppName: name, Namespace: "kr-local", Status: "success", ArgoCDAppName: cfg.Name, KustomizePath: kustDir, ChartPath: kustDir}
	pending.ArgoUID, pending.ArgoURL = "batch-registration-fixture-uid", server.URL
	missing := model.TakeoverItem{TaskID: task.ID, AppName: name + "-missing", Namespace: "kr-local", Status: "success", ArgoCDAppName: missingAppName}
	failed := model.TakeoverItem{TaskID: task.ID, AppName: name + "-fail", Namespace: "kr-local", Status: "failed", ArgoCDAppName: "unused-fail-zh"}
	mustCreate(t, tx, &registered)
	mustCreate(t, tx, &pending)
	mustCreate(t, tx, &missing)
	mustCreate(t, tx, &failed)
	svc := NewTakeoverService(repository.NewEnvironmentRepository(tx), nil, repository.NewTakeoverRepository(tx))
	count, failures, err := svc.RegisterTaskFailedRegistrations(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || len(failures) != 1 {
		t.Fatalf("registered=%d failures=%+v", count, failures)
	}
	f := failures[0]
	if f.ItemID != missing.ID || f.Reason == "" {
		t.Fatalf("bad failure: %+v", f)
	}
	if calls != 2 {
		t.Fatalf("expected 2 ArgoCD verifications, got %d", calls)
	}
	var savedPending model.TakeoverItem
	if err := tx.First(&savedPending, "id = ?", pending.ID).Error; err != nil {
		t.Fatal(err)
	}
	if savedPending.ApplicationID == "" {
		t.Fatal("pending item not registered")
	}
}

func mustCreate(t *testing.T, db *gorm.DB, value any) {
	t.Helper()
	if err := db.Create(value).Error; err != nil {
		t.Fatal(err)
	}
}

func TestRegisterApplicationReadsArgoOnly(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Environment{}, &model.Application{}, &model.ApplicationMember{}, &model.TakeoverTask{}, &model.TakeoverItem{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := fmt.Sprintf("read-only-%d", time.Now().UnixNano())
	kustDir := "envs/" + name + "/" + name
	cfg := takeover.ArgoAppConfig{
		Name:                 name + "-zh",
		Project:              "dev",
		AppName:              name,
		SystemNamespace:      "argocd",
		DestinationNamespace: "kr-local",
		RepoURL:              "https://git.example/gitops.git",
		Branch:               "master",
		KustomizePath:        kustDir,
		EnvironmentName:      name,
	}
	var calls, phase atomic.Int32
	var env model.Environment
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if phase.Load() == 1 {
			if err := tx.Model(&env).UpdateColumn("is_active", false).Error; err != nil {
				t.Errorf("deactivate fixture environment: %v", err)
			}
		}
		if r.Method != "GET" || r.URL.Path != "/api/v1/applications/"+cfg.Name {
			t.Errorf("unexpected external mutation: %s %s", r.Method, r.URL)
			w.WriteHeader(400)
			return
		}
		served := cfg
		if phase.Load() == 0 {
			served.ItemID = ""
		}
		manifest, merr := takeover.RenderTakeoverApplication(served)
		if merr != nil {
			t.Errorf("渲染失败: %v", merr)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		manifest["metadata"].(map[string]any)["uid"] = "registration-fixture-uid"
		_ = json.NewEncoder(w).Encode(manifest)
	}))
	defer server.Close()
	env = model.Environment{Name: name, ArgoCDURL: server.URL, K8sClusterURL: "https://unused.invalid", IsActive: true}
	mustCreate(t, tx, &env)
	task := model.TakeoverTask{EnvID: env.ID, CreatedBy: "admin", Status: "success"}
	mustCreate(t, tx, &task)
	app := model.Application{Name: name, CreatedBy: "admin"}
	mustCreate(t, tx, &app)
	existingRow := model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         cfg.DestinationNamespace,
		ArgoCDApplication: cfg.Name,
		Project:           cfg.Project,
		RepoURL:           cfg.RepoURL,
		Revision:          cfg.Branch,
		KustomizePath:     kustDir,
		ChartPath:         kustDir,
		ValuesPath:        kustDir + "/kustomization.yaml",
		Origin:            model.GitOpsOriginImported,
	}
	mustCreate(t, tx, &existingRow)
	item := model.TakeoverItem{
		TaskID: task.ID, AppName: name, Namespace: "kr-local", Status: "success", ArgoCDAppName: cfg.Name,
		ApplicationID: app.ID, RegistrationReviewRequired: true, RepoURL: cfg.RepoURL, Revision: cfg.Branch,
		KustomizePath: kustDir, ChartPath: kustDir, ValuesPath: kustDir + "/kustomization.yaml",
		EnvironmentID: env.ID, ArgoProject: cfg.Project,
	}
	mustCreate(t, tx, &item)
	cfg.ItemID = item.ID
	svc := NewTakeoverService(repository.NewEnvironmentRepository(tx), nil, repository.NewTakeoverRepository(tx))
	ctx := context.Background()
	assertReviewStillRequired := func() {
		t.Helper()
		var current model.TakeoverItem
		if err := tx.Take(&current, "id = ?", item.ID).Error; err != nil || !current.RegistrationReviewRequired || current.ArgoUID != "" || current.ArgoURL != "" {
			t.Fatalf("unverified registration must not change: %+v %v", current, err)
		}
	}
	if _, err := svc.RegisterApplication(ctx, item.ID); errx.Code(err) != 40901 {
		t.Fatalf("a same-name object without the original item marker must not be registered: %v", err)
	}
	assertReviewStillRequired()
	phase.Store(1)
	if _, err := svc.RegisterApplication(ctx, item.ID); errx.Code(err) != 40901 {
		t.Fatalf("environment change during read must block registration: %v", err)
	}
	assertReviewStillRequired()
	if err := tx.Model(&env).UpdateColumn("is_active", true).Error; err != nil {
		t.Fatal(err)
	}
	phase.Store(2)
	first, err := svc.RegisterApplication(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.RegisterApplication(context.Background(), item.ID)
	if err != nil || again.ID != first.ID {
		t.Fatalf("not idempotent: %v", err)
	}
	var confirmed model.TakeoverItem
	if err := tx.Take(&confirmed, "id = ?", item.ID).Error; err != nil || confirmed.RegistrationReviewRequired || confirmed.ArgoUID != "registration-fixture-uid" || confirmed.ArgoURL != server.URL || first.ID != app.ID {
		t.Fatalf("verified registration must retain the original application and persist its evidence: %+v %v", confirmed, err)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected 4 read-only verifications, got %d", calls.Load())
	}
	if _, err := (&DeploymentService{apps: repository.NewApplicationRepository(tx), envs: repository.NewEnvironmentRepository(tx)}).CreateDeployment(context.Background(), CreateDeploymentInput{ApplicationID: first.ID, ImageTag: "new"}, middleware.CurrentUser{}); err == nil {
		t.Fatal("application accepted deployment without an explicit environment")
	}
	if err := repository.NewTakeoverRepository(tx).MarkRegistrationRolledBack(context.Background(), first.ID, env.ID); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	tx.Model(&model.ApplicationGitOpsBinding{}).Where("application_id = ? AND environment_id = ?", first.ID, env.ID).Count(&remaining)
	if remaining != 0 {
		t.Fatalf("expected rolled-back imported binding row removed, got %d", remaining)
	}
}
