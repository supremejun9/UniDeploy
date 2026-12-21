package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// S9：纯 GitOps / 标准部署在 ArgoCD 省略 status.summary.images 时，直查目标集群 Deployment 收敛终态
func TestPureGitOpsMissingImageSummaryFallsBackToClusterDeployment(t *testing.T) {
	calls := 0
	image := "zh-harbor.dev.bitv-ex.com/dist/demo:latest-4"
	ready := int32(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/apis/apps/v1/namespaces/kr-local/deployments/demo" {
			t.Errorf("unexpected workload read: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata":   map[string]any{"name": "demo", "generation": 2},
			"spec": map[string]any{
				"replicas": 1,
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []any{map[string]any{"name": "demo", "image": image}},
					},
				},
			},
			"status": map[string]any{
				"observedGeneration": 2,
				"replicas":           1,
				"updatedReplicas":    ready,
				"readyReplicas":      ready,
				"availableReplicas":  ready,
			},
		})
	}))
	defer server.Close()

	env := &model.Environment{
		ID:            "dev",
		K8sKubeconfig: "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n",
	}
	record := &model.DeploymentRecord{
		EnvironmentID: "dev",
		Namespace:     "kr-local",
		ImageTag:      "latest-4",
		Target:        &model.DeploymentTarget{ValuesPath: "apps/dev/demo/values.yaml"},
		Application:   &model.Application{Name: "demo"},
		Environment:   env,
	}
	source := map[string]any{"helm": map[string]any{}}
	liveOf := func(health, sync string, images []any) map[string]any {
		return map[string]any{
			"status": map[string]any{
				"health":  map[string]any{"status": health},
				"sync":    map[string]any{"status": sync},
				"summary": map[string]any{"images": images},
			},
		}
	}

	// 1. summary.images 为空 + 集群已就绪新镜像 → 收敛 success
	if got, err := observedDeploymentStatus(context.Background(), record, liveOf("Healthy", "Synced", nil), source); err != nil || got != model.DeploymentStatusSuccess || calls != 1 {
		t.Fatalf("expected success via cluster fallback, got=%q err=%v calls=%d", got, err, calls)
	}
	// 2. 集群仍在跑旧镜像 → 不收敛
	image = "zh-harbor.dev.bitv-ex.com/dist/demo:latest-3"
	if got, err := observedDeploymentStatus(context.Background(), record, liveOf("Healthy", "Synced", nil), source); err != nil || got != "" {
		t.Fatalf("old cluster image must not converge, got=%q err=%v", got, err)
	}
	// 3. 集群切了新镜像但 rollout 未就绪 → 不收敛
	image = "zh-harbor.dev.bitv-ex.com/dist/demo:latest-4"
	ready = 0
	if got, err := observedDeploymentStatus(context.Background(), record, liveOf("Healthy", "Synced", nil), source); err != nil || got != "" {
		t.Fatalf("unready rollout must not converge, got=%q err=%v", got, err)
	}
	// 4. 新镜像已下发且 ArgoCD Degraded → 立即收敛 failed
	if got, err := observedDeploymentStatus(context.Background(), record, liveOf("Degraded", "Synced", nil), source); err != nil || got != model.DeploymentStatusFailed {
		t.Fatalf("degraded new image must converge failed, got=%q err=%v", got, err)
	}
	// 5. summary.images 非空且明确是旧镜像 → 权威保留，不走 K8s 兜底
	before := calls
	if got, err := observedDeploymentStatus(context.Background(), record, liveOf("Healthy", "Synced", []any{"zh-harbor.dev.bitv-ex.com/dist/demo:latest-3"}), source); err != nil || got != "" || calls != before {
		t.Fatalf("explicit old summary must not be masked, got=%q err=%v calls=%d/%d", got, err, calls, before)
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
	tags, err := svc.ListImageTags(context.Background(), app.ID, "", 10)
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
	if _, err := svc.ListImageTags(context.Background(), app.ID, "", 10); err == nil || registryCalls != 1 {
		t.Fatal("sent credential to mismatched host")
	}
}

// TestGitOpsUnifiedDeploymentLifecycle verifies scoped writes, migration checks and sync against the bound Application.
func TestGitOpsUnifiedDeploymentLifecycle(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"migrate clean", "migrate workload change", "migrate workload change force", "already migrated", "manual sync", "binding changed", "wrong environment"} {
		t.Run(scenario, func(t *testing.T) {
			workloadChanged := scenario == "migrate workload change" || scenario == "migrate workload change force"
			force := scenario == "migrate workload change force"
			alreadyMigrated := scenario == "already migrated"

			git, gitState := newGitOpsFixtureRepo(t)
			argo, argoState := newFakeArgoWriter(t, "current", "Healthy", "Synced")

			seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			apps, envs := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
			app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
			env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)

			repo := model.GitLabRepo{Name: "config-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			createDeploymentFixtureRow(t, db, &repo)
			binding := &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
			app.Takeover = binding
			if err := db.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			valuesContent := strings.ReplaceAll(configFixture, "office-bpm", app.Name)
			liveDep := renderFixtureDeployment(t, app.Name, valuesContent)
			if workloadChanged {
				valuesContent = strings.Replace(valuesContent, "replicas: 0", "replicas: 1", 1)
			}
			gitState.setValues(binding.ValuesPath, valuesContent)
			argoState.seedDeployment(t, db, seed, "current", alreadyMigrated)
			if err := db.Model(env).Update("k8s_kubeconfig", fakeGitOpsKubeconfig(t, liveDep, app.Name)).Error; err != nil {
				t.Fatal(err)
			}
			deploys := repository.NewDeploymentRepository(db)
			svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
			svc.SetApplicationService(&ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(db)})
			svc.SetPollingGate(func() bool { return false })
			registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
			user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
			input := CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2", Force: force}
			if scenario == "wrong environment" {
				input.EnvironmentID = "00000000-0000-0000-0000-000000000001"
			}
			record, err := svc.CreateDeployment(context.Background(), input, user)
			if scenario == "wrong environment" {
				if err == nil || argoState.writeCount() != 0 || len(gitState.commits()) != 0 {
					t.Fatalf("wrong environment must be rejected without writes: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			waitForBackgroundChain(t, svc, record.ID)
			record, err = deploys.FindByID(context.Background(), record.ID)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "migrate workload change" {
				if record.Status != model.DeploymentStatusFailed || record.AppliedAt != nil || argoState.writeCount() != 0 || len(gitState.commits()) != 0 {
					t.Fatalf("unexpected workload change must fail without writes: %s", record.Status)
				}
				return
			}
			wantWrites := 1
			if alreadyMigrated {
				// S5 纯 GitOps：已迁移且无残留 image.tag 参数时，仅更新 Git values.yaml 并触发刷新，零 ArgoCD PATCH
				wantWrites = 0
			}
			if record.Status != model.DeploymentStatusPending || record.AppliedAt == nil || record.GitOpsImage != "" || argoState.writeCount() != wantWrites {
				t.Fatalf("expected status=pending writes=%d while rollout is pending, got status=%s writes=%d", wantWrites, record.Status, argoState.writeCount())
			}
			if argoState.refreshCount() == 0 {
				t.Fatalf("S5 pure GitOps must trigger hard refresh after Git commit")
			}
			live, err := DefaultArgoCDClientFactory(env).GetApplicationInProject(context.Background(), binding.ArgoCDApplication, binding.Project)
			if err != nil || argocd.HelmParameterValue(live, "image.tag") != "" || !liveHasAutomatedSync(live) {
				t.Fatalf("expected no image.tag override and automated sync after patch: %v, %v", live, err)
			}
			if scenario == "manual sync" || scenario == "binding changed" {
				if scenario == "binding changed" {
					if err := db.Model(record).Update("path", "templates/other").Error; err != nil {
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
			argoState.setLiveTag("v2")
			if _, handled, err := svc.HandleArgoCDStatusChange(context.Background(), binding.ArgoCDApplication); err != nil || !handled {
				t.Fatalf("new image did not complete: %v", err)
			}
			if got := recordStatus(t, db, record.ID); got != model.DeploymentStatusSuccess {
				t.Fatalf("publish did not succeed: %s", got)
			}
			committedValuesTag(t, gitState.commits(), binding.ValuesPath, "tag: v2", "tag: current")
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
			git, gitState := newGitOpsFixtureRepo(t)
			argo, argoState := newFakeArgoWriter(t, "current", "Healthy", "Synced")

			seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			apps, envs := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
			app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
			env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
			repo := model.GitLabRepo{Name: "config-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			createDeploymentFixtureRow(t, db, &repo)
			binding := &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
			app.Takeover = binding
			if err := db.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			valuesContent := strings.ReplaceAll(configFixture, "office-bpm", app.Name)
			liveDep := renderFixtureDeployment(t, app.Name, valuesContent)
			rollback := scenario == "rollback"
			updates := map[string]any{"k8s_kubeconfig": fakeGitOpsKubeconfig(t, liveDep, app.Name)}
			if rollback {
				if err := db.Model(seed).Updates(map[string]any{
					"image_tag": "v2", "path": binding.ChartPath, "target_revision": binding.Revision,
				}).Error; err != nil {
					t.Fatal(err)
				}
				valuesContent = strings.Replace(valuesContent, "tag: current", "tag: v2", 1)
				valuesContent = strings.Replace(valuesContent, "replicas: 0", "replicas: 3", 1)
			} else {
				updates["require_approval"] = true
				updates["default_approvers"] = model.StringList{"ops-approver"}
				if scenario == "approval workload change" {
					valuesContent = strings.Replace(valuesContent, "replicas: 0", "replicas: 1", 1)
				}
			}
			gitState.setValues(binding.ValuesPath, valuesContent)
			uid := argoState.seedDeployment(t, db, seed, "v2", rollback)
			if rollback {
				pinExistingDeploymentFixture(t, db, seed, uid, true)
			}
			if err := db.Model(env).Updates(updates).Error; err != nil {
				t.Fatal(err)
			}
			deploys := repository.NewDeploymentRepository(db)
			approvals := repository.NewApprovalRepository(db)
			svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, approvals, nil, time.Hour)
			svc.SetApplicationService(&ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(db)})
			svc.SetPollingGate(func() bool { return false })
			registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
			user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
			record, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v3"}, user)
			if err != nil {
				t.Fatal(err)
			}
			if !rollback {
				if record.Status != model.DeploymentStatusPendingApproval || argoState.writeCount() != 0 || len(gitState.commits()) != 0 {
					t.Fatalf("pending approval must not modify ArgoCD or Git: %s", record.Status)
				}
				reviewer := seedApprovalActor(t, db, "ops-approver", model.RoleOps)
				if approved, err := approvals.ApproveTx(ctx, record.ID, reviewer.ID, ""); err != nil || !approved {
					t.Fatalf("could not approve deployment: %v", err)
				}
				_, err := svc.ExecuteApprovedDeployment(ctx, record.ID)
				if scenario == "approval workload change" {
					if errx.Code(err) != 40901 || argoState.writeCount() != 0 || len(gitState.commits()) != 0 || recordStatus(t, db, record.ID) != model.DeploymentStatusFailed {
						t.Fatalf("workload change must fail without writes: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
			} else {
				waitForBackgroundChain(t, svc, record.ID)
			}
			record, err = deploys.FindByID(ctx, record.ID)
			wantWrites := 1
			if rollback {
				// rollback 场景下应用已处于纯 GitOps 迁移态（automated=true 且无 image.tag 参数），发 v3 仅写 Git + refresh
				wantWrites = 0
			}
			if err != nil || record.AppliedAt == nil || record.Status != model.DeploymentStatusPending || argoState.writeCount() != wantWrites || argoState.currentImageTag(binding.ArgoCDApplication) != "" {
				t.Fatalf("expected pure GitOps publish of v3 (writes=%d): %+v, writes=%d, param=%q, %v", wantWrites, record, argoState.writeCount(), argoState.currentImageTag(binding.ArgoCDApplication), err)
			}
			committedValuesTag(t, gitState.commits(), binding.ValuesPath, "tag: v3", "tag: current")
			if !rollback {
				return
			}
			argoState.setLiveTag("v3")
			if _, handled, err := svc.HandleArgoCDStatusChange(ctx, binding.ArgoCDApplication); err != nil || !handled || recordStatus(t, db, record.ID) != model.DeploymentStatusSuccess {
				t.Fatalf("publish must finish before rollback: %v", err)
			}
			rolled, err := svc.RollbackDeployment(ctx, seed.ID, RollbackInput{Reason: "restore"}, user)
			if err != nil || rolled.RollbackFrom == nil || *rolled.RollbackFrom != seed.ID {
				t.Fatalf("expected rollback to the historical tag: %+v, %v", rolled, err)
			}
			// 回滚执行链已异步化（脱离 HTTP ctx）：等待后台链结束后再断言写入与镜像
			waitForBackgroundChain(t, svc, rolled.ID)
			if argoState.writeCount() != 0 || argoState.currentImageTag(binding.ArgoCDApplication) != "" {
				t.Fatalf("S5 pure GitOps rollback should commit Git without injecting image.tag param: writes=%d tag=%q",
					argoState.writeCount(), argoState.currentImageTag(binding.ArgoCDApplication))
			}
			if argoState.refreshCount() < 2 {
				t.Fatalf("expected hard refresh on both deploy and rollback, got %d", argoState.refreshCount())
			}
			commits := gitState.commits()
			if len(commits) != 2 {
				t.Fatalf("expected one Git commit per image change, got %d", len(commits))
			}
			committedValuesTag(t, commits[1:], binding.ValuesPath, "tag: v2", "tag: v3")
			if content := commitContentOf(t, commits[1], binding.ValuesPath); !strings.Contains(content, "replicas: 3") {
				t.Fatal("rollback changed the current replica configuration")
			}
		})
	}
}

func waitForBackgroundChain(t *testing.T, svc *DeploymentService, recordID string) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool {
		_, busy := svc.executing.Load(recordID)
		return !busy
	}, "后台执行链已结束")
}

const gitOpsChartFixture = "../../../templates-seed/generic"

type gitOpsFixtureRepo struct {
	mu      sync.Mutex
	path    string
	content string
	version string
	history []map[string]any
}

func (f *gitOpsFixtureRepo) setValues(path, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.path, f.content, f.version = path, content, "initial-sha"
}

func (f *gitOpsFixtureRepo) commits() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.history...)
}

// DAG 部署受理仓库守卫：构建产物仓库与 values 镜像仓库不一致拒绝受理（不落记录），
// 一致则正常进入审批；values 仓库 example.com/<app>（configFixture）
func TestCreateDeploymentImageRepositoryGuard(t *testing.T) {
	db := testServiceDB(t)
	git, gitState := newGitOpsFixtureRepo(t)
	argo, argoState := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	apps, envs := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
	env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
	repo := model.GitLabRepo{Name: "repo-guard-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	createDeploymentFixtureRow(t, db, &repo)
	binding := &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
	app.Takeover = binding
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}
	gitState.setValues(binding.ValuesPath, strings.ReplaceAll(configFixture, "office-bpm", app.Name))
	argoState.seedDeployment(t, db, seed, "v2", false)
	if err := db.Model(env).Updates(map[string]any{"require_approval": true, "default_approvers": model.StringList{"ops-approver"}}).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(apps, envs, repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(&ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(db)})
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
	ctx := context.Background()

	_, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v3", ImageRepository: "other.example.com/" + app.Name}, user)
	if errx.Code(err) != 40001 || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("仓库不一致应拒绝受理: %v", err)
	}
	record, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v3", ImageRepository: "example.com/" + app.Name}, user)
	if err != nil || record.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("仓库一致应受理进入审批: %+v %v", record, err)
	}
}

func newGitOpsFixtureRepo(t *testing.T) (*httptest.Server, *gitOpsFixtureRepo) {
	t.Helper()
	root, err := os.OpenRoot(gitOpsChartFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	var files []map[string]string
	chartFiles := make(map[string]string)
	if err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		body, err := root.ReadFile(path)
		if err != nil {
			return err
		}
		file := "templates/generic/" + path
		chartFiles[file] = string(body)
		files = append(files, map[string]string{"type": "blob", "path": file})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := &gitOpsFixtureRepo{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p, _ := url.PathUnescape(r.URL.EscapedPath())
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/repository/tree"):
			_ = json.NewEncoder(w).Encode(files)
		case r.Method == http.MethodGet && strings.Contains(p, "/repository/files/"):
			_, file, _ := strings.Cut(p, "/repository/files/")
			body, version := f.content, f.version
			if content, ok := chartFiles[file]; ok {
				body, version = content, "chart-sha"
			} else if file != f.path {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: version, CommitID: version})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/repository/commits"):
			var commit map[string]any
			if json.NewDecoder(r.Body).Decode(&commit) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			actions, _ := commit["actions"].([]any)
			if len(actions) != 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			action, _ := actions[0].(map[string]any)
			if commit["branch"] != "master" || action["file_path"] != f.path || action["action"] != "update" || action["last_commit_id"] != f.version {
				w.WriteHeader(http.StatusConflict)
				return
			}
			encoded, _ := action["content"].(string)
			body, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.history = append(f.history, commit)
			f.content, f.version = string(body), f.version+"-next"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": f.version})
		default:
			t.Errorf("unexpected Git request %s %s", r.Method, p)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, f
}

func fakeGitOpsKubeconfig(t *testing.T, liveDep []byte, name string) string {
	t.Helper()
	return "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + k8sFakeURL(t, liveDep, name) + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n"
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

func TestRollbackApprovalFlagIndependent(t *testing.T) {
	db := testServiceDB(t)
	tx := db.Begin()
	t.Cleanup(func() { tx.Rollback() })
	argo, argoState := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	target := seedDeploymentFixture(t, tx, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	uid := argoState.seedDeployment(t, tx, target, "current", true)
	pinExistingDeploymentFixture(t, tx, target, uid, true)
	if err := tx.Model(&model.Environment{}).Where("id = ?", target.EnvironmentID).
		Updates(map[string]any{"rollback_require_approval": true, "default_approvers": model.StringList{"ops-approver"}}).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(
		repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx),
		repository.NewDeploymentRepository(tx), DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(tx), nil, time.Hour)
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

// TestUpdateDeploymentApplicationPreservesIgnoreDifferences P1 回归：
// 全量 spec 覆盖不得抹除 ArgoCD live spec 上的免管规则；同参数二次执行应
// changed=false 且不产生额外 PATCH；重试共享的 desired 不被回写污染。
func TestUpdateDeploymentApplicationPreservesIgnoreDifferences(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	uid := keeper.seedDeployment(t, db, record, "v1", true)
	pinExistingDeploymentFixture(t, db, record, uid, true)
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec := deploymentSpec(*saved.Target, saved.Application, "v2")
	ignoreRules := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "jsonPointers": []any{"/spec/replicas"}},
		map[string]any{"group": "batch", "kind": "Job", "jqPathExpressions": []any{".spec.template.metadata.labels"}},
	}
	keeper.mu.Lock()
	liveSpec, _ := keeper.apps[spec.Name]["spec"].(map[string]any)
	liveSpec["ignoreDifferences"] = ignoreRules
	keeper.mu.Unlock()

	svc := newPollingTestService(t, db, nil)
	client := argocd.NewClient(argo.URL, saved.Environment.ArgoCDToken)
	changed, err := svc.updateDeploymentApplication(context.Background(), client, saved.Application, saved.Environment, spec, uid, false, false)
	if err != nil || !changed {
		t.Fatalf("首次覆盖应变更 spec：changed=%v err=%v", changed, err)
	}
	keeper.mu.Lock()
	after, _ := keeper.apps[spec.Name]["spec"].(map[string]any)
	_, stillThere := after["ignoreDifferences"]
	afterRules, _ := json.Marshal(after["ignoreDifferences"])
	wantRules, _ := json.Marshal(ignoreRules)
	gotTag := argocd.HelmParameterValue(map[string]any{"spec": after}, "image.tag")
	patchesAfterFirst, attemptsAfterFirst := keeper.patches, keeper.writes
	keeper.mu.Unlock()
	if !stillThere || string(afterRules) != string(wantRules) {
		t.Fatalf("全量覆盖后免管规则丢失或被改写: %s", afterRules)
	}
	if gotTag != "v2" {
		t.Fatalf("镜像参数应更新为 v2，实际 %q", gotTag)
	}
	if patchesAfterFirst != 1 {
		t.Fatalf("首次覆盖应只 PATCH 一次，实际 %d", patchesAfterFirst)
	}

	changed, err = svc.updateDeploymentApplication(context.Background(), client, saved.Application, saved.Environment, spec, uid, false, false)
	if err != nil || changed {
		t.Fatalf("同参数重复执行应 changed=false：changed=%v err=%v", changed, err)
	}
	keeper.mu.Lock()
	defer keeper.mu.Unlock()
	if keeper.patches != patchesAfterFirst || keeper.writes != attemptsAfterFirst {
		t.Fatalf("幂等重放不应产生额外写入：patch %d→%d write %d→%d",
			patchesAfterFirst, keeper.patches, attemptsAfterFirst, keeper.writes)
	}
	if _, ok := keeper.apps[spec.Name]["spec"].(map[string]any)["ignoreDifferences"]; !ok {
		t.Fatal("重复执行后免管规则应保持存在")
	}
}

// TestPureGitOpsRemovesLegacyImageTagParamAndRefreshes S5 回归：
// 存量老应用 ArgoCD spec 若残留旧版写入的 helm.parameters[image.tag]，
// 首次部署自动将其清除并提交 Git values.yaml + 触发 hard refresh；
// 后续部署 ArgoCD spec 保持干净（零额外 PATCH），仅写 Git + 触发 refresh。
func TestPureGitOpsRemovesLegacyImageTagParamAndRefreshes(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	git, gitState := newGitOpsFixtureRepo(t)
	argo, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	apps, envs := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
	env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
	repo := model.GitLabRepo{Name: "s5-heal-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	createDeploymentFixtureRow(t, db, &repo)
	app.GitOps = &model.GitOpsBinding{EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}
	gitState.setValues(app.GitOps.ValuesPath, strings.ReplaceAll(configFixture, "office-bpm", app.Name))
	argoState.seedDeployment(t, db, seed, "v1", true)
	// 注入存量遗留的 image.tag 参数，模拟老版本平台留下的覆盖项
	argoState.setImageTag(t, app.GitOps.ArgoCDApplication, "v1")
	if got := argoState.currentImageTag(app.GitOps.ArgoCDApplication); got != "v1" {
		t.Fatalf("预置遗留参数失败: %q", got)
	}

	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(&ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(db)})
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
	ctx := context.Background()

	// 第一次部署 v2：Git 提交 v2 + 自动清除 ArgoCD 遗留 image.tag（1 次 PATCH）+ 触发刷新
	rec1, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}, user)
	if err != nil {
		t.Fatal(err)
	}
	waitForBackgroundChain(t, svc, rec1.ID)
	if got := argoState.currentImageTag(app.GitOps.ArgoCDApplication); got != "" {
		t.Fatalf("S5 首次部署应清除遗留 image.tag 参数，实际仍为 %q", got)
	}
	if argoState.writeCount() != 1 {
		t.Fatalf("清除遗留参数应只 PATCH 一次，实际 %d", argoState.writeCount())
	}
	if argoState.refreshCount() < 1 {
		t.Fatal("Git 提交后应触发 ArgoCD hard refresh")
	}
	committedValuesTag(t, gitState.commits(), app.GitOps.ValuesPath, "tag: v2", "tag: current")
	argoState.setLiveTag("v2")
	if _, handled, err := svc.HandleArgoCDStatusChange(ctx, app.GitOps.ArgoCDApplication); err != nil || !handled {
		t.Fatalf("v2 观测收敛失败: %v", err)
	}

	// 第二次部署 v3：ArgoCD spec 已干净（零 PATCH），Git 提交 v3 + 刷新，且不得误判 noChange 提前成功
	refreshesBefore := argoState.refreshCount()
	rec2, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v3"}, user)
	if err != nil {
		t.Fatal(err)
	}
	waitForBackgroundChain(t, svc, rec2.ID)
	saved2, err := deploys.FindByID(ctx, rec2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved2.Status != model.DeploymentStatusPending || saved2.AppliedAt == nil {
		t.Fatalf("Git 已改 tag 但 ArgoCD 尚未 rollout v3 时不得误判 noChange 成功: %+v", saved2)
	}
	if argoState.writeCount() != 1 {
		t.Fatalf("干净态部署不应额外 PATCH ArgoCD，实际 writes=%d", argoState.writeCount())
	}
	if argoState.refreshCount() <= refreshesBefore {
		t.Fatal("第二次纯 GitOps 部署应再次触发 hard refresh")
	}
	committedValuesTag(t, gitState.commits()[1:], app.GitOps.ValuesPath, "tag: v3", "tag: v2")
}

// TestPureGitOpsGitFailureAbortsDeployment S5 回归：
// 纯 GitOps 模式下 Git values.yaml 写入失败必须直接中止部署，不得修改 ArgoCD。
func TestPureGitOpsGitFailureAbortsDeployment(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	gitFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(gitFail.Close)
	argo, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	apps, envs := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
	env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
	repo := model.GitLabRepo{Name: "s5-fail-" + app.Name, URL: gitFail.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	createDeploymentFixtureRow(t, db, &repo)
	app.GitOps = &model.GitOpsBinding{EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}
	argoState.seedDeployment(t, db, seed, "v1", true)
	argoState.setImageTag(t, app.GitOps.ArgoCDApplication, "v1")

	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(&ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(db)})
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)

	rec, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	waitForBackgroundChain(t, svc, rec.ID)
	saved, err := deploys.FindByID(context.Background(), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusFailed || saved.AppliedAt != nil {
		t.Fatalf("Git 写入失败必须中止部署并标 failed，实际 status=%s applied=%v", saved.Status, saved.AppliedAt)
	}
	if argoState.writeCount() != 0 {
		t.Fatalf("Git 失败时绝不能写入 ArgoCD，实际 writes=%d", argoState.writeCount())
	}
}
