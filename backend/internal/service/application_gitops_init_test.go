package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"gopkg.in/yaml.v3"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBootstrapValuesSelectedNamespace(t *testing.T) {
	app := &model.Application{Name: "unideploy", DefaultReplicas: 1, CPULimit: "500m", MemoryLimit: "1Gi"}
	content, err := bootstrapValues("service: {enabled: true}\n", app, "", "", "kr-local")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal([]byte(content), &values); err != nil {
		t.Fatal(err)
	}
	if values["app"].(map[string]any)["namespace"] != "kr-local" {
		t.Fatalf("wrong namespace: %s", content)
	}
	file := &gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(content))}
	if err := validateBootstrapFile(file, app.Name, "kr-local"); err != nil {
		t.Fatal(err)
	}
	if err := validateBootstrapFile(file, app.Name, app.Name); err == nil {
		t.Fatal("different namespace must conflict instead of reusing existing values")
	}
	app.GitOps = &model.GitOpsBinding{Namespace: "kr-local", EnvironmentID: "env", RepoURL: "https://git.example/config.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/unideploy/values.yaml"}
	binding, err := (&ApplicationService{}).defaultValuesBinding(context.Background(), app)
	if err != nil || binding.Namespace != "kr-local" {
		t.Fatalf("namespace lost while reading saved binding: %v %v", binding, err)
	}
	if got := deploymentNamespace(&model.DeploymentRecord{}, app); got != "kr-local" {
		t.Fatalf("wrong deployment namespace: %s", got)
	}
}

func TestApplicationGitOpsBootstrap(t *testing.T) {
	for _, mode := range []string{"create", "reuse", "incompatible", "forbidden", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			db := testServiceDB(t).Begin()
			defer db.Rollback()
			var mu sync.Mutex
			content := ""
			writes := 0
			if mode == "reuse" || mode == "incompatible" {
				name := "bootstrap-app"
				if mode == "incompatible" {
					name = "other-app"
				}
				content = "# retained\napp: {name: " + name + ", namespace: bootstrap-app}\nreplicas: 3\ncontainers: [{name: bootstrap-app}]\n"
			}
			original := content
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if req.Header.Get("PRIVATE-TOKEN") != "test-token" {
					t.Error("missing GitLab credential")
				}
				path := req.URL.Path
				if strings.Contains(path, "/branches/") {
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "master"})
					return
				}
				if strings.HasSuffix(path, "/commits") {
					writes++
					var body struct {
						Branch  string `json:"branch"`
						Actions []struct {
							Action, Content string
							FilePath        string `json:"file_path"`
						} `json:"actions"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if len(body.Actions) != 1 || body.Actions[0].Action != "create" || body.Actions[0].FilePath != "apps/bootstrap-app/values.yaml" || body.Branch != "master" {
						t.Errorf("unsafe commit: %+v", body)
					}
					if mode == "forbidden" {
						w.WriteHeader(403)
						return
					}
					raw, _ := base64.StdEncoding.DecodeString(body.Actions[0].Content)
					content = string(raw)
					if mode == "ambiguous" {
						w.WriteHeader(400)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"id": "commit"})
					return
				}
				text := content
				if strings.Contains(path, "templates/generic/Chart.yaml") {
					text = "apiVersion: v2\nname: generic\nversion: 1.0.0\n"
				}
				if strings.Contains(path, "templates/generic/values.yaml") {
					text = "service: {enabled: false}\n"
				}
				if text == "" {
					w.WriteHeader(404)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "last_commit_id": "v1"})
			}))
			defer srv.Close()
			repos := repository.NewGitLabRepoRepository(db)
			if err := repos.Create(context.Background(), &model.GitLabRepo{Name: "bootstrap-repo", URL: srv.URL + "/devops/gitops-configs.git", DefaultBranch: "master", Purpose: "template", Token: "test-token"}); err != nil {
				t.Fatal(err)
			}
			svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""), nil, nil, nil, repository.NewApplicationMemberRepository(db), nil)
			svc.SetGitLabRepositories(repos)
			app, err := svc.Create(context.Background(), CreateApplicationInput{Name: "bootstrap-app", GitRepo: "https://source.example/app.git", RegistryType: "harbor", RegistryURL: "https://harbor.example/team"}, "tester", "00000000-0000-0000-0000-00000000a001")
			failed := mode == "forbidden" || mode == "incompatible"
			if (err != nil) != failed {
				t.Fatalf("unexpected result %v", err)
			}
			var count int64
			db.Model(&model.Application{}).Where("name = ?", "bootstrap-app").Count(&count)
			if failed {
				if count != 0 {
					t.Fatal("failed initialization must roll back application")
				}
				return
			}
			if app.GitOps == nil || app.GitOps.Revision != "master" || app.Takeover != nil || app.GitRepo != "https://source.example/app.git" {
				t.Fatalf("wrong source binding: %+v", app)
			}
			saved, err := svc.apps.FindByID(context.Background(), app.ID)
			if err != nil || saved.GitOps == nil || saved.GitOps.ValuesPath != "apps/bootstrap-app/values.yaml" {
				t.Fatalf("binding not persisted: %v", err)
			}
			role, ok, err := svc.members.RoleOf(context.Background(), app.ID, "00000000-0000-0000-0000-00000000a001")
			if err != nil || !ok || role != model.AppMemberRoleOwner {
				t.Fatal("owner missing")
			}
			mu.Lock()
			defer mu.Unlock()
			if mode == "reuse" {
				if content != original || writes != 0 {
					t.Fatal("existing values overwritten")
				}
				return
			}
			var values map[string]any
			if err := yaml.Unmarshal([]byte(content), &values); err != nil {
				t.Fatal(err)
			}
			if values["replicas"] != 1 || values["image"].(map[string]any)["repository"] != "harbor.example/team/bootstrap-app" {
				t.Fatalf("incorrect defaults: %s", content)
			}
			if writes != 1 {
				t.Fatalf("expected one atomic commit, got %d", writes)
			}
		})
	}
}

func TestApplicationGitOpsBootstrapEnvDir(t *testing.T) {
	db := testServiceDB(t).Begin()
	defer db.Rollback()
	var mu sync.Mutex
	content := ""
	var committedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := req.URL.Path
		if strings.Contains(path, "/branches/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "master"})
			return
		}
		if strings.HasSuffix(path, "/commits") {
			var body struct {
				Actions []struct {
					Action, Content string
					FilePath        string `json:"file_path"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(req.Body).Decode(&body)
			if len(body.Actions) == 1 && body.Actions[0].Action == "create" {
				committedPath = body.Actions[0].FilePath
				raw, _ := base64.StdEncoding.DecodeString(body.Actions[0].Content)
				content = string(raw)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "commit"})
			return
		}
		text := content
		if strings.Contains(path, "templates/generic/Chart.yaml") {
			text = "apiVersion: v2\nname: generic\nversion: 1.0.0\n"
		}
		if strings.Contains(path, "templates/generic/values.yaml") {
			text = "service: {enabled: false}\n"
		}
		if text == "" {
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(text)), "last_commit_id": "v1"})
	}))
	defer srv.Close()
	repos := repository.NewGitLabRepoRepository(db)
	if err := repos.Create(context.Background(), &model.GitLabRepo{Name: "envdir-repo", URL: srv.URL + "/devops/gitops-configs.git", DefaultBranch: "master", Purpose: "template", Token: "test-token"}); err != nil {
		t.Fatal(err)
	}
	env := &model.Environment{Name: "uat", IsActive: true}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""), nil, repository.NewEnvironmentRepository(db), nil, nil, nil)
	svc.SetGitLabRepositories(repos)
	app := &model.Application{Name: "envdir-app", DefaultReplicas: 1, CPULimit: "500m", MemoryLimit: "1Gi"}
	if err := svc.initializeGitOps(context.Background(), app, env.ID, "kr-local"); err != nil {
		t.Fatal(err)
	}
	if committedPath != "apps/uat/envdir-app/values.yaml" {
		t.Fatalf("新建普通应用 values 应落在环境目录，实际提交: %q", committedPath)
	}
	if app.GitOps == nil || app.GitOps.ValuesPath != "apps/uat/envdir-app/values.yaml" {
		t.Fatalf("绑定未持久化环境目录路径: %+v", app.GitOps)
	}
	// 旧形态兼容：无环境 ID 时保持 apps/<app>/values.yaml（存量客户端）
	legacy := &model.Application{Name: "legacy-app", DefaultReplicas: 1, CPULimit: "500m", MemoryLimit: "1Gi"}
	committedPath = ""
	content = ""
	if err := svc.initializeGitOps(context.Background(), legacy, "", "kr-local"); err != nil {
		t.Fatal(err)
	}
	if committedPath != "apps/legacy-app/values.yaml" {
		t.Fatalf("无环境 ID 应沿用旧路径，实际提交: %q", committedPath)
	}
}

func TestGitOpsDeploymentCreatesArgoApplication(t *testing.T) {
	for _, scenario := range []string{"direct", "approved"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			db := testServiceDB(t)
			git, gitState := newGitOpsFixtureRepo(t)
			srv, argo := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
			repo := model.GitLabRepo{Name: "bootstrap-config-" + scenario, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			createDeploymentFixtureRow(t, db, &repo)
			app := &model.Application{Name: "bootstrap-deploy", GitRepo: "https://source.example/app.git", CreatedBy: "tester", GitOps: &model.GitOpsBinding{Namespace: "kr-local", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/bootstrap-deploy/values.yaml"}}
			createDeploymentFixtureRow(t, db, app)
			gitState.setValues(app.GitOps.ValuesPath, strings.ReplaceAll(configFixture, "office-bpm", app.Name))
			env := &model.Environment{Name: "bootstrap-env", ArgoCDURL: srv.URL, ArgoCDToken: "test", K8sClusterURL: "https://cluster.example", IsActive: true,
				RequireApproval: scenario == "approved", DefaultApprovers: model.StringList{"reviewer"}}
			createDeploymentFixtureRow(t, db, env)
			deploys, approvals := repository.NewDeploymentRepository(db), repository.NewApprovalRepository(db)
			svc := newPollingTestService(t, db, nil)
			svc.SetApplicationService(&ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db)})
			svc.SetPollingGate(func() bool { return false })
			registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
			rec, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}, middleware.CurrentUser{Username: "tester", Role: model.RoleAdmin})
			if err != nil {
				t.Fatal(err)
			}
			if rec.Target == nil || rec.Target.ArgoCreateState != model.ArgoCreateAllowed || rec.Target.ArgoUID != "" {
				t.Fatalf("expected create-only admission: %+v", rec.Target)
			}
			if env.RequireApproval {
				if rec.Status != model.DeploymentStatusPendingApproval || argo.writeCount() != 0 || len(gitState.commits()) != 0 {
					t.Fatal("application must not be created or committed before approval")
				}
				reviewer := seedApprovalActor(t, db, "reviewer", model.RoleOps)
				if ok, err := approvals.ApproveTx(ctx, rec.ID, reviewer.ID, ""); err != nil || !ok {
					t.Fatalf("approve: %v %v", ok, err)
				}
				if _, err := svc.ExecuteApprovedDeployment(ctx, rec.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				waitForBackgroundChain(t, svc, rec.ID)
			}
			saved, err := deploys.FindByID(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := svc.argo(env).GetApplicationInProject(ctx, saved.ArgoCDApplicationName, env.Name)
			if err != nil {
				t.Fatal(err)
			}
			meta := manifest["metadata"].(map[string]any)
			if saved.Target == nil || saved.Target.ArgoUID == "" || saved.Target.ArgoUID != meta["uid"] || saved.Target.ArgoCreateState != "" || saved.AppliedAt == nil || argo.writeCount() != 1 {
				t.Fatalf("expected one confirmed create: status=%s target=%+v applied=%v", saved.Status, saved.Target, saved.AppliedAt)
			}
			if meta["annotations"].(map[string]any)[deploymentCreateAnnotation] != rec.ID || saved.Namespace != "kr-local" || !liveHasAutomatedSync(manifest) {
				t.Fatal("created application lost its ownership marker, namespace or automatic sync")
			}
			if argocd.HelmParameterValue(manifest, "image.tag") != "" {
				t.Fatalf("S5 pure GitOps create must not set image.tag helm parameter: %+v", manifest)
			}
			committedValuesTag(t, gitState.commits(), app.GitOps.ValuesPath, "tag: v2", "tag: current")
			if err := verifyDeploymentImageSpec(manifest, deploymentSpec(*saved.Target, app, "v2")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
