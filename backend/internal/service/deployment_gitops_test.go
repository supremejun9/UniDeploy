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
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestPatchValuesImagePreservesOtherConfiguration(t *testing.T) {
	for _, fixture := range []string{configFixture, strings.Replace(configFixture, "  - name: office-bpm", "  - name: office-bpm\n    image: registry.example:5000/dist/service@sha256:abcdef # keep image comment", 1)} {
		updated, expected, err := patchValuesImage(fixture, "office-bpm", "kr-local", "v2")
		if err != nil {
			t.Fatal(err)
		}
		before, _ := validateValues(fixture, "office-bpm", "kr-local")
		after, _ := validateValues(updated, "office-bpm", "kr-local")
		bc := before["containers"].([]any)[0].(map[string]any)
		ac := after["containers"].([]any)[0].(map[string]any)
		delete(bc, "image")
		delete(ac, "image")
		delete(before, "image")
		delete(after, "image")
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		if string(a) != string(b) || !strings.Contains(updated, "# CPU comment") {
			t.Fatalf("changed unrelated values:\n%s", updated)
		}
		if strings.Contains(fixture, "@sha256") && (expected != "registry.example:5000/dist/service:v2" || !strings.Contains(updated, "# keep image comment")) {
			t.Fatalf("lost registry port/comment: %s", expected)
		}
		same, _, err := patchValuesImage(updated, "office-bpm", "kr-local", "v2")
		if err != nil || same != updated {
			t.Fatal("same version must be idempotent")
		}
	}
	for _, tag := range []string{"", "bad tag", "repo:v2", "@sha256:abc", strings.Repeat("a", 129)} {
		if _, _, err := patchValuesImage(configFixture, "office-bpm", "kr-local", tag); err == nil {
			t.Fatalf("accepted invalid tag %q", tag)
		}
	}
	ambiguous := strings.Replace(configFixture, "name: office-bpm\n    env", "name: other\n    env", 1)
	if _, _, err := patchValuesImage(ambiguous, "office-bpm", "kr-local", "v2"); err == nil {
		t.Fatal("changed ambiguous container")
	}
}

func testGitOpsLive(b *model.TakeoverBinding) map[string]any {
	return map[string]any{"spec": map[string]any{
		"project": b.Project, "destination": map[string]any{"namespace": b.Namespace, "server": "https://kubernetes.default.svc"},
		"sources": []any{
			map[string]any{"repoURL": b.RepoURL, "targetRevision": b.Revision, "path": b.ChartPath, "helm": map[string]any{"valueFiles": []any{"$values/" + b.ValuesPath}}},
			map[string]any{"repoURL": b.RepoURL, "targetRevision": b.Revision, "ref": "values"},
		},
	}}
}

func TestValidateGitOpsSource(t *testing.T) {
	b := &model.TakeoverBinding{Namespace: "kr-local", Project: "zh", RepoURL: "https://git.example/config.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/office-bpm/values.yaml"}
	if err := validateGitOpsSource(testGitOpsLive(b), b); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"repoURL", "targetRevision", "path", "valueFiles", "parameters", "valuesObject", "namespace"} {
		live := testGitOpsLive(b)
		spec := live["spec"].(map[string]any)
		chart := spec["sources"].([]any)[0].(map[string]any)
		helm := chart["helm"].(map[string]any)
		switch field {
		case "valueFiles":
			helm[field] = []any{"$values/apps/other/values.yaml"}
		case "parameters":
			helm[field] = []any{map[string]any{"name": "image.tag", "value": "override"}}
		case "valuesObject":
			helm[field] = map[string]any{"image": "override"}
		case "namespace":
			spec["destination"].(map[string]any)[field] = "other"
		default:
			chart[field] = "other"
		}
		if err := validateGitOpsSource(live, b); err == nil {
			t.Fatalf("accepted mismatched %s", field)
		}
	}
}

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

func TestGitOpsAutoSyncEnabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy any
		want   bool
	}{
		{"missing", nil, false},
		{"null automated", map[string]any{"automated": nil}, false},
		{"empty automated", map[string]any{"automated": map[string]any{}}, true},
		{"null flag", map[string]any{"automated": map[string]any{"enabled": nil}}, true},
		{"enabled", map[string]any{"automated": map[string]any{"enabled": true}}, true},
		{"disabled", map[string]any{"automated": map[string]any{"enabled": false, "selfHeal": true}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := gitOpsAutoSyncEnabled(map[string]any{"spec": map[string]any{"syncPolicy": tc.policy}}); got != tc.want {
				t.Fatalf("enabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGitOpsDeploymentLifecycle(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"deploy", "auto sync", "auto sync disabled", "sync failure", "manual sync", "manual sync binding changed", "approval", "approval via sync", "approval binding changed", "rollback", "rollback approval", "conflict", "binding changed", "wrong environment"} {
		t.Run(scenario, func(t *testing.T) {
			tx := db.Begin()
			t.Cleanup(func() { tx.Rollback() })
			content, commits, syncs, valuesReads := "", 0, 0, 0
			sourceChanged := false
			approvalScenario := scenario == "approval" || scenario == "approval via sync" || scenario == "approval binding changed"
			git := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p, _ := url.PathUnescape(r.URL.EscapedPath())
				switch {
				case strings.Contains(p, "/repository/branches/"):
					json.NewEncoder(w).Encode(map[string]string{"name": "master"})
				case strings.HasSuffix(p, "/repository/commits"):
					commits++
					var payload struct {
						Branch  string
						Actions []map[string]string
					}
					json.NewDecoder(r.Body).Decode(&payload)
					// conflict 场景：首次提交携带旧快照（old-sha）被 GitLab 400 拒绝，
					// 写入器必须重读（得到 concurrent-sha）后重新 patch 提交，不得绕过乐观锁
					expect := "old-sha"
					if scenario == "conflict" && commits > 1 {
						expect = "concurrent-sha"
					}
					if payload.Branch != "master" || len(payload.Actions) != 1 || payload.Actions[0]["last_commit_id"] != expect {
						t.Error("unsafe commit")
					}
					if scenario == "conflict" && commits == 1 {
						w.WriteHeader(http.StatusBadRequest)
						w.Write([]byte(`{"message": "409 last_commit_id is stale"}`))
						return
					}
					decoded, _ := base64.StdEncoding.DecodeString(payload.Actions[0]["content"])
					content = string(decoded)
					json.NewEncoder(w).Encode(map[string]string{"id": "new-sha"})
				case strings.HasSuffix(p, "/repository/tree"):
					if r.URL.Query().Get("ref") != "repo-sha" {
						t.Error("unpinned Chart")
					}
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
					body, last := content, "old-sha"
					if strings.HasPrefix(file, "templates/generic/") {
						b, e := os.ReadFile("../../../templates-seed/generic/" + strings.TrimPrefix(file, "templates/generic/"))
						if e != nil {
							t.Error(e)
							w.WriteHeader(404)
							return
						}
						body = string(b)
					} else {
						valuesReads++
						if scenario == "conflict" && valuesReads > 1 {
							last = "concurrent-sha"
						}
					}
					json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: last, CommitID: "repo-sha"})
				default:
					t.Errorf("unexpected Git request %s %s", r.Method, p)
					w.WriteHeader(404)
				}
			}))
			t.Cleanup(git.Close)
			var binding *model.TakeoverBinding
			liveImage := "example.com/office-bpm:current"
			argo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync") {
					syncs++
					if scenario == "auto sync" || scenario == "sync failure" {
						w.WriteHeader(http.StatusBadRequest)
						w.Write([]byte(`{"code":9,"message":"another operation is already in progress"}`))
						return
					}
					w.Write([]byte(`{}`))
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("must not replace live Argo spec: %s", r.Method)
					w.WriteHeader(500)
					return
				}
				live := testGitOpsLive(binding)
				if scenario == "auto sync" || scenario == "auto sync disabled" {
					automated := map[string]any{}
					if scenario == "auto sync disabled" {
						automated["enabled"] = false
					}
					live["spec"].(map[string]any)["syncPolicy"] = map[string]any{"automated": automated}
				}
				if scenario == "binding changed" || sourceChanged {
					live["spec"].(map[string]any)["project"] = "other"
				}
				live["status"] = map[string]any{"health": map[string]string{"status": "Healthy"}, "sync": map[string]string{"status": "Synced"}, "summary": map[string]any{"images": []string{liveImage}}}
				json.NewEncoder(w).Encode(live)
			}))
			t.Cleanup(argo.Close)
			seed := seedDeploymentFixture(t, tx, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
			apps, envs, deploys := repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx), repository.NewDeploymentRepository(tx)
			app, _ := apps.FindByID(context.Background(), seed.ApplicationID)
			env, _ := envs.FindByID(context.Background(), seed.EnvironmentID)
			repo := model.GitLabRepo{Name: "config-" + app.Name, URL: git.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
			if err := tx.Create(&repo).Error; err != nil {
				t.Fatal(err)
			}
			binding = &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "kr-local", ArgoCDApplication: seed.ArgoCDApplicationName, Project: "zh", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/" + app.Name + "/values.yaml"}
			app.Takeover = binding
			if err := tx.Save(app).Error; err != nil {
				t.Fatal(err)
			}
			content = strings.ReplaceAll(configFixture, "office-bpm", app.Name)
			if approvalScenario {
				if err := tx.Model(env).Updates(map[string]any{"require_approval": true, "default_approvers": model.StringList{"admin"}}).Error; err != nil {
					t.Fatal(err)
				}
			}
			appSvc := &ApplicationService{apps: apps, gitlabs: repository.NewGitLabRepoRepository(tx)}
			// GitOps 写入前置校验要求装配锁：NewLocker(nil) 退化为进程内 Mutex（单副本语义）
			appSvc.SetGitOpsLocker(gitops.NewLocker(nil, 0, 0))
			svc := NewDeploymentService(apps, envs, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(tx), nil, time.Hour)
			svc.SetApplicationService(appSvc)
			svc.pollInterval = time.Hour
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				svc.DrainPollers(ctx)
			})
			user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
			input := CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}
			if scenario == "wrong environment" {
				input.EnvironmentID = "00000000-0000-0000-0000-000000000001"
			}
			record, err := svc.CreateDeployment(context.Background(), input, user)
			if scenario == "sync failure" {
				if err == nil || commits != 1 || syncs != 1 || !strings.Contains(err.Error(), "another operation is already in progress") {
					t.Fatalf("lost sync cause: %v", err)
				}
				var public *errx.AppError
				if !errx.As(err, &public) || !strings.Contains(public.Message, "镜像配置已提交 GitLab") || strings.Contains(public.Message, "another operation") {
					t.Fatalf("unsafe or generic public error: %v", err)
				}
				return
			}
			if scenario == "conflict" {
				// GitLab 400（乐观锁过期）触发写入器重读重试：第二次提交基于最新内容，
				// 部署链路最终成功；提交必须恰好 2 次（无中间投机写入），同步恰好 1 次
				if err != nil || commits != 2 || syncs != 1 {
					t.Fatalf("conflict retry: err=%v commits=%d syncs=%d", err, commits, syncs)
				}
				return
			}
			if scenario == "binding changed" || scenario == "wrong environment" {
				if err == nil || commits != 0 || syncs != 0 {
					t.Fatalf("unsafe failure: commits %d syncs %d err %v", commits, syncs, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if approvalScenario {
				if record.Status != model.DeploymentStatusPendingApproval || commits != 0 || syncs != 0 {
					t.Fatal("wrote before approval")
				}
				if _, err := svc.SyncDeployment(context.Background(), record.ID, user); err == nil {
					t.Fatal("sync bypassed approval")
				}
				if err := tx.Model(record).Update("status", model.DeploymentStatusApproved).Error; err != nil {
					t.Fatal(err)
				}
				if scenario == "approval binding changed" {
					if err := tx.Model(record).Update("path", "templates/other").Error; err != nil {
						t.Fatal(err)
					}
					if _, err := svc.ExecuteApprovedDeployment(context.Background(), record.ID); errx.Code(err) != 40901 || commits != 0 || syncs != 0 {
						t.Fatalf("changed binding executed: %v", err)
					}
					stored, err := deploys.FindByID(context.Background(), record.ID)
					if err != nil || stored.Status != model.DeploymentStatusFailed {
						t.Fatalf("invalid approved record was not failed: %+v %v", stored, err)
					}
					return
				}
				if scenario == "approval via sync" {
					record, err = svc.SyncDeployment(context.Background(), record.ID, user)
				} else {
					record, err = svc.ExecuteApprovedDeployment(context.Background(), record.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if record.Namespace != binding.Namespace {
				t.Fatalf("wrong deployment namespace: %q", record.Namespace)
			}
			if scenario == "manual sync" || scenario == "manual sync binding changed" {
				sourceChanged = scenario == "manual sync binding changed"
				synced, err := svc.SyncDeployment(context.Background(), record.ID, user)
				if sourceChanged {
					if errx.Code(err) != 40901 || commits != 1 || syncs != 1 {
						t.Fatalf("changed live source was synchronized: %v", err)
					}
					return
				}
				if err != nil || synced.Status != model.DeploymentStatusRunning || commits != 1 {
					t.Fatalf("manual sync failed or wrote Git again: %+v %v", synced, err)
				}
			}
			expected := "example.com/" + app.Name + ":v2"
			wantSyncs := 1
			if scenario == "auto sync" {
				wantSyncs = 0
			} else if scenario == "manual sync" {
				wantSyncs = 2
			}
			if record.GitOpsImage != expected || commits != 1 || syncs != wantSyncs || record.ArgoCDApplicationName != binding.ArgoCDApplication {
				t.Fatalf("wrong deployment: image=%s commits=%d syncs=%d", record.GitOpsImage, commits, syncs)
			}
			_, handled, err := svc.HandleArgoCDStatusChange(context.Background(), binding.ArgoCDApplication, "Healthy", "Synced")
			if err != nil || handled {
				t.Fatal("old image health completed new release")
			}
			liveImage = expected
			_, handled, err = svc.HandleArgoCDStatusChange(context.Background(), binding.ArgoCDApplication, "Healthy", "Synced")
			if err != nil || !handled {
				t.Fatalf("new image did not complete: %v", err)
			}
			if scenario == "rollback" || scenario == "rollback approval" {
				content, _, _ = patchValuesImage(content, app.Name, binding.Namespace, "v3")
				if scenario == "rollback approval" {
					if err := tx.Model(env).Updates(map[string]any{"require_approval": true, "rollback_require_approval": true, "default_approvers": model.StringList{"admin"}}).Error; err != nil {
						t.Fatal(err)
					}
				}
				rolled, e := svc.RollbackDeployment(context.Background(), record.ID, RollbackInput{Reason: "restore"}, user)
				if scenario == "rollback approval" {
					if e != nil || rolled.Status != model.DeploymentStatusPendingApproval || commits != 1 || syncs != 1 {
						t.Fatalf("rollback bypassed approval: %+v %v", rolled, e)
					}
					if e = tx.Model(rolled).Update("status", model.DeploymentStatusApproved).Error; e != nil {
						t.Fatal(e)
					}
					rolled, e = svc.ExecuteApprovedDeployment(context.Background(), rolled.ID)
				}
				if e != nil || rolled.GitOpsImage != expected || commits != 2 || syncs != 2 {
					t.Fatalf("rollback must write values: %v", e)
				}
			}
		})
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
