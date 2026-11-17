package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestGitOpsMissingImageSummaryFallsBackToBoundDeployment(t *testing.T) {
	calls := 0
	image := "registry/app:v2"
	ready := int32(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/apis/apps/v1/namespaces/bound-ns/deployments/app" {
			t.Errorf("unexpected workload read: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "app", "generation": 2}, "spec": map[string]any{"replicas": 1, "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": image}}}}}, "status": map[string]any{"observedGeneration": 2, "replicas": 1, "updatedReplicas": ready, "readyReplicas": ready, "availableReplicas": ready}})
	}))
	defer server.Close()
	env := &model.Environment{ID: "env", K8sKubeconfig: "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n"}
	record := &model.DeploymentRecord{EnvironmentID: "env", ArgoCDApplicationName: "argo-app", GitOpsImage: "registry/app:v2", Application: &model.Application{Name: "app", Takeover: &model.TakeoverBinding{EnvironmentID: "env", Namespace: "bound-ns", ArgoCDApplication: "argo-app"}}}
	status := &argocd.ApplicationStatus{Health: "Healthy", Sync: "Synced"}
	matched, err := matchesDeploymentImage(context.Background(), record, status, env)
	if err != nil || !matched || calls != 1 {
		t.Fatalf("missing summary fallback: %v %v %d", matched, err, calls)
	}
	image = "registry/app:v1"
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched {
		t.Fatal("old cluster image accepted")
	}
	image = "registry/app:v2"
	ready = 0
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched {
		t.Fatal("unfinished rollout accepted as success")
	}
	status.Health = "Degraded"
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); !matched {
		t.Fatal("new image degradation must be detectable")
	}
	status.Images = []string{"registry/app:v1"}
	before := calls
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched || calls != before {
		t.Fatal("masked an explicit old-image summary")
	}
}

func TestGitOpsImageTagsUseValuesRepositoryAndMatchingCredential(t *testing.T) {
	db := testServiceDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	registryCalls := 0
	harbor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryCalls++
		if !strings.Contains(r.URL.Path, "/projects/dist/repositories/actual-service/artifacts") {
			t.Errorf("wrong repository: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"tags":[{"name":"v2","push_time":"2026-09-29T00:00:00Z"}],"push_time":"2026-09-29T00:00:00Z"}]`))
	}))
	defer harbor.Close()
	git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := strings.Replace(configFixture, "  - name: office-bpm", "  - name: office-bpm\n    image: "+strings.TrimPrefix(harbor.URL, "http://")+"/dist/actual-service:current", 1)
		json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(content))})
	}))
	defer git.Close()
	repo := model.GitLabRepo{Name: "tag-config", URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	cred := model.RegistryCredential{Name: "tag-credential", Type: "harbor", RegistryURL: harbor.URL, Username: "fixture", Secret: "fixture"}
	app := model.Application{Name: "office-bpm", CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/office-bpm/values.yaml", Namespace: "kr-local"}}
	for _, v := range []any{&repo, &cred, &app} {
		if err := tx.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx), creds: repository.NewRegistryCredentialRepository(tx), registry: registry.NewManager("", "", "", "")}
	tags, err := svc.ListImageTags(context.Background(), app.ID, 10)
	if err != nil || len(tags) != 1 || tags[0].Tag != "v2" || registryCalls != 1 {
		t.Fatalf("tags=%+v err=%v requests=%d", tags, err, registryCalls)
	}
	// Selecting a credential for a different host must not issue a registry request.
	wrong := model.RegistryCredential{Name: "wrong-credential", Type: "harbor", RegistryURL: "https://different.example", Username: "fixture", Secret: "fixture"}
	if err := tx.Create(&wrong).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&app).Update("registry_credential_id", wrong.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListImageTags(context.Background(), app.ID, 10); err == nil || registryCalls != 1 {
		t.Fatal("sent credential to mismatched host")
	}
}

// TestGitOpsUnifiedDeploymentLifecycle 统一部署链路（接管应用与普通应用同走
// EnsureApplicationSafe → EnsureApplication upsert，不再 patch values）：
//   - migrate clean：渲染目标与 live 仅差目标镜像 → 放行 upsert（spec 带 image.tag + automated）
//   - migrate workload change：values 与 live 有工作负载差异 → 受理后后台干跑拦截收敛 failed，不写 ArgoCD
//   - migrate workload change force：用户确认后 force 重提交 → upsert
//   - already migrated：live 已带 image.tag 参数 → 直接 upsert（无需干跑）
//   - manual sync / binding changed / wrong environment：记录与绑定一致性
func TestGitOpsUnifiedDeploymentLifecycle(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"migrate clean", "migrate workload change", "migrate workload change force", "already migrated", "manual sync", "binding changed", "wrong environment"} {
		t.Run(scenario, func(t *testing.T) {
			tx := db.Begin()
			t.Cleanup(func() { tx.Rollback() })
			workloadChanged := scenario == "migrate workload change" || scenario == "migrate workload change force"
			force := scenario == "migrate workload change force"
			alreadyMigrated := scenario == "already migrated"

			// ---- 假 GitLab：模板仓 chart（templates-seed）+ 应用 values ----
			var valuesContent string
			var gitCommits []map[string]any
			git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p, _ := url.PathUnescape(r.URL.EscapedPath())
				switch {
				case gitCommitsHandler(t, &gitCommits, r, p, w):
				case strings.HasSuffix(p, "/repository/tree"):
					files := []map[string]string{}
					filepath.WalkDir("../../../templates-seed/generic", func(p string, d os.DirEntry, e error) error {
						if e != nil {
							return e
						}
						if !d.IsDir() {
							files = append(files, map[string]string{"type": "blob", "path": "templates/generic/" + strings.TrimPrefix(p, "../../../templates-seed/generic/")})
						}
						return nil
					})
					json.NewEncoder(w).Encode(files)
				case strings.Contains(p, "/repository/files/"):
					file := strings.SplitN(p, "/repository/files/", 2)[1]
					body := valuesContent
					if strings.HasPrefix(file, "templates/generic/") {
						b, e := os.ReadFile("../../../templates-seed/generic/" + strings.TrimPrefix(file, "templates/generic/"))
						if e != nil {
							t.Error(e)
							w.WriteHeader(404)
							return
						}
						body = string(b)
					}
					json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: "repo-sha", CommitID: "repo-sha"})
				default:
					t.Errorf("unexpected Git request %s %s", r.Method, p)
					w.WriteHeader(404)
				}
			}))
			t.Cleanup(git.Close)

			// ---- 假集群：live Deployment = 旧 values（replicas=0, 镜像 current）渲染产物 ----
			var liveDep []byte
			liveAppName := ""

			// ---- 假 ArgoCD：live 应用 + upsert（POST 409 → GET → PUT）----
			var stored map[string]any
			// upserted 供测试等待后台链完成写入（异步化后 CreateDeployment 立即返回，
			// channel 同步兼作 happens-before，保证后续读取 handler 写入的变量安全）
			upserted := make(chan struct{}, 8)
			liveImage := "example.com/" + liveAppName + ":current"
			argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications" {
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"message": "existing application"}`))
					return
				}
				if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/applications/") {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					stored = body["spec"].(map[string]any)
					liveImage = "example.com/office-bpm:" + storedImageTag(stored)
					upserted <- struct{}{}
					return
				}
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync") {
					w.Write([]byte(`{}`))
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected Argo request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
					return
				}
				spec := map[string]any{
					"project": "dev",
					"source": map[string]any{
						"repoURL": git.URL + "/team/config.git", "targetRevision": "master", "path": "templates/generic",
						"helm": map[string]any{"releaseName": liveAppName, "valueFiles": []any{"../../apps/" + liveAppName + "/values.yaml"}},
					},
					"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "kr-local"},
					"syncPolicy":  map[string]any{"syncOptions": []any{"CreateNamespace=true"}},
				}
				if alreadyMigrated || stored != nil {
					src := spec["source"].(map[string]any)
					helm := src["helm"].(map[string]any)
					helm["parameters"] = []any{map[string]any{"name": "image.tag", "value": liveImage[strings.LastIndex(liveImage, ":")+1:]}}
					spec["syncPolicy"] = map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}, "syncOptions": []any{"CreateNamespace=true"}}
				}
				json.NewEncoder(w).Encode(map[string]any{
					"metadata": map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")},
					"spec":     spec,
					"status":   map[string]any{"health": map[string]string{"status": "Healthy"}, "sync": map[string]string{"status": "Synced"}, "summary": map[string]any{"images": []string{liveImage}}},
				})
			}))
			t.Cleanup(argo.Close)

			seed := seedDeploymentFixture(t, tx, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			apps, envs := repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx)
			app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
			env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)

			repo := model.GitLabRepo{Name: "config-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			if err := tx.Create(&repo).Error; err != nil {
				t.Fatal(err)
			}
			binding := &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
			app.Takeover = binding
			if err := tx.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			valuesContent = strings.ReplaceAll(configFixture, "office-bpm", app.Name)
			if workloadChanged {
				valuesContent = strings.Replace(valuesContent, "replicas: 0", "replicas: 1", 1)
			}
			// live Deployment = 集群现状（旧配置 replicas=0）；target 渲染读新 values
			liveDep = renderFixtureDeployment(t, app.Name, strings.ReplaceAll(configFixture, "office-bpm", app.Name))
			liveAppName = app.Name
			kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + k8sFakeURL(t, liveDep, app.Name) + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n"
			if err := tx.Model(env).Update("k8s_kubeconfig", kubeconfig).Error; err != nil {
				t.Fatal(err)
			}
			appSvc := &ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(tx)}
			svc := NewDeploymentService(apps, envs, repository.NewDeploymentRepository(tx), DefaultArgoCDClientFactory, repository.NewApprovalRepository(tx), nil, time.Hour)
			svc.SetApplicationService(appSvc)
			svc.pollInterval = time.Hour
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				svc.DrainPollers(ctx)
			})
			user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
			input := CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2", Force: force}
			if scenario == "wrong environment" {
				input.EnvironmentID = "00000000-0000-0000-0000-000000000001"
			}
			record, err := svc.CreateDeployment(context.Background(), input, user)
			switch scenario {
			case "migrate workload change":
				// 异步化后差异拦截不再同步返回 40901：受理成功，后台链干跑拦截后收敛 failed
				if err != nil {
					t.Fatalf("受理应成功（差异拦截转后台收敛）: %v", err)
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					var failed int64
					tx.Unscoped().Model(&model.DeploymentRecord{}).
						Where("application_id = ? AND status = ?", app.ID, model.DeploymentStatusFailed).
						Count(&failed)
					if failed == 1 {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("workload change 应后台收敛 failed: failed=%d", failed)
					}
					time.Sleep(10 * time.Millisecond)
				}
				select {
				case <-upserted:
					t.Fatal("workload change must not upsert")
				default:
				}
				if len(gitCommits) != 0 {
					t.Fatalf("blocked deployment must not commit values: %d", len(gitCommits))
				}
				return
			case "wrong environment":
				if err == nil || len(upserted) != 0 {
					t.Fatalf("unsafe failure: upserts %d err %v", len(upserted), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// 等待后台链完成唯一一次 upsert（channel 同步建立 happens-before）
			select {
			case <-upserted:
			case <-time.After(5 * time.Second):
				t.Fatal("background chain did not complete the upsert within 5s")
			}
			// 等链尾结束（轮询已拉起）再继续，避免与后台链并发使用同一事务连接
			waitForBackgroundChain(t, svc, record.ID)
			if record.GitOpsImage != "" {
				t.Fatalf("expected upsert without GitOpsImage: gitops=%q", record.GitOpsImage)
			}
			src, _ := stored["source"].(map[string]any)
			helm, _ := src["helm"].(map[string]any)
			params, _ := helm["parameters"].([]any)
			if len(params) != 1 || params[0].(map[string]any)["value"] != "v2" {
				t.Fatalf("upserted spec must inject image.tag=v2: %v", helm)
			}
			policy, _ := stored["syncPolicy"].(map[string]any)
			if _, has := policy["automated"]; !has {
				t.Fatalf("upserted spec must enable automated: %v", policy)
			}
			if record.Status != model.DeploymentStatusPending {
				t.Fatalf("record should stay pending until sync converges: %s", record.Status)
			}
			if scenario == "manual sync" || scenario == "binding changed" {
				if scenario == "binding changed" {
					if err := tx.Model(record).Update("path", "templates/other").Error; err != nil {
						t.Fatal(err)
					}
					if _, err := svc.SyncDeployment(context.Background(), record.ID, user); errx.Code(err) != 40901 {
						t.Fatalf("changed binding must be rejected: %v", err)
					}
					return
				}
				synced, err := svc.SyncDeployment(context.Background(), record.ID, user)
				if err != nil || synced.Status != model.DeploymentStatusRunning {
					t.Fatalf("manual sync failed: %+v %v", synced, err)
				}
			}
			// 迁移后自动同步把工作负载拉到目标镜像：状态收敛 success
			liveImage = "example.com/" + liveAppName + ":v2"
			_, handled, err := svc.HandleArgoCDStatusChange(context.Background(), binding.ArgoCDApplication, "Healthy", "Synced")
			if err != nil || !handled {
				t.Fatalf("new image did not complete: %v", err)
			}
			// D1 一期：ArgoCD 镜像参数写入后 values 文件双写新 tag（Git 期望与 live 对齐）
			committedValuesTag(t, gitCommits, "apps/"+app.Name+"/values.yaml", "tag: v2", "tag: current")
		})
	}
}

func TestGitOpsUnifiedRollbackAndApproval(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"rollback", "approval", "approval workload change"} {
		t.Run(scenario, func(t *testing.T) {
			tx := db.Begin()
			t.Cleanup(func() { tx.Rollback() })
			var valuesContent string
			var gitCommits []map[string]any
			git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p, _ := url.PathUnescape(r.URL.EscapedPath())
				switch {
				case gitCommitsHandler(t, &gitCommits, r, p, w):
				case strings.HasSuffix(p, "/repository/tree"):
					files := []map[string]string{}
					filepath.WalkDir("../../../templates-seed/generic", func(p string, d os.DirEntry, e error) error {
						if e != nil {
							return e
						}
						if !d.IsDir() {
							files = append(files, map[string]string{"type": "blob", "path": "templates/generic/" + strings.TrimPrefix(p, "../../../templates-seed/generic/")})
						}
						return nil
					})
					json.NewEncoder(w).Encode(files)
				case strings.Contains(p, "/repository/files/"):
					file := strings.SplitN(p, "/repository/files/", 2)[1]
					body := valuesContent
					if strings.HasPrefix(file, "templates/generic/") {
						b, e := os.ReadFile("../../../templates-seed/generic/" + strings.TrimPrefix(file, "templates/generic/"))
						if e != nil {
							t.Error(e)
							w.WriteHeader(404)
							return
						}
						body = string(b)
					}
					json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: "repo-sha", CommitID: "repo-sha"})
				default:
					t.Errorf("unexpected Git request %s %s", r.Method, p)
					w.WriteHeader(404)
				}
			}))
			t.Cleanup(git.Close)

			var liveDep []byte
			var stored map[string]any
			// 异步化后首次部署的 upsert 由后台链完成，channel 同步等待
			upserted := make(chan struct{}, 8)
			puts := 0
			liveImage := ""
			liveAppName := ""
			argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications" {
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{}`))
					return
				}
				if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/applications/") {
					var body map[string]any
					json.NewDecoder(r.Body).Decode(&body)
					stored = body["spec"].(map[string]any)
					puts++
					upserted <- struct{}{}
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected Argo request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
					return
				}
				helm := map[string]any{"releaseName": liveAppName, "valueFiles": []any{"../../apps/" + liveAppName + "/values.yaml"}}
				if stored != nil {
					helm["parameters"] = []any{map[string]any{"name": "image.tag", "value": "v2"}}
				}
				json.NewEncoder(w).Encode(map[string]any{
					"metadata": map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")},
					"spec": map[string]any{
						"project":     "dev",
						"source":      map[string]any{"repoURL": git.URL + "/team/config.git", "targetRevision": "master", "path": "templates/generic", "helm": helm},
						"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "kr-local"},
					},
					"status": map[string]any{"health": map[string]string{"status": "Healthy"}, "sync": map[string]string{"status": "Synced"}, "summary": map[string]any{"images": []string{liveImage}}},
				})
			}))
			t.Cleanup(argo.Close)

			seed := seedDeploymentFixture(t, tx, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			apps, envs := repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx)
			app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
			env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
			repo := model.GitLabRepo{Name: "config-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			if err := tx.Create(&repo).Error; err != nil {
				t.Fatal(err)
			}
			binding := &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
			app.Takeover = binding
			if err := tx.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			valuesContent = strings.ReplaceAll(configFixture, "office-bpm", app.Name)
			if scenario == "approval workload change" {
				valuesContent = strings.Replace(valuesContent, "replicas: 0", "replicas: 1", 1)
			}
			// live Deployment = 集群现状（旧配置）
			liveDep = renderFixtureDeployment(t, app.Name, strings.ReplaceAll(configFixture, "office-bpm", app.Name))
			liveImage = "example.com/" + app.Name + ":v2"
			liveAppName = app.Name
			// rollback 场景 live 已迁移（带 image.tag 参数）；approval 场景保持未迁移
			//（验证审批执行触达干跑校验）
			if scenario == "rollback" {
				stored = map[string]any{"project": "dev"}
			}
			kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + k8sFakeURL(t, liveDep, app.Name) + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n"
			updates := map[string]any{"k8s_kubeconfig": kubeconfig}
			if scenario != "rollback" {
				updates["require_approval"] = true
				updates["default_approvers"] = model.StringList{"admin"}
			}
			if err := tx.Model(env).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			appSvc := &ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(tx)}
			svc := NewDeploymentService(apps, envs, repository.NewDeploymentRepository(tx), DefaultArgoCDClientFactory, repository.NewApprovalRepository(tx), nil, time.Hour)
			svc.SetApplicationService(appSvc)
			svc.pollInterval = time.Hour
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				svc.DrainPollers(ctx)
			})
			user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
			record, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v3"}, user)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "rollback" {
				// 首次部署（已迁移 live 直通 upsert）后台收敛成功后作为回滚目标
				select {
				case <-upserted:
				case <-time.After(5 * time.Second):
					t.Fatal("initial deploy did not upsert within 5s")
				}
				// 等链尾结束，避免与后台链并发使用同一事务连接
				waitForBackgroundChain(t, svc, record.ID)
				if puts != 1 {
					t.Fatalf("initial deploy should upsert once: puts=%d", puts)
				}
				if err := tx.Model(record).Update("status", model.DeploymentStatusSuccess).Error; err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "approval workload change" {
				// 审批发起不触达 ArgoCD；执行时干跑拦截
				if record.Status != model.DeploymentStatusPendingApproval || puts != 0 {
					t.Fatalf("approval should not touch ArgoCD: %s puts=%d", record.Status, puts)
				}
				if err := tx.Model(record).Update("status", model.DeploymentStatusApproved).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := svc.ExecuteApprovedDeployment(context.Background(), record.ID); errx.Code(err) != 40901 || puts != 0 {
					t.Fatalf("workload change must block execution: %v puts=%d", err, puts)
				}
				if len(gitCommits) != 0 {
					t.Fatalf("blocked execution must not commit values: %d", len(gitCommits))
				}
				return
			}
			if scenario == "approval" {
				if record.Status != model.DeploymentStatusPendingApproval {
					t.Fatalf("expected pending_approval: %s", record.Status)
				}
				if err := tx.Model(record).Update("status", model.DeploymentStatusApproved).Error; err != nil {
					t.Fatal(err)
				}
				record, err = svc.ExecuteApprovedDeployment(context.Background(), record.ID)
			} else {
				record, err = svc.RollbackDeployment(context.Background(), record.ID, RollbackInput{Reason: "restore"}, user)
			}
			if err != nil {
				t.Fatal(err)
			}
			wantPuts := 2
			if scenario == "approval" {
				wantPuts = 1 // 审批发起不触达 ArgoCD，仅执行时 upsert
			}
			if puts != wantPuts || record.Status != model.DeploymentStatusPending {
				t.Fatalf("unified write failed: puts=%d status=%s err=%v", puts, record.Status, err)
			}
			// D1 一期：镜像变更路径（部署 v3 / 审批执行 v3 / 回滚重放目标记录镜像）
			// 都双写 values；回滚目标即 v3 记录，假 Git 无状态故两次提交同为 v3
			switch scenario {
			case "rollback":
				if len(gitCommits) != 2 {
					t.Fatalf("rollback flow should commit values twice (deploy+rollback): %d", len(gitCommits))
				}
				committedValuesTag(t, gitCommits[len(gitCommits)-1:], "apps/"+app.Name+"/values.yaml", "tag: v3", "tag: current")
			default:
				committedValuesTag(t, gitCommits, "apps/"+app.Name+"/values.yaml", "tag: v3", "tag: current")
			}
		})
	}
}

// ---- 测试辅助 ----

// waitForBackgroundChain 等待受理部署的后台执行链走到尾部（状态轮询已拉起）：
// startPolling 是 executeDeployment 的最后一步，此后不再触碰数据库，
// 调用方随后可安全复用测试事务连接
func waitForBackgroundChain(t *testing.T, svc *DeploymentService, recordID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if svc.pollers.Running(recordID) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("后台执行链未在 5s 内完成")
}

// renderFixtureDeployment 用当前 values 渲染 generic chart，产出假集群的 live Deployment JSON
func renderFixtureDeployment(t *testing.T, appName, values string) []byte {
	t.Helper()
	parsed, err := validateValues(values, appName, "kr-local")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Abs("../../../templates-seed/generic")
	if err != nil {
		t.Fatal(err)
	}
	files, err := takeover.RenderChart(dir, parsed, appName, "kr-local")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := takeover.ExtractRenderedDeployment(files, appName)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(dep)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// k8sFakeURL 返回一个只读 Deployment 的假集群地址
func k8sFakeURL(t *testing.T, liveDep []byte, name string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/apis/apps/v1/namespaces/kr-local/deployments/"+name, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(liveDep)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func storedImageTag(spec map[string]any) string {
	src, _ := spec["source"].(map[string]any)
	helm, _ := src["helm"].(map[string]any)
	params, _ := helm["parameters"].([]any)
	for _, p := range params {
		if pm, ok := p.(map[string]any); ok && pm["name"] == "image.tag" {
			v, _ := pm["value"].(string)
			return v
		}
	}
	return ""
}

// 3.6: 回滚审批开关独立判定——rollback_require_approval=true 单独开启时
// 回滚必须进入审批流（旧实现要求 RequireApproval && RollbackRequireApproval，
// 只开回滚审批的配置被静默忽略，回滚直接执行）
func TestRollbackApprovalFlagIndependent(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.DeploymentApproval{}); err != nil {
		t.Fatal(err)
	}
	target := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", "https://argo-unused.example.com", nil)
	// 失败路径也要清残留：fixture 名随进程内计数器复用，残留会让重跑撞唯一名。
	// 顺序敏感：先删本环境记录的审批单再删记录，否则 FK 挡删、全链残留
	t.Cleanup(func() {
		db.Unscoped().Where("deployment_id IN (SELECT id FROM deployment_records WHERE environment_id = ?)", target.EnvironmentID).Delete(&model.DeploymentApproval{})
		db.Unscoped().Where("deployment_id NOT IN (SELECT id FROM deployment_records)").Delete(&model.DeploymentApproval{})
		db.Unscoped().Where("environment_id = ?", target.EnvironmentID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", target.EnvironmentID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", target.ApplicationID).Delete(&model.Application{})
	})
	if err := db.Model(&model.Environment{}).Where("id = ?", target.EnvironmentID).
		Updates(map[string]any{"rollback_require_approval": true, "default_approvers": model.StringList{"ops-approver"}}).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(
		repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(db), nil, time.Hour)
	record, err := svc.RollbackDeployment(context.Background(), target.ID, RollbackInput{Reason: "回归排查"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("rollback with standalone approval flag should enter approval flow: %v", err)
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("standalone rollback approval flag ignored, status: %s", record.Status)
	}
	if record.RollbackFrom == nil || *record.RollbackFrom != target.ID {
		t.Fatalf("rollback intent must link source record: %+v", record.RollbackFrom)
	}
}
