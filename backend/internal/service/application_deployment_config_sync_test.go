package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

func jsonInt(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func snapshotCfg(name string, replicas int) *model.ApplicationDeploymentConfig {
	return &model.ApplicationDeploymentConfig{
		Replicas: replicas,
		Containers: []model.ApplicationContainerLimit{
			{Name: name, CPURequest: "100m", MemoryRequest: "128Mi", CPULimit: "500m", MemoryLimit: "1Gi"},
		},
	}
}

// 快照命中:GitLab 已不可达时 Get 仍返回配置,不再报读取失败。
func TestGetFallsBackToDeploymentConfigSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := "snap-app"
	server, gitRepo := newKustomizeTestGitRepo(t)
	gitRepo.seedDir(t, "dev", name, name, "harbor.local/team/"+name+":v1", 4)

	repo := model.GitLabRepo{Name: "cfg", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := tx.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: name, CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(tx),
		gitlabs:        repository.NewGitLabRepoRepository(tx),
		envs:           repository.NewEnvironmentRepository(tx),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(tx),
	}
	svc.storeDeploymentConfigSnapshotCfg(context.Background(), &app, snapshotCfg(name, 4))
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
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(server.Close)
	repo := model.GitLabRepo{Name: "cfg2-" + model.NewUUID()[:6], URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: "orphan-app-" + model.NewUUID()[:6], CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}
	got, err := svc.Get(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeploymentConfig != nil || !strings.Contains(got.DeploymentConfigError, "尚未同步") {
		t.Fatalf("expected not-synced error, got: %+v", got.DeploymentConfigError)
	}
}

// 保存配置后即时刷新快照(免等后台周期)
func TestSaveValuesRefreshesSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	app := model.Application{Name: "store-app", CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx)}
	svc.storeDeploymentConfigSnapshotCfg(context.Background(), &app, snapshotCfg("store-app", 2))
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 2 || saved.DeploymentConfigSyncedAt == nil {
		t.Fatalf("snapshot not stored: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// 全量刷新:后台任务入口,成功从 Kustomize 绑定读取并更新 synced_at。
func TestSyncDeploymentConfigSnapshots(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	suffix := model.NewUUID()[:6]
	name := "bulk-app-" + suffix
	envName := "dev-" + suffix
	server, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, name, name, "harbor.local/team/"+name+":v1", 7)

	repo := model.GitLabRepo{Name: "cfg3-" + suffix, URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := model.Environment{Name: envName, IsActive: true}
	app := model.Application{Name: name, CreatedBy: "admin"}
	for _, row := range []any{&repo, &env, &app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       name,
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   dir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: name,
	}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", binding.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}
	svc.SyncDeploymentConfigSnapshots(context.Background())
	saved, err := repository.NewApplicationRepository(db).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 7 ||
		saved.DeploymentConfigSyncedAt == nil || time.Since(*saved.DeploymentConfigSyncedAt) > time.Minute {
		t.Fatalf("bulk sync failed: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// SaveValues 全链路:免审批环境提交成功后返回 commit_id 并即时刷新快照
func TestSaveValuesUpdatesSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := "save-snap-app"
	envName := "dev-snap"
	server, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, name, name, "harbor.local/team/"+name+":v1", 1)

	repo := model.GitLabRepo{Name: "cfg4", URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := model.Environment{Name: envName, IsActive: true}
	app := model.Application{Name: name, CreatedBy: "admin"}
	for _, row := range []any{&repo, &env, &app} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       name,
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   dir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: name,
	}
	if err := tx.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(tx),
		gitlabs:        repository.NewGitLabRepoRepository(tx),
		envs:           repository.NewEnvironmentRepository(tx),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(tx),
	}

	view, err := svc.GetValues(context.Background(), app.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	var three int32 = 3
	nextKust, _, _, err := kustomize.ApplyPatchUpdate(view.Files, kustomize.PatchUpdateRequest{
		Header: kustomize.HeaderMeta{
			EnvName:      envName,
			Namespace:    name,
			AppName:      name,
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: name,
		},
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: name,
		Replicas:        &three,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.SaveValues(context.Background(), app.ID, SaveApplicationValues{
		Content:      nextKust,
		LastCommitID: view.LastCommitID,
		Message:      "update replicas",
	}, "admin", env.ID)
	if err != nil || res == nil || res.CommitID == "" || res.PendingApproval {
		t.Fatalf("save failed: res=%+v err=%v", res, err)
	}
	if len(gitRepo.commits()) != 1 {
		t.Fatalf("expected single commit, got %d", len(gitRepo.commits()))
	}
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	if err != nil || saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 3 || saved.DeploymentConfigSyncedAt == nil {
		t.Fatalf("snapshot not refreshed after save: %+v %v", saved.DeploymentConfigSnapshot, err)
	}
}

// List 展示路径:快照命中即使 GitLab 不可达也无错误提示。
func TestListFallsBackToDeploymentConfigSnapshot(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}); err != nil {
		t.Fatal(err)
	}
	name := "list-snap-app-" + model.NewUUID()[:6]
	server, _ := newKustomizeTestGitRepo(t)
	repo := model.GitLabRepo{Name: "cfg5-" + name, URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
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
	svc := &ApplicationService{
		apps:    repository.NewApplicationRepository(db),
		gitlabs: repository.NewGitLabRepoRepository(db),
		envs:    repository.NewEnvironmentRepository(db),
	}
	svc.storeDeploymentConfigSnapshotCfg(context.Background(), &app, snapshotCfg(name, 5))
	findItem := func(result *repository.ApplicationListResult) *model.Application {
		for i := range result.Items {
			if result.Items[i].Name == name {
				return &result.Items[i]
			}
		}
		return nil
	}
	ctx := context.Background()
	first, err := svc.List(ctx, repository.ApplicationListFilter{Page: 1, PageSize: 50}, ApplicationListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	firstApp := findItem(first)
	if firstApp == nil || firstApp.DeploymentConfig == nil || firstApp.DeploymentConfig.Replicas != 5 || firstApp.DeploymentConfigError != "" {
		t.Fatalf("snapshot hit should serve config: %+v %v", firstApp, err)
	}
	server.Close()
	second, err := svc.List(ctx, repository.ApplicationListFilter{Page: 1, PageSize: 50}, ApplicationListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	secondApp := findItem(second)
	if secondApp == nil || secondApp.DeploymentConfig == nil ||
		secondApp.DeploymentConfig.Replicas != 5 || secondApp.DeploymentConfigError != "" {
		t.Fatalf("list snapshot fallback failed: %+v", secondApp)
	}
}

// ---- 4.2 stale-while-revalidate ----

func swrSlowKustomizeGitServer(t *testing.T, delay time.Duration) (*httptest.Server, *kustomizeTestGitRepo, func(appName string) int) {
	t.Helper()
	var countMu sync.Mutex
	counts := map[string]int{}
	repo := &kustomizeTestGitRepo{
		files:    map[string]string{},
		versions: map[string]string{},
		seq:      1,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		unescaped, _ := url.PathUnescape(r.URL.EscapedPath())
		if r.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree") {
			dir := strings.Trim(r.URL.Query().Get("path"), "/")
			if _, appName, ok := kustomize.ParseEnvAppDir(dir); ok {
				countMu.Lock()
				counts[appName]++
				countMu.Unlock()
			}
		}
		// 如果树尚未显式 seed，动态生成一份 9 副本清单
		if r.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree") {
			dir := strings.Trim(r.URL.Query().Get("path"), "/")
			if envName, appName, ok := kustomize.ParseEnvAppDir(dir); ok {
				repo.mu.Lock()
				_, hasKust := repo.files[path.Join(dir, "kustomization.yaml")]
				repo.mu.Unlock()
				if !hasKust {
					repo.seedDir(t, envName, appName, appName, "harbor.local/team/"+appName+":v1", 9)
				}
			}
		}
		repo.serve(w, r)
	}))
	t.Cleanup(server.Close)
	_ = sort.Strings
	_ = base64.StdEncoding
	_ = gitlab.File{}
	return server, repo, func(appName string) int {
		countMu.Lock()
		defer countMu.Unlock()
		return counts[appName]
	}
}

var swrNameSeq atomic.Int64

func newSWRService(t *testing.T, gitURL string) (*ApplicationService, *model.Application, *model.Environment, *gorm.DB) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	seq := swrNameSeq.Add(1)
	repo := model.GitLabRepo{Name: fmt.Sprintf("swr-config-%d", seq), URL: gitURL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := model.Environment{Name: fmt.Sprintf("swr-env-%d", seq), IsActive: true}
	app := model.Application{Name: fmt.Sprintf("swr-app-%d", seq), CreatedBy: "admin"}
	for _, row := range []any{&repo, &env, &app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       app.Name,
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   kustomize.EnvAppDir(env.Name, app.Name),
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    app.Name,
		TargetContainer: app.Name,
	}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}
	return svc, &app, &env, db
}

// 快照缺失:请求路径零 Git 往返即时返回(缺失提示),异步补齐落库
func TestSnapshotBackfillDoesNotBlockRequest(t *testing.T) {
	server, _, _ := swrSlowKustomizeGitServer(t, 1200*time.Millisecond)
	svc, app, _, _ := newSWRService(t, server.URL)
	items := []model.Application{*app}
	start := time.Now()
	svc.loadDeploymentConfigs(context.Background(), items)
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("request path must not block on Git: %v", elapsed)
	}
	if items[0].DeploymentConfig != nil || !strings.Contains(items[0].DeploymentConfigError, "尚未同步") {
		t.Fatalf("missing snapshot should flag not-synced: %+v err=%q", items[0].DeploymentConfig, items[0].DeploymentConfigError)
	}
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
	server, _, _ := swrSlowKustomizeGitServer(t, 1200*time.Millisecond)
	svc, app, _, db := newSWRService(t, server.URL)
	svc.storeDeploymentConfigSnapshotCfg(context.Background(), app, snapshotCfg(app.Name, 2))
	stale := time.Now().Add(-25 * time.Hour)
	if err := db.Model(&model.Application{}).Where("id = ?", app.ID).Update("deployment_config_synced_at", stale).Error; err != nil {
		t.Fatal(err)
	}
	saved, err := svc.apps.FindByID(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	*app = *saved
	items := []model.Application{*app}
	start := time.Now()
	svc.loadDeploymentConfigs(context.Background(), items)
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("stale snapshot must serve without waiting Git: %v", elapsed)
	}
	if items[0].DeploymentConfig == nil || items[0].DeploymentConfig.Replicas != 2 || items[0].DeploymentConfigError != "" {
		t.Fatalf("stale snapshot should serve old value: %+v err=%q", items[0].DeploymentConfig, items[0].DeploymentConfigError)
	}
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
	server, _, countFor := swrSlowKustomizeGitServer(t, 0)
	svc, fresh, env, db := newSWRService(t, server.URL)
	svc.storeDeploymentConfigSnapshotCfg(context.Background(), fresh, snapshotCfg(fresh.Name, 1))
	stale := model.Application{Name: fresh.Name + "-stale", CreatedBy: "admin"}
	if err := db.Create(&stale).Error; err != nil {
		t.Fatal(err)
	}
	staleBinding := model.ApplicationGitOpsBinding{
		ApplicationID:   stale.ID,
		EnvironmentID:   env.ID,
		Namespace:       stale.Name,
		RepoURL:         server.URL + "/team/config.git",
		Revision:        "master",
		KustomizePath:   kustomize.EnvAppDir(env.Name, stale.Name),
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    stale.Name,
		TargetContainer: stale.Name,
	}
	if err := db.Create(&staleBinding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", staleBinding.ID).Delete(&model.ApplicationGitOpsBinding{})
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
