package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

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

// 快照命中:GitLab 已不可达时 Get 仍返回配置,不再报读取失败。
// 4.2 SWR 后请求路径不再同步拉取,快照由本测试预先落库。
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
	app.Takeover = &model.TakeoverBinding{Status: "registered", Namespace: name}
	svc.storeDeploymentConfigSnapshot(context.Background(), &app, app.Takeover.Namespace, valuesYAML(name, 4))
	ctx := context.Background()
	first, err := svc.Get(ctx, app.ID)
	if err != nil || first.DeploymentConfig == nil || first.DeploymentConfig.Replicas != 4 || first.DeploymentConfigError != "" {
		t.Fatalf("snapshot hit should serve config: %+v %v", first.DeploymentConfig, err)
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

// 快照缺失且 GitLab 不可达:给出"尚未同步"文案,请求不被仓库拖住(SWR 异步补齐)
func TestGetWithoutSnapshotAndUnreachableGitLab(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	repo := model.GitLabRepo{Name: "cfg2", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: "orphan-app", CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db), envs: repository.NewEnvironmentRepository(db)}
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
	svc.storeDeploymentConfigSnapshot(context.Background(), &app, app.Takeover.Namespace, valuesYAML("store-app", 2))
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
	commit, err := svc.SaveValues(context.Background(), app.ID, SaveApplicationValues{Content: content, LastCommitID: "file-sha", Message: "update replicas"}, "admin", "")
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

// List 展示路径:快照命中即使 GitLab 不可达也无错误提示。
// 4.2 SWR 后快照由本测试预先落库,请求路径零 Git 往返。
// List 走 loadDeploymentConfigs 装配,须用连接池。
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
	app.Takeover = &model.TakeoverBinding{Status: "registered", Namespace: name}
	svc.storeDeploymentConfigSnapshot(context.Background(), &app, app.Takeover.Namespace, valuesYAML(name, 5))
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
	if firstApp == nil || firstApp.DeploymentConfig == nil || firstApp.DeploymentConfig.Replicas != 5 || firstApp.DeploymentConfigError != "" {
		t.Fatalf("snapshot hit should serve config: %+v %v", firstApp, err)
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

// ---- 4.2 stale-while-revalidate ----

// swrSlowGitServer Git 端点每请求 sleep delay 才返回(模拟不可达/慢仓库),
// values 文件 GET 按 app 名计数(其余请求 404)
func swrSlowGitServer(t *testing.T, delay time.Duration) (*httptest.Server, func(name string) int) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		// r.URL.Path 已解码(%2F→/)
		p := r.URL.Path
		if i := strings.Index(p, "files/apps/"); i >= 0 && r.Method == http.MethodGet {
			name := strings.TrimSuffix(strings.TrimPrefix(p[i:], "files/apps/"), "/values.yaml")
			mu.Lock()
			counts[name]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(gitlab.File{Content: base64.StdEncoding.EncodeToString([]byte(valuesYAML(name, 9))), LastCommitID: "file-sha", CommitID: "repo-sha"})
			return
		}
		w.WriteHeader(404)
	}))
	t.Cleanup(server.Close)
	return server, func(name string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[name]
	}
}

var swrNameSeq atomic.Int64

func newSWRService(t *testing.T, gitURL string) (*ApplicationService, *model.Application, *gorm.DB) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	seq := swrNameSeq.Add(1)
	repo := model.GitLabRepo{Name: fmt.Sprintf("swr-config-%d", seq), URL: gitURL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: fmt.Sprintf("swr-app-%d", seq), CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	// storeDeploymentConfigSnapshot 契约要求 Takeover 非空(读 Namespace)
	app.Takeover = &model.TakeoverBinding{Status: "registered", Namespace: app.Name}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db), envs: repository.NewEnvironmentRepository(db)}
	return svc, &app, db
}

// 快照缺失:请求路径零 Git 往返即时返回(缺失提示),异步补齐落库
func TestSnapshotBackfillDoesNotBlockRequest(t *testing.T) {
	server, _ := swrSlowGitServer(t, 3*time.Second)
	svc, app, _ := newSWRService(t, server.URL)
	items := []model.Application{*app}
	start := time.Now()
	svc.loadDeploymentConfigs(context.Background(), items)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("request path must not block on Git: %v", elapsed)
	}
	if items[0].DeploymentConfig != nil || !strings.Contains(items[0].DeploymentConfigError, "尚未同步") {
		t.Fatalf("missing snapshot should flag not-synced: %+v err=%q", items[0].DeploymentConfig, items[0].DeploymentConfigError)
	}
	// 异步补齐:慢 Git(3s)完成落库
	deadline := time.Now().Add(8 * time.Second)
	for {
		saved, err := svc.apps.FindByID(context.Background(), app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DeploymentConfigSnapshot != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("async backfill did not persist snapshot within 8s")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// 快照过期:立即返回旧值,过期异步刷新
func TestSnapshotStaleServedImmediately(t *testing.T) {
	server, _ := swrSlowGitServer(t, 3*time.Second)
	svc, app, db := newSWRService(t, server.URL)
	svc.storeDeploymentConfigSnapshot(context.Background(), app, app.Takeover.Namespace, valuesYAML(app.Name, 2))
	stale := time.Now().Add(-25 * time.Hour)
	if err := db.Model(&model.Application{}).Where("id = ?", app.ID).Update("deployment_config_synced_at", stale).Error; err != nil {
		t.Fatal(err)
	}
	// store 只落库不回填内存,重载使快照/synced_at 就位
	saved, err := svc.apps.FindByID(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	*app = *saved
	items := []model.Application{*app}
	start := time.Now()
	svc.loadDeploymentConfigs(context.Background(), items)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stale snapshot must serve without waiting Git: %v", elapsed)
	}
	if items[0].DeploymentConfig == nil || items[0].DeploymentConfig.Replicas != 2 || items[0].DeploymentConfigError != "" {
		t.Fatalf("stale snapshot should serve old value: %+v err=%q", items[0].DeploymentConfig, items[0].DeploymentConfigError)
	}
	// 异步刷新:synced_at 更新到阈值内
	deadline := time.Now().Add(8 * time.Second)
	for {
		saved, err := svc.apps.FindByID(context.Background(), app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DeploymentConfigSyncedAt != nil && time.Since(*saved.DeploymentConfigSyncedAt) < deploymentConfigSnapshotTTL {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("async refresh did not update synced_at within 8s")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// 后台全量刷新只拉缺失/过期应用,新鲜快照跳过
func TestSyncDeploymentConfigSnapshotsSkipsFresh(t *testing.T) {
	server, countFor := swrSlowGitServer(t, 0)
	svc, fresh, db := newSWRService(t, server.URL)
	svc.storeDeploymentConfigSnapshot(context.Background(), fresh, fresh.Takeover.Namespace, valuesYAML(fresh.Name, 1))
	stale := model.Application{Name: fresh.Name + "-stale", CreatedBy: "admin"}
	if err := db.Create(&stale).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", stale.ID).Delete(&model.Application{})
	})
	svc.SyncDeploymentConfigSnapshots(context.Background())
	if got := countFor(fresh.Name); got != 0 {
		t.Fatalf("fresh snapshot must be skipped by background sync: %d requests", got)
	}
	saved, err := svc.apps.FindByID(context.Background(), stale.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil {
		t.Fatalf("stale app must be synced: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}
