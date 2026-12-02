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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

const configFixture = `# retained comment
app:
  name: office-bpm
  namespace: kr-local
replicas: 0 # scaled down
image:
  repository: example.com/office-bpm
  tag: current
containers:
  - name: office-bpm
    env:
      - name: KEEP
        value: unchanged
    resources:
      requests:
        cpu: 100m
        memory: 128Mi
      limits:
        cpu: 500m # CPU comment
        memory: 1Gi
        ephemeral-storage: 2Gi
  - name: sidecar
    image: example.com/sidecar:current
    resources:
      limits:
        cpu: 0.1
        memory: 64Mi
service:
  enabled: false
`

func TestReadDeploymentConfig(t *testing.T) {
	cfg, err := readDeploymentConfig(configFixture, "office-bpm", "kr-local")
	if err != nil || cfg.Replicas != 0 || len(cfg.Containers) != 2 || cfg.Containers[1].CPULimit != "0.1" {
		t.Fatalf("configuration not read from YAML: %+v %v", cfg, err)
	}
	minimal := "app: {name: office-bpm, namespace: kr-local}\ncontainers: [{name: office-bpm}]\n"
	cfg, err = readDeploymentConfig(minimal, "office-bpm", "kr-local")
	if err != nil || cfg.Replicas != 1 || cfg.Containers[0].CPULimit != "" || cfg.Containers[0].MemoryLimit != "" {
		t.Fatalf("missing limits must remain unlimited: %+v %v", cfg, err)
	}
	for _, invalid := range []string{
		strings.Replace(configFixture, "replicas: 0", "replicas: -1", 1),
		strings.Replace(configFixture, "replicas: 0", "replicas: '3'", 1),
		strings.Replace(configFixture, "500m", "bad-cpu", 1),
		configFixture + "replicas: 2\n",
	} {
		if _, err := readDeploymentConfig(invalid, "office-bpm", "kr-local"); err == nil {
			t.Fatal("invalid YAML configuration accepted")
		}
	}
}

func TestPatchDeploymentConfigPreservesOtherFields(t *testing.T) {
	replicas, cpu, memory := 3, "750m", ""
	out, err := patchDeploymentConfig(configFixture, "office-bpm", "kr-local", UpdateDeploymentConfig{
		Replicas:   &replicas,
		Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &cpu, MemoryLimit: &memory}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, comment := range []string{"# retained comment", "# scaled down", "# CPU comment"} {
		if !strings.Contains(out, comment) {
			t.Fatalf("comment lost: %s\n%s", comment, out)
		}
	}
	before, _ := validateValues(configFixture, "office-bpm", "kr-local")
	after, _ := validateValues(out, "office-bpm", "kr-local")
	before["replicas"] = replicas
	limits := before["containers"].([]any)[0].(map[string]any)["resources"].(map[string]any)["limits"].(map[string]any)
	limits["cpu"] = cpu
	delete(limits, "memory")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("unrequested YAML fields changed: %s", out)
	}
	// 从未配置限制的容器添加限制，不影响另一个容器。
	minimal := "app: {name: office-bpm, namespace: kr-local}\ncontainers: [{name: office-bpm}, {name: sidecar}]\n"
	out, err = patchDeploymentConfig(minimal, "office-bpm", "kr-local", UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "sidecar", CPULimit: &cpu}}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := readDeploymentConfig(out, "office-bpm", "kr-local")
	if cfg.Containers[0].CPULimit != "" || cfg.Containers[1].CPULimit != cpu {
		t.Fatalf("wrong container modified: %+v", cfg)
	}
}

func TestPatchDeploymentConfigRejectsUnsafeChanges(t *testing.T) {
	negative, bad, small, cpu := -1, "invalid", "50m", "750m"
	for _, tc := range []struct {
		name string
		body string
		in   UpdateDeploymentConfig
	}{
		{"no changes", configFixture, UpdateDeploymentConfig{}},
		{"negative replicas", configFixture, UpdateDeploymentConfig{Replicas: &negative}},
		{"invalid quantity", configFixture, UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &bad}}}},
		{"less than request", configFixture, UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &small}}}},
		{"unknown container", configFixture, UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "missing", CPULimit: &cpu}}}},
		{"duplicate container", configFixture, UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &cpu}, {Name: "office-bpm", CPULimit: &cpu}}}},
		{"shared resources alias", "app: {name: office-bpm, namespace: kr-local}\nshared: &shared {limits: {cpu: 500m}}\ncontainers: [{name: office-bpm, resources: *shared}]\n", UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &cpu}}}},
		{"shared CPU anchor", strings.Replace(configFixture, "cpu: 500m", "cpu: &shared 500m", 1), UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &cpu}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := patchDeploymentConfig(tc.body, "office-bpm", "kr-local", tc.in); err == nil {
				t.Fatal("unsafe or empty change accepted")
			}
		})
	}
}

func TestApplicationGitConfigSourceAndApproval(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}); err != nil {
		t.Fatal(err)
	}
	// 4.2 SWR:Get 只读快照,缺失异步补齐 —— goroutine 走库,须用连接池而非单连接 tx
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/repository/branches/") {
			_, _ = w.Write([]byte(`{"name":"master"}`))
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write: %s", r.Method)
		}
		content := strings.ReplaceAll(configFixture, "office-bpm", "ordinary-app")
		content = strings.Replace(content, "namespace: kr-local", "namespace: ordinary-app", 1)
		if strings.Contains(r.URL.Path, "adopted-app") {
			content = strings.ReplaceAll(configFixture, "office-bpm", "adopted-app")
		}
		_ = json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(content)), LastCommitID: "file-sha", CommitID: "repo-sha"})
	}))
	defer server.Close()
	repo := model.GitLabRepo{Name: "config", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "test-token"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	env := model.Environment{Name: "approval-env", ArgoCDURL: "https://unused", RequireApproval: true}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	ordinary := model.Application{Name: "ordinary-app", GitRepo: "https://source/repo.git", DefaultReplicas: 99, CPULimit: "wrong", MemoryLimit: "wrong", CreatedBy: "admin"}
	adopted := model.Application{Name: "adopted-app", CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/adopted-app/values.yaml", Namespace: "kr-local", EnvironmentID: env.ID}}
	for _, app := range []*model.Application{&ordinary, &adopted} {
		if err := db.Create(app).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id IN ?", []string{ordinary.ID, adopted.ID}).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id IN ?", []string{repo.ID}).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db), envs: repository.NewEnvironmentRepository(db)}
	for _, app := range []*model.Application{&ordinary, &adopted} {
		// 快照缺失时请求不阻塞,轮询等待异步补齐后验证 YAML 来源
		deadline := time.Now().Add(5 * time.Second)
		var read *model.Application
		for {
			var err error
			read, err = svc.Get(context.Background(), app.ID)
			if err != nil {
				t.Fatal(err)
			}
			if read.DeploymentConfig != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("snapshot not backfilled: %+v", read)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if read.DefaultReplicas != 0 || read.CPULimit != "500m" {
			t.Fatalf("did not use YAML: %+v", read)
		}
		if (read.Takeover == nil) != (app.Takeover == nil) {
			t.Fatal("repository resolution changed application type")
		}
	}
	values, err := svc.GetValues(context.Background(), ordinary.ID, "")
	if err != nil || values.RepoURL != repo.URL || values.FilePath != "apps/ordinary-app/values.yaml" || values.ReadOnlyReason != "" {
		t.Fatalf("ordinary source incorrect: %+v %v", values, err)
	}
	replicas := 2
	if _, err := svc.SaveDeploymentConfig(context.Background(), adopted.ID, UpdateDeploymentConfig{Replicas: &replicas, LastCommitID: "file-sha"}, "admin", ""); errx.Code(err) != 40301 {
		t.Fatalf("approval bypassed: %v", err)
	}
	if _, err := svc.SaveDeploymentConfig(context.Background(), ordinary.ID, UpdateDeploymentConfig{Replicas: &replicas, LastCommitID: "stale-sha"}, "admin", ""); errx.Code(err) != 40901 {
		t.Fatalf("stale snapshot accepted: %v", err)
	}
	secondRepo := model.GitLabRepo{Name: "second-config", URL: server.URL + "/team/other.git", Purpose: model.GitLabRepoPurposeTemplate}
	if err := db.Create(&secondRepo).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", secondRepo.ID).Delete(&model.GitLabRepo{})
	})
	if _, err := svc.GetValues(context.Background(), ordinary.ID, ""); errx.Code(err) != 40901 {
		t.Fatalf("ambiguous normal repository selected: %v", err)
	}
}

func TestSaveConfigYAMLWithGitVersionAndChartValidation(t *testing.T) {
	for _, scenario := range []string{"success", "stale version", "commit conflict", "render failure"} {
		t.Run(scenario, func(t *testing.T) {
			cpu := "750m"
			content, err := patchDeploymentConfig(configFixture, "office-bpm", "kr-local", UpdateDeploymentConfig{Containers: []UpdateContainerLimit{{Name: "office-bpm", CPULimit: &cpu}}})
			if err != nil {
				t.Fatal(err)
			}
			commits := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path, _ := url.PathUnescape(r.URL.EscapedPath())
				switch {
				case strings.Contains(path, "/repository/branches/"):
					json.NewEncoder(w).Encode(map[string]any{"name": "master"})
				case strings.HasSuffix(path, "/repository/commits"):
					commits++
					var payload struct {
						Branch, CommitMessage string
						Actions               []map[string]string
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Error(err)
					}
					if len(payload.Actions) != 1 {
						t.Errorf("expected single file commit: %+v", payload)
						w.WriteHeader(500)
						return
					}
					a := payload.Actions[0]
					decoded, _ := base64.StdEncoding.DecodeString(a["content"])
					if payload.Branch != "master" || a["last_commit_id"] != "old-sha" || a["file_path"] != "apps/office-bpm/values.yaml" || string(decoded) != content {
						t.Errorf("unsafe commit: %+v", payload)
					}
					if scenario == "commit conflict" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"id": "new-sha"})
				case strings.HasSuffix(path, "/repository/tree"):
					if r.URL.Query().Get("ref") != "repo-sha" {
						t.Error("chart not pinned to repository version")
					}
					files := []map[string]string{}
					filepath.WalkDir("../../../templates-seed/generic", func(p string, d os.DirEntry, err error) error {
						if err != nil {
							return err
						}
						if d.IsDir() {
							return nil
						}
						rel, _ := filepath.Rel("../../../templates-seed/generic", p)
						files = append(files, map[string]string{"type": "blob", "path": "templates/generic/" + filepath.ToSlash(rel)})
						return nil
					})
					json.NewEncoder(w).Encode(files)
				case strings.Contains(path, "/repository/files/"):
					filePath := strings.SplitN(path, "/repository/files/", 2)[1]
					body, last := configFixture, "old-sha"
					if filePath != "apps/office-bpm/values.yaml" {
						if r.URL.Query().Get("ref") != "repo-sha" {
							t.Error("chart file not pinned")
						}
						b, err := os.ReadFile("../../../templates-seed/generic/" + strings.TrimPrefix(filePath, "templates/generic/"))
						if err != nil {
							t.Error(err)
							w.WriteHeader(404)
							return
						}
						body = string(b)
						if scenario == "render failure" && strings.HasSuffix(filePath, "templates/deployment.yaml") {
							body = "{{ fail \"invalid config\" }}"
						}
					} else if scenario == "stale version" {
						last = "other-sha"
					}
					json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: last, CommitID: "repo-sha"})
				default:
					t.Errorf("unexpected Git request: %s", path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			app := &model.Application{Name: "office-bpm", Takeover: &model.TakeoverBinding{Namespace: "kr-local", Revision: "master", ValuesPath: "apps/office-bpm/values.yaml", ChartPath: "templates/generic"}}
			commit, err := saveValuesTarget(context.Background(), app, app.Takeover, gitlab.NewClient(server.URL, "token", gitlab.WithRetries(1)), "team/config", SaveApplicationValues{Content: content, LastCommitID: "old-sha"}, "admin", nil)
			switch scenario {
			case "success":
				if err != nil || commit != "new-sha" || commits != 1 {
					t.Fatalf("commit=%s err=%v calls=%d", commit, err, commits)
				}
			case "stale version":
				if errx.Code(err) != 40901 || commits != 0 {
					t.Fatalf("stale commit accepted: %v calls=%d", err, commits)
				}
			case "commit conflict":
				if errx.Code(err) != 40901 || commits != 1 {
					t.Fatalf("conflict not reported: %v calls=%d", err, commits)
				}
			case "render failure":
				if errx.Code(err) != 40001 || commits != 0 {
					t.Fatalf("invalid chart committed: %v calls=%d", err, commits)
				}
			}
		})
	}
}
