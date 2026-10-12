package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// valuesYAML 构造普通应用(名字 name,命名空间即应用名)的合法 values
func valuesYAML(name string, replicas int) string {
	return "# comment\napp:\n  name: " + name + "\n  namespace: " + name + "\nreplicas: " +
		jsonInt(replicas) + "\ncontainers:\n  - name: " + name + "\n    resources:\n      limits:\n        cpu: 250m\n        memory: 512Mi\n"
}

func jsonInt(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func newValuesGitServer(t *testing.T, body func(name string) string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write: %s", r.Method)
		}
		// URL 形如 /api/v4/projects/{id}/repository/files/apps%2F{name}%2Fvalues.yaml?ref=master
		// 服务端 r.URL.Path 已解码(%2F→/),两种形式都兼容
		p := r.URL.Path
		var name string
		if i := strings.Index(p, "files/apps%2F"); i >= 0 {
			name = strings.TrimPrefix(p[i:], "files/apps%2F")
			name = strings.TrimSuffix(name, "%2Fvalues.yaml")
		} else if i := strings.Index(p, "files/apps/"); i >= 0 {
			name = strings.TrimPrefix(p[i:], "files/apps/")
			name = strings.TrimSuffix(name, "/values.yaml")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gitlab.File{
			Content:      base64.StdEncoding.EncodeToString([]byte(body(name))),
			LastCommitID: "file-sha",
			CommitID:     "repo-sha",
		})
	}))
}

// 快照命中:GitLab 已不可达时 Get 仍返回配置,不再报读取失败
func TestGetFallsBackToDeploymentConfigSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := "snap-app"
	server := newValuesGitServer(t, func(string) string { return valuesYAML(name, 4) })
	repo := model.GitLabRepo{Name: "cfg", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx), envs: repository.NewEnvironmentRepository(tx)}
	ctx := context.Background()
	first, err := svc.Get(ctx, app.ID)
	if err != nil || first.DeploymentConfig == nil || first.DeploymentConfig.Replicas != 4 {
		t.Fatalf("first load should sync snapshot: %+v %v", first, err)
	}
	if first.DeploymentConfigSyncedAt == nil {
		t.Fatal("synced_at missing after sync")
	}
	server.Close()
	second, err := svc.Get(ctx, app.ID)
	if err != nil || second.DeploymentConfig == nil || second.DeploymentConfig.Replicas != 4 || second.DeploymentConfigError != "" {
		t.Fatalf("snapshot fallback failed: cfg=%+v err=%s getErr=%v", second.DeploymentConfig, second.DeploymentConfigError, err)
	}
}

// 快照缺失且 GitLab 不可达:给出"尚未同步"文案
func TestGetWithoutSnapshotAndUnreachableGitLab(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	repo := model.GitLabRepo{Name: "cfg2", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: "orphan-app", CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx), envs: repository.NewEnvironmentRepository(tx)}
	got, err := svc.Get(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeploymentConfig != nil || !strings.Contains(got.DeploymentConfigError, "尚未同步") {
		t.Fatalf("expected not-synced error, got: %+v", got.DeploymentConfigError)
	}
}

// 保存 values 后即时刷新快照(免等后台周期)
func TestSaveValuesRefreshesSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	app := model.Application{Name: "store-app", CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", Namespace: "store-app"}}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx)}
	svc.storeDeploymentConfigSnapshot(context.Background(), &app, valuesYAML("store-app", 2))
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 2 || saved.DeploymentConfigSyncedAt == nil {
		t.Fatalf("snapshot not stored: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// 全量刷新:后台任务入口,成功更新 synced_at
func TestSyncDeploymentConfigSnapshots(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := "bulk-app"
	server := newValuesGitServer(t, func(string) string { return valuesYAML(name, 7) })
	defer server.Close()
	repo := model.GitLabRepo{Name: "cfg3", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx), envs: repository.NewEnvironmentRepository(tx)}
	svc.SyncDeploymentConfigSnapshots(context.Background())
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 7 ||
		saved.DeploymentConfigSyncedAt == nil || time.Since(*saved.DeploymentConfigSyncedAt) > time.Minute {
		t.Fatalf("bulk sync failed: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}
