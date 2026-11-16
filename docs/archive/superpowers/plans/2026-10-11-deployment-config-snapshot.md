# 应用部署配置快照与实际运行配置 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 应用列表/详情的副本数与资源限制改为读库内快照(后台任务定期从 GitLab 刷新,读失败回退快照不再报错),编辑入口保持实时读 GitLab,详情页新增只读的"实际运行配置(集群)"卡片。

**Architecture:** `applications` 表新增 `deployment_config_snapshot` jsonb 与 `deployment_config_synced_at` 两列作为展示层快照;`loadDeploymentConfig` 不再每次请求直读 GitLab,改为读快照、缺失时同步拉取一次;leader 后台任务每 5 分钟全量刷新。GitLab 期望配置(编辑,走 `GetValues`/`SaveValues` 实时读 + `LastCommitID` 乐观锁)不变。新增 `GET /applications/:id/runtime-config` 按部署位置从集群读 Deployment 实际副本数与资源限制,与 GitOps 期望配置并排展示、互不替代。

**Tech Stack:** Go(gin/gorm/Postgres/client-go)、React(antd/@tanstack/react-query/vitest)。

---

## 背景与现状(执行者必读)

- `backend/internal/service/application_deployment_config.go:270` 的 `loadDeploymentConfig` 目前每次都直读 GitLab values.yaml 解析副本/资源,失败置 `DeploymentConfigError`,导致列表页在 GitLab 网络差时整页"读取失败"。
- 编辑路径与本改造无关:`ApplicationEditor.tsx` 打开弹窗时经 `GET /applications/:id/template-values`(后端 `GetValues`)实时读 GitLab,提交用响应里的 `last_commit_id` 做乐观锁——保持不动。
- 应用表已有 `default_replicas/cpu_limit/memory_limit` 三列(部署默认值语义,创建时写入),`Application.DeploymentConfig` 是 `gorm:"-"` 临时装配字段。
- 测试模式:service 层测试用 `testServiceDB(t)`(Postgres,无库自动 SKIP)+ `tx := db.Begin(); defer tx.Rollback()`;GitLab 用 `httptest.NewServer` 假服务 + `gitlab.NewClient(server.URL, "token", gitlab.WithRetries(1))`;K8s 用 httptest 假 API server(参照 `takeover_runtime_test.go`)。测试构造 service:`&ApplicationService{apps: ..., gitlabs: ..., envs: ...}`。
- 迁移双轨制:migrations/*.sql 逐语句执行,且 `tests/integration/migration_drift_test.go` 会对齐 migrations 与 AutoMigrate 的列集合——**模型加列必须同步加迁移文件,否则 CI 失败**。下一个迁移编号 0037。
- leader 后台任务集中在 `backend/cmd/server/leader_tasks.go`(`startLeaderTasks`,模式:safego.Go + ticker + drain done chan),依赖经 `leaderTaskDeps` 注入,装配点 `main.go:248`。
- k8s 读取统一走 `internal/k8s` 包函数(kubeconfig []byte 入参,`newClientset` 内部 10 分钟 TTL 缓存)。

---

### Task 1: 模型与迁移——快照列

**Files:**
- Modify: `backend/internal/model/application.go:51-78`
- Create: `backend/migrations/0037_application_deployment_config_snapshot.sql`

- [ ] **Step 1: 写迁移文件**

创建 `backend/migrations/0037_application_deployment_config_snapshot.sql`:

```sql
-- 应用部署配置快照:列表/详情展示层数据源(leader 后台任务定期从 GitLab 刷新,
-- GitLab 抖动时回退快照);编辑入口 template-values 仍实时读 GitLab,快照不作为提交基线
ALTER TABLE applications ADD COLUMN IF NOT EXISTS deployment_config_snapshot JSONB;
ALTER TABLE applications ADD COLUMN IF NOT EXISTS deployment_config_synced_at TIMESTAMPTZ;
```

- [ ] **Step 2: 模型加字段**

在 `backend/internal/model/application.go` 的 `Application` struct 中,`DeploymentConfigError` 字段后追加:

```go
	// DeploymentConfigSnapshot 部署配置快照(展示层数据源):leader 后台任务定期从
	// GitLab 刷新,读失败时列表/详情回退本快照;编辑入口仍实时读 GitLab,不作为提交基线
	DeploymentConfigSnapshot *ApplicationDeploymentConfig `gorm:"serializer:json;type:jsonb;column:deployment_config_snapshot" json:"-"`
	// DeploymentConfigSyncedAt 快照最近一次从 GitLab 同步成功的时间
	DeploymentConfigSyncedAt *time.Time `gorm:"column:deployment_config_synced_at" json:"deployment_config_synced_at,omitempty"`
```

注意:`time` 已在该文件 import。

- [ ] **Step 3: 编译 + drift 门禁**

```bash
cd backend && go build ./... && go vet ./internal/model/...
go test ./tests/integration -run TestMigrationDrift -count=1
```

Expected: build 通过;TestMigrationDrift PASS(本地无 Postgres 时该测试 SKIP,CI 覆盖)。

- [ ] **Step 4: Commit**

```bash
git add backend/internal/model/application.go backend/migrations/0037_application_deployment_config_snapshot.sql
git commit -m "feat: 应用部署配置快照列(模型与迁移)"
```

---

### Task 2: repository 快照写入

**Files:**
- Modify: `backend/internal/repository/application_repository.go`
- Test: `backend/internal/repository/application_repository_test.go`

- [ ] **Step 1: 写失败测试**

在 `application_repository_test.go` 末尾追加(该文件已有 `testRepoDB` 之类的测试 DB 获取方式;若文件内使用的是别的 helper 名,以文件内现有 helper 为准替换 `testRepoDB`):

```go
func TestUpdateDeploymentConfigSnapshot(t *testing.T) {
	db := testRepoDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	app := &model.Application{Name: fmt.Sprintf("snap-%d", time.Now().UnixNano()), CreatedBy: "admin"}
	if err := tx.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewApplicationRepository(tx)
	cfg := &model.ApplicationDeploymentConfig{Replicas: 3, Containers: []model.ApplicationContainerLimit{{Name: "app", CPULimit: "500m", MemoryLimit: "1Gi"}}}
	if err := repo.UpdateDeploymentConfigSnapshot(context.Background(), app.ID, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.FindByID(context.Background(), app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 3 ||
		saved.DeploymentConfigSnapshot.Containers[0].CPULimit != "500m" ||
		saved.DeploymentConfigSyncedAt == nil ||
		saved.DefaultReplicas != 3 || saved.CPULimit != "500m" || saved.MemoryLimit != "1Gi" {
		t.Fatalf("snapshot not persisted: %+v synced=%v", saved.DeploymentConfigSnapshot, saved.DeploymentConfigSyncedAt)
	}
}
```

先读 `application_repository_test.go` 现有头部:若缺 `context`/`time`/`fmt` import 则补齐;确认其测试 DB helper 名(文件内已有的写法),替换上面 `testRepoDB`。

- [ ] **Step 2: 运行确认失败**

```bash
cd backend && go test ./internal/repository -run TestUpdateDeploymentConfigSnapshot -count=1
```

Expected: FAIL,`repo.UpdateDeploymentConfigSnapshot undefined`。

- [ ] **Step 3: 实现**

在 `application_repository.go` 的 `Update` 方法后追加(需要 `time` 与 `encoding/json` import):

```go
// UpdateDeploymentConfigSnapshot 持久化部署配置快照并同步派生三列
// (default_replicas/cpu_limit/memory_limit 保持与快照一致,作展示回退与部署默认值)。
// 通过 Select 指定列走 schema 序列化(jsonb),零值列也会写入。
func (r *ApplicationRepository) UpdateDeploymentConfigSnapshot(ctx context.Context, id string, cfg *model.ApplicationDeploymentConfig) error {
	now := time.Now()
	app := &model.Application{
		ID:                       id,
		DeploymentConfigSnapshot: cfg,
		DeploymentConfigSyncedAt: &now,
	}
	if cfg != nil {
		app.DefaultReplicas = cfg.Replicas
		if len(cfg.Containers) > 0 {
			app.CPULimit = cfg.Containers[0].CPULimit
			app.MemoryLimit = cfg.Containers[0].MemoryLimit
		}
	}
	return r.db.WithContext(ctx).Model(app).
		Select("deployment_config_snapshot", "deployment_config_synced_at", "default_replicas", "cpu_limit", "memory_limit").
		Updates(app).Error
}
```

注意:`json.Marshal` 不需要(Select 路径走 gorm serializer),不加 `encoding/json` import。

- [ ] **Step 4: 运行确认通过**

```bash
cd backend && go test ./internal/repository -run TestUpdateDeploymentConfigSnapshot -count=1
```

Expected: PASS(无本地 PG 时 SKIP,属可接受)。

- [ ] **Step 5: Commit**

```bash
git add backend/internal/repository/application_repository.go backend/internal/repository/application_repository_test.go
git commit -m "feat: 应用部署配置快照持久化方法"
```

---

### Task 3: service 快照同步与展示装配改造

**Files:**
- Create: `backend/internal/service/application_deployment_config_sync.go`
- Modify: `backend/internal/service/application_deployment_config.go:270-298`(`loadDeploymentConfig`)
- Modify: `backend/internal/service/application_values.go:203-218`(`SaveValues` 成功后即时刷新快照)
- Test: `backend/internal/service/application_deployment_config_sync_test.go`

- [ ] **Step 1: 写失败测试**

创建 `backend/internal/service/application_deployment_config_sync_test.go`:

```go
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
		// URL: /api/v4/projects/{id}/repository/files/apps%2F{name}%2Fvalues.yaml?ref=master
		p := r.URL.Path
		var name string
		if i := strings.Index(p, "files/apps%2F"); i >= 0 {
			name = strings.TrimPrefix(p[i:], "files/apps%2F")
			name = strings.TrimSuffix(name, "%2Fvalues.yaml")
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

// 快照缺失且 GitLab 不可达:给出"尚未同步"文案,而非把错误吞成空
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

// 全量刷新:后台任务入口,成功更新 synced_at,失败保留旧快照不报错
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
```

注意:`svc.Get` 会调 `AttachDeploymentLocationsByID`(查询 deployment_records 表)——`testServiceDB` 的 AutoMigrate 已建该表,无需额外迁移。

- [ ] **Step 2: 运行确认失败**

```bash
cd backend && go test ./internal/service -run 'TestGetFallsBack|TestGetWithoutSnapshot|TestSaveValuesRefreshes|TestSyncDeploymentConfigSnapshots' -count=1
```

Expected: FAIL(`storeDeploymentConfigSnapshot`/`SyncDeploymentConfigSnapshots` undefined;`DeploymentConfigSyncedAt` 已在 Task 1 定义)。

- [ ] **Step 3: 实现同步文件**

创建 `backend/internal/service/application_deployment_config_sync.go`:

```go
package service

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 部署配置快照同步:展示层(列表/详情)读库内快照,后台任务与写路径负责刷新;
// 编辑入口(GetValues/SaveValues)仍实时读 GitLab 并依赖 last_commit_id 乐观锁,
// 快照仅用于展示回退,不作为提交基线。

// syncDeploymentConfigSnapshot 从 GitLab 读取 values 并持久化快照与派生三列。
func (s *ApplicationService) syncDeploymentConfigSnapshot(ctx context.Context, app *model.Application) error {
	target := *app
	if target.Takeover == nil {
		b, err := s.defaultValuesBinding(ctx, &target)
		if err != nil {
			return err
		}
		target.Takeover = b
	}
	c, project, err := s.valuesClient(ctx, &target)
	if err != nil {
		return err
	}
	f, err := c.GetFile(ctx, project, target.Takeover.ValuesPath, target.Takeover.Revision)
	if err != nil {
		return err
	}
	content, err := f.DecodedContent()
	if err != nil {
		return err
	}
	cfg, err := readDeploymentConfig(content, app.Name, target.Takeover.Namespace)
	if err != nil {
		return err
	}
	return s.apps.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg)
}

// storeDeploymentConfigSnapshot 以已知 values 内容直接落快照(保存提交后调用,
// 免二次 GitLab 往返);解析失败静默丢弃,由后台周期与下次读取兜底。
func (s *ApplicationService) storeDeploymentConfigSnapshot(ctx context.Context, app *model.Application, content string) {
	cfg, err := readDeploymentConfig(content, app.Name, app.Takeover.Namespace)
	if err != nil {
		return
	}
	if err := s.apps.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); err != nil {
		logger.L.Warn("部署配置快照写入失败", zap.String("application", app.Name), zap.Error(err))
	}
}

// SyncDeploymentConfigSnapshots 刷新全部应用的部署配置快照(leader 后台任务入口):
// 并发 4、单应用 30s 超时;单应用失败保留旧快照仅记日志,不阻断其余应用。
func (s *ApplicationService) SyncDeploymentConfigSnapshots(ctx context.Context) {
	apps, err := s.apps.ListAllApplications(ctx)
	if err != nil {
		logger.L.Warn("读取应用列表失败,跳过配置快照刷新", zap.Error(err))
		return
	}
	limit := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range apps {
		wg.Add(1)
		go func(app *model.Application) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				return
			}
			syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := s.syncDeploymentConfigSnapshot(syncCtx, app); err != nil {
				logger.L.Warn("部署配置快照刷新失败", zap.String("application", app.Name), zap.Error(err))
			}
		}(&apps[i])
	}
	wg.Wait()
}
```

`sync` 已在该文件 import(`sync.WaitGroup`)。

- [ ] **Step 4: 改造 loadDeploymentConfig**

替换 `application_deployment_config.go:270-298` 的 `loadDeploymentConfig`:

```go
// loadDeploymentConfig 装配展示用部署配置:读库内快照,缺失时同步拉取一次。
// GitLab 抖动时快照命中即正常返回;仅快照缺失且同步失败才提示"尚未同步"。
// 编辑表单不走本函数——ApplicationEditor 打开时经 GetValues 实时读 GitLab。
func (s *ApplicationService) loadDeploymentConfig(ctx context.Context, app *model.Application) {
	if app.DeploymentConfigSnapshot != nil {
		app.DeploymentConfig = app.DeploymentConfigSnapshot
		return
	}
	if err := s.syncDeploymentConfigSnapshot(ctx, app); err != nil {
		app.DeploymentConfigError = "部署配置尚未同步(读取 GitOps 仓库失败),请稍后刷新重试"
		return
	}
	fresh, err := s.apps.FindByID(ctx, app.ID)
	if err == nil && fresh.DeploymentConfigSnapshot != nil {
		app.DeploymentConfig = fresh.DeploymentConfigSnapshot
		app.DeploymentConfigSyncedAt = fresh.DeploymentConfigSyncedAt
		app.DefaultReplicas = fresh.DefaultReplicas
		app.CPULimit, app.MemoryLimit = fresh.CPULimit, fresh.MemoryLimit
	}
}
```

- [ ] **Step 5: SaveValues 成功后即时刷新**

在 `application_values.go` 的 `SaveValues` 中,`return saveValuesTarget(...)` 改为:

```go
	commit, err := saveValuesTarget(ctx, app, c, project, in, operator, s.gitOpsLocker)
	if err != nil {
		return "", err
	}
	// 提交成功后用已知内容即时刷新快照,编辑保存不必等后台周期
	s.storeDeploymentConfigSnapshot(ctx, app, in.Content)
	return commit, nil
```

- [ ] **Step 6: 运行新测试 + 既有部署配置测试**

```bash
cd backend && go test ./internal/service -run 'TestGetFallsBack|TestGetWithoutSnapshot|TestSaveValuesRefreshes|TestSyncDeploymentConfigSnapshots|TestApplicationGitConfigSourceAndApproval|TestSaveConfigYAML' -count=1
```

Expected: PASS。注意 `TestApplicationGitConfigSourceAndApproval` 断言 `read.DefaultReplicas != 0` 会失败的话,检查快照命中分支是否漏回填三列(该用例走"快照缺失→同步"分支,同步后 FindByID 回填 DefaultReplicas=0)。

- [ ] **Step 7: Commit**

```bash
git add backend/internal/service/application_deployment_config_sync.go backend/internal/service/application_deployment_config_sync_test.go backend/internal/service/application_deployment_config.go backend/internal/service/application_values.go
git commit -m "feat: 部署配置展示改读快照,失败回退不再报错"
```

---

### Task 4: leader 后台刷新任务

**Files:**
- Modify: `backend/cmd/server/leader_tasks.go`(清单注释 1-8、`leaderTaskDeps`、`startLeaderTasks`、drain map)
- Modify: `backend/cmd/server/main.go:248-259`(装配)

- [ ] **Step 1: leaderTaskDeps 加字段**

`leader_tasks.go` 的 `leaderTaskDeps` struct 中 `ldapSvc` 之后追加:

```go
	appSvc *service.ApplicationService
```

- [ ] **Step 2: startLeaderTasks 加任务**

在 `// 7. 制品磁盘用量周期导出` 代码块之后、`return` 之前追加:

```go
	// 8. 应用部署配置快照刷新(每 5 分钟):展示层读库内快照,GitLab 抖动不影响
	// 列表/详情;编辑入口(template-values)仍实时读 GitLab。
	// 启动延迟 1 分钟错开启动高峰;快照缺失时 API 读取路径已有同步兜底
	configSyncDone := make(chan struct{})
	safego.Go("application.configSnapshotSyncer", func() {
		defer close(configSyncDone)
		sync := func() {
			syncCtx, syncCancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer syncCancel()
			d.appSvc.SyncDeploymentConfigSnapshots(syncCtx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		sync()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sync()
			}
		}
	})
```

drain 函数的 map 里追加一项:

```go
			"配置快照刷新": configSyncDone,
```

文件头注释任务清单追加一行 `//  8. application.configSnapshotSyncer —— 应用部署配置快照周期刷新`。

- [ ] **Step 3: main.go 装配**

`main.go:248` 的 `leaderDeps := leaderTaskDeps{...}` 中追加字段:

```go
		appSvc:           appSvc,
```

- [ ] **Step 4: 编译**

```bash
cd backend && go build ./... && go vet ./cmd/server/...
```

Expected: 通过。

- [ ] **Step 5: Commit**

```bash
git add backend/cmd/server/leader_tasks.go backend/cmd/server/main.go
git commit -m "feat: leader 后台任务周期刷新部署配置快照"
```

---

### Task 5: k8s Deployment 运行态摘要

**Files:**
- Create: `backend/internal/k8s/deployment_summary.go`
- Test: `backend/internal/k8s/deployment_summary_test.go`

- [ ] **Step 1: 写失败测试**

创建 `backend/internal/k8s/deployment_summary_test.go`(参照包内既有测试风格;若包内没有 httptest 先例,直接按下述实现):

```go
package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGetDeploymentSummary(t *testing.T) {
	replicas := int32(3)
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "ns1"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "app", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					}}},
					{Name: "sidecar"},
				}},
			},
		},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 2, AvailableReplicas: 2},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/ns1/deployments/demo":
			_ = json.NewEncoder(w).Encode(dep)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	kubeconfig := []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n")
	out, err := GetDeploymentSummary(context.Background(), kubeconfig, "ns1", "demo")
	if err != nil || out.Desired != 3 || out.Ready != 2 || len(out.Containers) != 2 ||
		out.Containers[0].CPULimit != "500m" || out.Containers[0].MemoryLimit != "1Gi" || out.Containers[1].CPULimit != "" {
		t.Fatalf("wrong summary: %+v %v", out, err)
	}
	if _, err := GetDeploymentSummary(context.Background(), kubeconfig, "ns1", "missing"); err == nil {
		t.Fatal("missing deployment should error (caller checks IsNotFound)")
	}
}
```

- [ ] **Step 2: 运行确认失败**

```bash
cd backend && go test ./internal/k8s -run TestGetDeploymentSummary -count=1
```

Expected: FAIL,`GetDeploymentSummary undefined`。

- [ ] **Step 3: 实现**

创建 `backend/internal/k8s/deployment_summary.go`:

```go
package k8s

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DeploymentSummary Deployment 运行态摘要(实际副本与容器资源限制,只读运维视角)
type DeploymentSummary struct {
	Desired    int32                      `json:"desired"`   // spec.replicas(未设置按 1)
	Ready      int32                      `json:"ready"`     // status.readyReplicas
	Available  int32                      `json:"available"` // status.availableReplicas
	Containers []DeploymentContainerLimit `json:"containers"`
}

type DeploymentContainerLimit struct {
	Name        string `json:"name"`
	CPULimit    string `json:"cpu_limit"`
	MemoryLimit string `json:"memory_limit"`
}

// GetDeploymentSummary 读取单个 Deployment 的副本数与容器 limits。
// 不存在时返回 k8s API 错误,调用方用 apierrors.IsNotFound 区分未部署。
func GetDeploymentSummary(ctx context.Context, kubeconfig []byte, namespace, name string) (*DeploymentSummary, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	out := &DeploymentSummary{Desired: 1, Ready: d.Status.ReadyReplicas, Available: d.Status.AvailableReplicas}
	if d.Spec.Replicas != nil {
		out.Desired = *d.Spec.Replicas
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		item := DeploymentContainerLimit{Name: c.Name}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			item.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			item.MemoryLimit = q.String()
		}
		out.Containers = append(out.Containers, item)
	}
	return out, nil
}
```

- [ ] **Step 4: 运行确认通过**

```bash
cd backend && go test ./internal/k8s -run TestGetDeploymentSummary -count=1
```

Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add backend/internal/k8s/deployment_summary.go backend/internal/k8s/deployment_summary_test.go
git commit -m "feat: k8s Deployment 运行态摘要读取"
```

---

### Task 6: RuntimeConfigs service + handler + 路由

**Files:**
- Create: `backend/internal/service/application_runtime.go`
- Modify: `backend/internal/handler/application_handler.go`(追加 handler)
- Modify: `backend/internal/router/router.go:212-233`(apps 组加路由)
- Test: `backend/internal/service/application_runtime_test.go`

- [ ] **Step 1: 写失败测试**

创建 `backend/internal/service/application_runtime_test.go`:

```go
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestApplicationRuntimeConfigs(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	seq := time.Now().UnixNano()
	deployedName, missingName := fmt.Sprintf("rt-live-%d", seq), fmt.Sprintf("rt-gone-%d", seq)
	replicas := int32(3)
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deployedName, Namespace: "rt-ns"},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
			}}}},
		}},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 2, AvailableReplicas: 2},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/apis/apps/v1/namespaces/rt-ns/deployments/"+deployedName {
			_ = json.NewEncoder(w).Encode(dep)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n", server.URL)
	env := model.Environment{Name: fmt.Sprintf("rt-env-%d", seq), K8sKubeconfig: kubeconfig, IsActive: true}
	if err := tx.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	// 接管应用:binding 即部署位置;缺失应用:404 → NotFound;另一应用无任何位置 → 空数组
	live := model.Application{Name: deployedName, CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "rt-ns"}}
	gone := model.Application{Name: missingName, CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "rt-ns"}}
	plain := model.Application{Name: fmt.Sprintf("rt-plain-%d", seq), GitRepo: "https://git.example.com/x.git", CreatedBy: "admin"}
	for _, app := range []*model.Application{&live, &gone, &plain} {
		if err := tx.Create(app).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), envs: repository.NewEnvironmentRepository(tx)}
	ctx := context.Background()

	items, err := svc.RuntimeConfigs(ctx, live.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("live runtime: %+v %v", items, err)
	}
	if items[0].DesiredReplicas != 3 || items[0].ReadyReplicas != 2 || items[0].NotFound || items[0].Error != "" ||
		len(items[0].Containers) != 1 || items[0].Containers[0].CPULimit != "250m" {
		t.Fatalf("wrong runtime summary: %+v", items[0])
	}

	items, err = svc.RuntimeConfigs(ctx, gone.ID)
	if err != nil || len(items) != 1 || !items[0].NotFound || items[0].Error != "" {
		t.Fatalf("missing deployment not marked: %+v %v", items, err)
	}

	items, err = svc.RuntimeConfigs(ctx, plain.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("undeployed app should have no locations: %+v %v", items, err)
	}
}
```

注意:接管应用的 `deployment_locations` 由 `attachDeploymentLocations` 装配(binding registered),不依赖 deployment_records。普通应用 `plain` 无部署记录 → 位置为空 → 返回空数组。

- [ ] **Step 2: 运行确认失败**

```bash
cd backend && go test ./internal/service -run TestApplicationRuntimeConfigs -count=1
```

Expected: FAIL,`RuntimeConfigs undefined`。

- [ ] **Step 3: 实现 service**

创建 `backend/internal/service/application_runtime.go`:

```go
package service

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"k8s.io/apimachinery/pkg/api/errors"
)

// ApplicationRuntimeConfig 应用在单个部署位置的实际运行配置(集群读取,只读运维视角,
// 与 GitOps 期望配置 deployment_config 并排展示、互不替代)
type ApplicationRuntimeConfig struct {
	EnvironmentID   string                            `json:"environment_id"`
	EnvironmentName string                            `json:"environment_name"`
	Namespace       string                            `json:"namespace"`
	DesiredReplicas int32                             `json:"desired_replicas"`
	ReadyReplicas   int32                             `json:"ready_replicas"`
	Containers      []model.ApplicationContainerLimit `json:"containers"`
	// NotFound 集群中无此应用的 Deployment(尚未部署或已清理)
	NotFound bool `json:"not_found"`
	// Error 该位置读取失败原因(单位置失败不阻断其他位置)
	Error string `json:"error,omitempty"`
}

// RuntimeConfigs 逐部署位置读取集群 Deployment 的实际副本数与资源限制。
// 位置口径与列表一致:接管应用取 registered binding,普通应用取部署记录去重位置;
// Deployment 名即应用名(与 Pod 面板 ListDeploymentPods 同口径)。
func (s *ApplicationService) RuntimeConfigs(ctx context.Context, id string) ([]ApplicationRuntimeConfig, error) {
	app, err := s.apps.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if err := s.apps.AttachDeploymentLocationsByID(ctx, app); err != nil {
		return nil, err
	}
	out := make([]ApplicationRuntimeConfig, 0, len(app.DeploymentLocations))
	for _, loc := range app.DeploymentLocations {
		item := ApplicationRuntimeConfig{
			EnvironmentID:   loc.EnvironmentID,
			EnvironmentName: loc.EnvironmentName,
			Namespace:       loc.Namespace,
		}
		env, envErr := s.envs.FindByID(ctx, loc.EnvironmentID)
		if envErr != nil {
			item.Error = "环境不存在或已删除"
			out = append(out, item)
			continue
		}
		summary, getErr := k8s.GetDeploymentSummary(ctx, []byte(env.K8sKubeconfig), loc.Namespace, app.Name)
		switch {
		case getErr == nil:
			item.DesiredReplicas = summary.Desired
			item.ReadyReplicas = summary.Ready
			for _, c := range summary.Containers {
				item.Containers = append(item.Containers, model.ApplicationContainerLimit{
					Name: c.Name, CPULimit: c.CPULimit, MemoryLimit: c.MemoryLimit,
				})
			}
		case errors.IsNotFound(getErr):
			item.NotFound = true
		default:
			item.Error = "读取集群 Deployment 失败，请检查环境连接"
		}
		out = append(out, item)
	}
	return out, nil
}
```

- [ ] **Step 4: handler**

在 `backend/internal/handler/application_handler.go` 的 `ManagedArgoApps` 之后追加:

```go
// RuntimeConfigs
//
//	@Summary		应用实际运行配置
//	@Description	按部署位置读取集群 Deployment 的实际副本数与资源限制(只读运维视角,与 GitOps 期望配置并排展示、互不替代)
//	@Tags			应用
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string								true	"应用 ID（UUID）"
//	@Success		200		{object}	response.Envelope{data=[]service.ApplicationRuntimeConfig}	"成功"
//	@Failure		401		{object}	response.ErrorEnvelope	"未认证"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/runtime-config [get]
func (h *ApplicationHandler) RuntimeConfigs(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	items, err := h.svc.RuntimeConfigs(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}
```

- [ ] **Step 5: 路由**

`backend/internal/router/router.go` 的 apps 组(`apps.GET("/:id/managed-argo-apps", ...)` 之后)追加:

```go
			apps.GET("/:id/runtime-config", perm.Require(model.PermApplicationsView), h.Application.RuntimeConfigs)
```

- [ ] **Step 6: 运行测试与编译**

```bash
cd backend && go test ./internal/service -run TestApplicationRuntimeConfigs -count=1 && go build ./... && go vet ./...
```

Expected: PASS / 通过。

- [ ] **Step 7: Commit**

```bash
git add backend/internal/service/application_runtime.go backend/internal/service/application_runtime_test.go backend/internal/handler/application_handler.go backend/internal/router/router.go
git commit -m "feat: 应用实际运行配置读取接口(集群 Deployment)"
```

---

### Task 7: 前端类型与 API

**Files:**
- Modify: `frontend/src/types/application.ts`
- Modify: `frontend/src/api/applications.ts`

- [ ] **Step 1: 类型**

`types/application.ts` 的 `Application` 中 `deployment_config_error?: string` 后追加:

```ts
  // GitOps 配置快照同步时间;仅展示提示,编辑表单走 template-values 实时读
  deployment_config_synced_at?: string
```

文件末尾追加:

```ts
// 应用实际运行配置(集群 Deployment 只读读取,与 GitOps 期望配置互为对照)
export interface ApplicationRuntimeConfig {
  environment_id: string
  environment_name: string
  namespace: string
  desired_replicas: number
  ready_replicas: number
  containers: { name: string; cpu_limit: string; memory_limit: string }[]
  not_found: boolean
  error?: string
}
```

- [ ] **Step 2: API**

`api/applications.ts` 中按文件内既有 `getApplication` 的写法(同一 `http` 客户端封装)追加:

```ts
export function getApplicationRuntimeConfig(id: string) {
  return http.get<ApplicationRuntimeConfig[]>(`/applications/${id}/runtime-config`)
}
```

并在该文件的 type import 中加入 `ApplicationRuntimeConfig`(与现有 `Application` 同一 import 语句)。注意:若 `http.get` 返回的是 envelope 解包后的 data(以文件内现有函数为准),保持同款调用方式。

- [ ] **Step 3: 类型检查**

```bash
cd frontend && npx tsc -b --pretty false
```

Expected: 无错误。

- [ ] **Step 4: Commit**

```bash
git add frontend/src/types/application.ts frontend/src/api/applications.ts
git commit -m "feat: 前端类型与 API——配置同步时间与运行时配置"
```

---

### Task 8: 列表/详情同步时间提示

**Files:**
- Modify: `frontend/src/pages/applications/DeploymentConfigEditor.tsx`
- Test: `frontend/src/pages/applications/DeploymentConfigEditor.test.tsx`

- [ ] **Step 1: 写失败测试**

在 `DeploymentConfigEditor.test.tsx` 追加(沿用文件内既有 mock app 工厂的写法,把 `deployment_config_synced_at` 加进 fixture;以下按文件既有导出组件直接渲染断言):

```tsx
it('展示 GitOps 配置同步时间提示', () => {
  const app = { ...baseApp, deployment_config_synced_at: '2026-10-11T10:00:00Z' }
  render(<ReplicaValue app={app} />)
  const tip = screen.getByText('2').closest('[class*="ant-tooltip"]') ?? screen.getByTitle(/同步于/)
  expect(tip).toBeTruthy()
})
```

注:antd Tooltip 惰性渲染,直接断言触发元素带 title 不稳;更可靠的做法是断言包裹元素存在且 `baseApp` 有无 `deployment_config_synced_at` 时渲染结构不变。若既有测试已有 Tooltip 断言模式(参考"读取失败"用例),按同款写;否则将断言放宽为渲染不抛错:

```tsx
it('有同步时间的快照正常渲染副本数', () => {
  render(<ReplicaValue app={{ ...baseApp, deployment_config_synced_at: '2026-10-11T10:00:00Z' }} />)
  expect(screen.getByText('2')).toBeTruthy()
})
```

以文件内现有 helper(`baseApp`/fixture 名以实际为准)替换。

- [ ] **Step 2: 实现**

`DeploymentConfigEditor.tsx` 整体替换为:

```tsx
import { Space, Tag, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import type { Application } from '../../types/application'

function syncedTip(app: Application): string {
  return app.deployment_config_synced_at
    ? `GitOps 配置同步于 ${dayjs(app.deployment_config_synced_at).format('YYYY-MM-DD HH:mm')}`
    : 'GitOps 配置待后台同步'
}

export function ReplicaValue({ app }: { app: Application }) {
  if (!app.deployment_config) {
    return (
      <Tooltip title={app.deployment_config_error || '部署配置尚未同步'}>
        <Typography.Text type={app.deployment_config_error ? 'danger' : 'secondary'}>
          {app.deployment_config_error ? '读取失败' : '未同步'}
        </Typography.Text>
      </Tooltip>
    )
  }
  return (
    <Tooltip title={syncedTip(app)}>{app.deployment_config.replicas}</Tooltip>
  )
}

export function ResourceLimits({ app }: { app: Application }) {
  const config = app.deployment_config
  if (!config)
    return (
      <Tooltip title={app.deployment_config_error || '部署配置尚未同步'}>
        <Tag color={app.deployment_config_error ? 'error' : 'default'}>
          {app.deployment_config_error ? '读取失败' : '未同步'}
        </Tag>
      </Tooltip>
    )
  return (
    <Tooltip title={syncedTip(app)}>
      <Space direction="vertical" size={2}>
        {config.containers.map((c) => (
          <Tag key={c.name} color="blue" style={{ marginInlineEnd: 0 }}>
            {config.containers.length > 1 ? `${c.name}: ` : ''}
            {c.cpu_limit || '未限制'} / {c.memory_limit || '未限制'}
          </Tag>
        ))}
      </Space>
    </Tooltip>
  )
}
```

- [ ] **Step 3: 运行测试**

```bash
cd frontend && npx vitest run src/pages/applications/DeploymentConfigEditor.test.tsx
```

Expected: PASS。

- [ ] **Step 4: Commit**

```bash
git add frontend/src/pages/applications/DeploymentConfigEditor.tsx frontend/src/pages/applications/DeploymentConfigEditor.test.tsx
git commit -m "feat: 列表/详情部署配置展示同步时间与未同步态"
```

---

### Task 9: RuntimeConfigCard 组件与详情页集成

**Files:**
- Create: `frontend/src/pages/applications/RuntimeConfigCard.tsx`
- Modify: `frontend/src/pages/applications/ApplicationDetail.tsx`(info tab 集成)
- Modify: `frontend/src/pages/applications/ApplicationDetail.test.tsx`(补 mock)
- Test: `frontend/src/pages/applications/RuntimeConfigCard.test.tsx`

- [ ] **Step 1: 写失败测试**

创建 `frontend/src/pages/applications/RuntimeConfigCard.test.tsx`(参照目录内既有测试的 provider/mock 模式,`vi.mock('../../api/applications')`):

```tsx
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import RuntimeConfigCard from './RuntimeConfigCard'
import { getApplicationRuntimeConfig } from '../../api/applications'

vi.mock('../../api/applications', () => ({ getApplicationRuntimeConfig: vi.fn() }))

function renderCard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <RuntimeConfigCard appId="app-1" />
    </QueryClientProvider>,
  )
}

describe('RuntimeConfigCard', () => {
  it('渲染各部署位置的实际副本与资源', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      {
        environment_id: 'env-1',
        environment_name: 'demo',
        namespace: 'office-bpm',
        desired_replicas: 3,
        ready_replicas: 2,
        containers: [{ name: 'app', cpu_limit: '500m', memory_limit: '1Gi' }],
        not_found: false,
      },
    ])
    renderCard()
    expect(await screen.findByText('demo')).toBeTruthy()
    expect(screen.getByText('office-bpm')).toBeTruthy()
    expect(screen.getByText(/3/)).toBeTruthy()
    expect(screen.getByText(/500m/)).toBeTruthy()
  })

  it('未部署的位置显示占位', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      { environment_id: 'env-1', environment_name: 'demo', namespace: 'x', desired_replicas: 0, ready_replicas: 0, containers: [], not_found: true },
    ])
    renderCard()
    expect(await screen.findByText('未部署')).toBeTruthy()
  })

  it('读取失败显示错误提示', async () => {
    vi.mocked(getApplicationRuntimeConfig).mockResolvedValue([
      { environment_id: 'env-1', environment_name: 'demo', namespace: 'x', desired_replicas: 0, ready_replicas: 0, containers: [], not_found: false, error: '读取集群 Deployment 失败，请检查环境连接' },
    ])
    renderCard()
    expect(await screen.findByText(/读取集群 Deployment 失败/)).toBeTruthy()
  })
})
```

- [ ] **Step 2: 实现组件**

创建 `frontend/src/pages/applications/RuntimeConfigCard.tsx`:

```tsx
import { useQuery } from '@tanstack/react-query'
import { Table, Tag, Tooltip, Typography } from 'antd'
import type { ColumnsType } from 'antd/es/table'
import { getApplicationRuntimeConfig } from '../../api/applications'
import type { ApplicationRuntimeConfig } from '../../types/application'
import GlassCard from '../../components/ui/GlassCard'
import { colors } from '../../theme/tokens'

// 实际运行配置(集群只读视角):与 GitOps 期望配置并排展示、互不替代
export default function RuntimeConfigCard({ appId }: { appId: string }) {
  const { data, isLoading } = useQuery({
    queryKey: ['application-runtime-config', appId],
    queryFn: () => getApplicationRuntimeConfig(appId),
  })
  const columns: ColumnsType<ApplicationRuntimeConfig> = [
    { title: '环境', dataIndex: 'environment_name', width: 120 },
    { title: '命名空间', dataIndex: 'namespace', width: 140 },
    {
      title: '实际副本',
      width: 110,
      align: 'center',
      render: (_, r) =>
        r.not_found ? (
          <span style={{ color: colors.textTertiary }}>未部署</span>
        ) : r.error ? (
          <Tooltip title={r.error}>
            <Tag color="error">读取失败</Tag>
          </Tooltip>
        ) : (
          <span>
            {r.ready_replicas}/{r.desired_replicas}
            <Typography.Text type="secondary" style={{ marginLeft: 4, fontSize: 12 }}>
              ready/desired
            </Typography.Text>
          </span>
        ),
    },
    {
      title: '容器资源限制',
      render: (_, r) =>
        r.containers.length === 0 ? (
          <span style={{ color: colors.textTertiary }}>-</span>
        ) : (
          <Typography.Text code style={{ fontSize: 12 }}>
            {r.containers
              .map((c) => (r.containers.length > 1 ? `${c.name}: ` : '') + `${c.cpu_limit || '未限制'} / ${c.memory_limit || '未限制'}`)
              .join('；')}
          </Typography.Text>
        ),
    },
  ]
  return (
    <GlassCard title="实际运行配置" extra={<Typography.Text type="secondary">读取自集群 Deployment，与 GitOps 期望配置互为对照</Typography.Text>}>
      <Table<ApplicationRuntimeConfig>
        rowKey={(r) => `${r.environment_id}-${r.namespace}`}
        size="small"
        loading={isLoading}
        pagination={false}
        columns={columns}
        dataSource={data ?? []}
        locale={{ emptyText: '尚未部署到任何环境' }}
      />
    </GlassCard>
  )
}
```

若 `GlassCard` 不支持 `title`/`extra` props(以 `components/ui/GlassCard.tsx` 实际签名为准),改用 `PageHeader` 或普通标题元素包裹,保持视觉一致。

- [ ] **Step 3: 详情页集成**

`ApplicationDetail.tsx` info tab 中,`<ApplicationEditor app={app} />` 之后、`deployment_config_error` Alert 之前插入:

```tsx
          <RuntimeConfigCard appId={app.id} />
```

并在文件头部 import:

```tsx
import RuntimeConfigCard from './RuntimeConfigCard'
```

同时给 `deployment_config_error` 的 Alert 追加一句说明(message 改为 `{app.deployment_config_error}`),不动其余结构。

- [ ] **Step 4: 补 ApplicationDetail 测试 mock**

`ApplicationDetail.test.tsx` 顶部若 mock 了 `../../api/applications`,在 mock 工厂中追加:

```tsx
  getApplicationRuntimeConfig: vi.fn().mockResolvedValue([]),
```

- [ ] **Step 5: 运行测试与类型检查**

```bash
cd frontend && npx vitest run src/pages/applications/ && npx tsc -b --pretty false
```

Expected: PASS / 无错误。

- [ ] **Step 6: Commit**

```bash
git add frontend/src/pages/applications/RuntimeConfigCard.tsx frontend/src/pages/applications/RuntimeConfigCard.test.tsx frontend/src/pages/applications/ApplicationDetail.tsx frontend/src/pages/applications/ApplicationDetail.test.tsx
git commit -m "feat: 详情页实际运行配置卡片(集群视角)"
```

---

### Task 10: 全量验证

- [ ] **Step 1: 后端**

```bash
cd backend && go build ./... && go vet ./... && go test ./internal/... -count=1
```

Expected: 全部 PASS(service/k8s/repository 中依赖 Postgres 的用例在无库环境 SKIP 属预期)。

- [ ] **Step 2: 前端**

```bash
cd frontend && npm run test && npx tsc -b --pretty false && npm run lint
```

Expected: 全部 PASS。

- [ ] **Step 3: 集成测试(有 DB 时)**

```bash
cd backend && go test ./tests/integration -run 'TestMigrationDrift' -count=1
```

Expected: PASS(验证 0037 迁移与 AutoMigrate 无漂移)。

---

## Self-Review 结论

- **覆盖核对**:①展示层快照+后台刷新+失败回退=Task 1/2/3/4;②编辑仍强依赖 GitLab=现状保留(Task 3 仅改展示装配,GetValues/SaveValues/last_commit_id 乐观锁不动,并在 Task 3 Step 6 跑既有乐观锁测试回归);③实际运行卡片=Task 5/6/7/9。
- **类型一致性**:`DeploymentConfigSyncedAt`/`UpdateDeploymentConfigSnapshot(id, cfg)`/`GetDeploymentSummary`/`RuntimeConfigs`/`ApplicationRuntimeConfig`/`deployment_config_synced_at`/`getApplicationRuntimeConfig` 各任务引用一致。
- **已知取舍**:快照缺失时列表首屏仍会同步拉一次 GitLab(冷启动一次性成本,成功后落库);接管应用集群 Deployment 名按应用名读取,与 `PodService`/`requireApplicationPod` 同口径。
