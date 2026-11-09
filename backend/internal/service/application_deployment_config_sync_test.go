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

// 全量刷新:后台任务入口,成功更新 synced_at。
// SyncDeploymentConfigSnapshots 内部并发 4 goroutine 查询,须用连接池而非
// 单连接事务(pgx 单连接不支持并发查询,会 index out of range panic);
// 直写共享测试库,用 t.Cleanup 硬删清理。
func TestSyncDeploymentConfigSnapshots(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	name := "bulk-app"
	server := newValuesGitServer(t, func(string) string { return valuesYAML(name, 7) })
	defer server.Close()
	repo := model.GitLabRepo{Name: "cfg3", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db), envs: repository.NewEnvironmentRepository(db)}
	svc.SyncDeploymentConfigSnapshots(context.Background())
	saved, err := repository.NewApplicationRepository(db).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 7 ||
		saved.DeploymentConfigSyncedAt == nil || time.Since(*saved.DeploymentConfigSyncedAt) > time.Minute {
		t.Fatalf("bulk sync failed: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// SaveValues 全链路:提交成功后即时刷新快照
func TestSaveValuesUpdatesSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := "save-snap-app"
	current := strings.ReplaceAll(configFixture, "office-bpm", name)
	current = strings.Replace(current, "namespace: kr-local", "namespace: "+name, 1)
	replicas := 3
	content, err := patchDeploymentConfig(current, name, name, UpdateDeploymentConfig{Replicas: &replicas})
	if err != nil {
		t.Fatal(err)
	}
	commits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case strings.Contains(path, "/repository/branches/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "master"})
		case strings.HasSuffix(path, "/repository/commits"):
			commits++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "new-sha"})
		case strings.HasSuffix(path, "/repository/tree"):
			files := []map[string]string{}
			err := filepath.WalkDir("../../../templates-seed/generic", func(p string, d os.DirEntry, err error) error {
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
			if err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(files)
		case strings.Contains(path, "/repository/files/"):
			filePath := strings.SplitN(path, "/repository/files/", 2)[1]
			body, last := current, "file-sha"
			if filePath != "apps/"+name+"/values.yaml" {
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
			}
			_ = json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(body)), LastCommitID: last, CommitID: "repo-sha"})
		default:
			t.Errorf("unexpected Git request: %s", path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	repo := model.GitLabRepo{Name: "cfg4", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), gitlabs: repository.NewGitLabRepoRepository(tx)}
	commit, err := svc.SaveValues(context.Background(), app.ID, SaveApplicationValues{Content: content, LastCommitID: "file-sha", Message: "update replicas"}, "admin")
	if err != nil || commit != "new-sha" {
		t.Fatalf("save failed: commit=%s err=%v", commit, err)
	}
	if commits != 1 {
		t.Fatalf("expected single commit, got %d", commits)
	}
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != replicas || saved.DeploymentConfigSyncedAt == nil {
		t.Fatalf("snapshot not refreshed after save: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// List 展示路径:GitLab 可达时同步快照,不可达后回退库内快照且无错误提示。
// List 走 loadDeploymentConfigs 并发装配,同全量刷新测试须用连接池。
func TestListFallsBackToDeploymentConfigSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	name := "list-snap-app"
	server := newValuesGitServer(t, func(string) string { return valuesYAML(name, 5) })
	repo := model.GitLabRepo{Name: "cfg5", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db), envs: repository.NewEnvironmentRepository(db)}
	// 共享测试库含其他测试数据,按名定位目标应用,不依赖返回顺序
	findItem := func(result *repository.ApplicationListResult) *model.Application {
		for i := range result.Items {
			if result.Items[i].Name == name {
				return &result.Items[i]
			}
		}
		return nil
	}
	ctx := context.Background()
	first, err := svc.List(ctx, repository.ApplicationListFilter{Page: 1, PageSize: 10}, ApplicationListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	firstApp := findItem(first)
	if firstApp == nil || firstApp.DeploymentConfig == nil || firstApp.DeploymentConfig.Replicas != 5 {
		t.Fatalf("first list should sync snapshot: %+v %v", firstApp, err)
	}
	server.Close()
	second, err := svc.List(ctx, repository.ApplicationListFilter{Page: 1, PageSize: 10}, ApplicationListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secondApp := findItem(second)
	if secondApp == nil || secondApp.DeploymentConfig == nil ||
		secondApp.DeploymentConfig.Replicas != 5 || secondApp.DeploymentConfigError != "" {
		if secondApp == nil {
			t.Fatal("list snapshot fallback: target app missing in second list")
		}
		t.Fatalf("list snapshot fallback failed: cfg=%+v err=%s", secondApp.DeploymentConfig, secondApp.DeploymentConfigError)
	}
}
