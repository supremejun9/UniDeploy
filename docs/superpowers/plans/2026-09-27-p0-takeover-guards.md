# P0 接管防护实施计划(部署链路拦截 + 平台占用前置校验 + 删除分级)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 堵住接管应用在部署/回滚/同步/审批执行四条平台通道的越权路径,把"同名应用重复接管"从登记期 Conflict 前置到扫描/预览/执行期拦截,并给回滚后的应用一个官方删除出口。

**Architecture:** 后端以 `deployment_service` 内共享 helper 统一拒绝语义;接管扫描复用现有 scan 流程,在 service 层用平台 applications 表标注 `platform_managed`(纯函数可测);`ApplicationService.Delete` 按绑定状态分级。前端只做与后端一致的显隐与文案。

**Tech Stack:** Go 1.25 + gin + GORM(Postgres)、React 18 + antd + vitest/testing-library。

**测试基建说明(执行者必读):**
- service/repository 层单测依赖 Postgres:`TEST_DB_URL="host=localhost port=15432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"`(临时容器 `docker run -d --rm --name unideploy-test-pg -e POSTGRES_USER=unideploy -e POSTGRES_PASSWORD=unideploy -e POSTGRES_DB=test_db -p 15432:5432 postgres:15`,跑完 `docker stop unideploy-test-pg`)。库不可达时测试自动 SKIP,不算通过依据;本计划所有后端测试必须在容器可用时真实跑过。
- 前端测试:`npx vitest run <file>`;类型:`npx tsc -b --noEmit`;全量测试偶发并发超时抖动(DeploymentHistory),失败时单独重跑该文件确认。
- 提交风格:`feat:/fix:/test:` 前缀 + 中文描述。

---

### Task 1: 后端拦截接管应用的回滚/同步/审批执行

**Files:**
- Modify: `backend/internal/service/deployment_service.go`
- Test: `backend/internal/service/deployment_service_test.go`(追加)

- [ ] **Step 1: 确认 CanTransition(pending→running) 可达**

Run: `grep -n "CanTransition" backend/internal/model/deployment_status.go`
Expected: 转移表包含 `pending → running`(测试将用 pending 状态记录触发同步入口;若表无此边,改用 `approved` 状态并在测试中同时创建审批单)。

- [ ] **Step 2: 写失败测试(三个入口的接管拒绝)**

在 `backend/internal/service/deployment_service_test.go` 末尾追加:

```go
// takeover 化 seedDeploymentFixture 建出的应用:写入 registered 绑定
func markAppTakeover(t *testing.T, db *gorm.DB, appID string, envID string) {
	t.Helper()
	var app model.Application
	if err := db.First(&app, "id = ?", appID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	binding := model.TakeoverBinding{Status: "registered", EnvironmentID: envID, Namespace: "ns-ut", ArgoCDApplication: app.Name + "-env-ut"}
	if err := db.Model(&app).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatalf("写入接管绑定失败: %v", err)
	}
}

func TestRollbackRejectsTakeoverApplication(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-takeover", "", nil)
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.RollbackDeployment(context.Background(), record.ID,
		RollbackInput{Reason: "ut"}, middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("接管应用回滚应被拒绝(409),实际: %v", err)
	}
}

func TestSyncRejectsTakeoverApplication(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-takeover", "", nil)
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.SyncDeployment(context.Background(), record.ID,
		middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("接管应用同步应被拒绝(409),实际: %v", err)
	}
}

func TestExecuteApprovedRejectsTakeoverApplication(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusApproved, "ut-takeover", "", model.StringList{"ut-approver"})
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.ExecuteApprovedDeployment(context.Background(), record.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("接管应用审批执行应被拒绝(409),实际: %v", err)
	}
	var after model.DeploymentRecord
	if err := db.First(&after, "id = ?", record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.DeploymentStatusFailed {
		t.Fatalf("拒绝后记录应收敛为 failed,实际: %s", after.Status)
	}
}
```

- [ ] **Step 3: 运行测试确认失败**

Run: `cd backend && TEST_DB_URL="host=localhost port=15432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC" go test ./internal/service/ -run 'TestRollbackRejectsTakeoverApplication|TestSyncRejectsTakeoverApplication|TestExecuteApprovedRejectsTakeoverApplication' -count=1 -v`
Expected: 3 个测试 FAIL(当前无拦截,回滚/同步会走到 ArgoCD 调用或因 nil 依赖报错;审批执行返回成功)。

- [ ] **Step 4: 实现拦截**

`backend/internal/service/deployment_service.go`:

1. 在 `CreateDeployment` 的接管检查(约 201-203 行)之后新增包级 helper:

```go
// rejectTakeoverTarget 接管应用的发布生命周期由 GitOps 管理，平台侧部署/回滚/同步
// 会覆盖接管来的 ArgoCD Application 配置（镜像 patch 等），一律拒绝
func rejectTakeoverTarget(app *model.Application) error {
	if app != nil && app.Takeover != nil {
		return errx.Conflict("接管应用由 GitOps 管理，不支持平台侧部署/回滚/同步")
	}
	return nil
}
```

2. `RollbackDeployment`:在 app 加载块(约 407-413 行,`app, err := s.apps.FindByID(ctx, target.ApplicationID)` 之后)插入:

```go
	if err := rejectTakeoverTarget(app); err != nil {
		return nil, err
	}
```

3. `SyncDeployment`:在 CanTransition 检查(约 336-338 行)之后、env 加载之前插入:

```go
	app, err := s.apps.FindByID(ctx, record.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在，无法同步")
		}
		return nil, err
	}
	if err := rejectTakeoverTarget(app); err != nil {
		return nil, err
	}
```

4. `ExecuteApprovedDeployment`:在 app 加载块(约 731-735 行)之后插入(与「环境已删除」分支同构:审批记录收敛 failed):

```go
	if err := rejectTakeoverTarget(app); err != nil {
		s.failApprovalExecution(ctx, record.ID, err.Error())
		return nil, err
	}
```

- [ ] **Step 5: 运行测试确认通过**

Run: 同 Step 3。
Expected: 3 个测试 PASS。再跑全量 service 包确认无回归:`go test ./internal/service/ -count=1`(存量 approval/deployment 夹具冲突用例与本改动无关,基线为 6 个固定失败,见评审记录;只要不新增失败即可)。

- [ ] **Step 6: 提交**

```bash
git add backend/internal/service/deployment_service.go backend/internal/service/deployment_service_test.go
git commit -m "fix: 拦截接管应用的回滚/同步/审批执行,防止平台操作覆盖 GitOps 配置"
```

---

### Task 2: 前端部署历史回滚按钮对接管应用禁用

**Files:**
- Modify: `frontend/src/types/deployment.ts:53`
- Modify: `frontend/src/pages/DeploymentHistory.tsx:214-235`
- Test: `frontend/src/pages/DeploymentHistory.test.tsx`(追加)

- [ ] **Step 1: 写失败测试**

在 `frontend/src/pages/DeploymentHistory.test.tsx` 顶部 import 行补 `fireEvent`(`import { render, screen, fireEvent } from '@testing-library/react'`),并在现有 describe 内追加用例(复用文件既有的 `makeSuccessRecord` 夹具与 `listDeployments` mock):

```tsx
  it('接管应用的回滚按钮禁用并提示 GitOps 管理', async () => {
    useAuthStore.getState().setAuth(developer)
    useAuthStore.getState().setPermissions(['deployments:view', 'deployments:rollback'])
    const record: DeploymentRecord = {
      ...makeSuccessRecord(),
      application: { id: 'app-1', name: 'order-service', takeover: { status: 'registered' } },
    }
    vi.mocked(listDeployments).mockResolvedValue({ items: [record], total: 1 } as never)
    renderPage()
    const btn = await screen.findByRole('button', { name: /回滚到此版本/ })
    expect(btn).toBeDisabled()
    // DisabledWithReason 用 antd Tooltip 承载原因,悬停后渲染到 DOM
    fireEvent.mouseEnter(btn.closest('span')!)
    expect(await screen.findByText(/GitOps 管理/)).toBeInTheDocument()
  })
```

- [ ] **Step 2: 运行确认失败**

Run: `cd frontend && npx vitest run src/pages/DeploymentHistory.test.tsx`
Expected: 新用例 FAIL(按钮当前可点)。

- [ ] **Step 3: 实现**

`frontend/src/types/deployment.ts:53` 的 `application` 字段扩展:

```ts
  application?: { id: string; name: string; takeover?: { status?: string } | null } | null
```

`frontend/src/pages/DeploymentHistory.tsx` 操作列(214 行 `render` 内,`if (!canRollback)` 判断之前)插入:

```tsx
        if (r.application?.takeover) {
          return (
            <DisabledWithReason reason="接管应用由 GitOps 管理，不支持平台回滚">
              <Button size="small" icon={<RollbackOutlined />} disabled>
                回滚到此版本
              </Button>
            </DisabledWithReason>
          )
        }
```

- [ ] **Step 4: 运行测试确认通过**

Run: `cd frontend && npx vitest run src/pages/DeploymentHistory.test.tsx`
Expected: 全部 PASS(含既有 2 个用例)。

- [ ] **Step 5: 提交**

```bash
git add frontend/src/types/deployment.ts frontend/src/pages/DeploymentHistory.tsx frontend/src/pages/DeploymentHistory.test.tsx
git commit -m "fix: 部署历史对接管应用禁用回滚按钮并提示 GitOps 管理"
```

---

### Task 3: 后端扫描标注平台占用 + 预览/执行前置校验

**Files:**
- Modify: `backend/internal/takeover/scan.go:32-42`(ScannedDeployment 加字段)
- Modify: `backend/internal/repository/application_repository.go`(新查询)
- Modify: `backend/internal/service/takeover_service.go`(struct/setter/Scan/Execute/Preview/纯函数)
- Modify: `backend/cmd/server/main.go:317`(装配 setter)
- Modify: `backend/tests/integration/application_test.go:210`(装配 setter)
- Test: `backend/internal/service/takeover_targets_test.go`(追加纯函数用例)

- [ ] **Step 1: ScannedDeployment 加字段**

`backend/internal/takeover/scan.go` 的 `ScannedDeployment`(32-42 行)末尾追加:

```go
	// PlatformManaged 已被本平台接管并登记应用（应用名被占用，禁止重复接管）
	PlatformManaged bool `json:"platform_managed"`
	// PlatformManagedEnv 占用应用名的接管绑定所在环境名（未注册/环境缺失时为空）
	PlatformManagedEnv string `json:"platform_managed_env,omitempty"`
```

- [ ] **Step 2: repository 新查询(写失败测试)**

在 `backend/internal/repository/application_repository_test.go` 的 `TestApplicationListDeploymentLocations` 内追加子测试(复用该测试已建夹具;`migrateLocationTables` 已保证表存在):

```go
	t.Run("FindActiveByNames 命中未软删同名应用", func(t *testing.T) {
		apps, err := r.FindActiveByNames(ctx, []string{normalApp.Name, boundApp.Name, "no-such-app"})
		if err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if len(apps) != 2 {
			t.Fatalf("应命中 2 个应用,实际 %d", len(apps))
		}
	})
```

Run: 同文件顶部说明的 TEST_DB_URL 方式运行 `go test ./internal/repository/ -run TestApplicationListDeploymentLocations -count=1 -v`
Expected: 新子测试编译失败(`r.FindActiveByNames undefined`)。

- [ ] **Step 3: 实现 FindActiveByNames**

`backend/internal/repository/application_repository.go` 的 `ListAllApplications`(文件末尾)之前追加:

```go
// FindActiveByNames 按名称批量取未软删应用（接管扫描的平台占用校验用）
func (r *ApplicationRepository) FindActiveByNames(ctx context.Context, names []string) ([]model.Application, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var apps []model.Application
	if err := r.db.WithContext(ctx).Where("name IN ?", names).Find(&apps).Error; err != nil {
		return nil, err
	}
	return apps, nil
}
```

Run: 同 Step 2。
Expected: PASS(4+1 个子测试)。

- [ ] **Step 4: 写标注/校验纯函数的失败测试**

`backend/internal/service/takeover_targets_test.go` 末尾追加(该文件已有 `takeover.ScannedDeployment` 夹具风格):

```go
func TestAnnotateAndRejectPlatformManaged(t *testing.T) {
	items := []takeover.ScannedDeployment{
		{Name: "office", Namespace: "ns-b"},
		{Name: "rolled", Namespace: "ns-b"},
		{Name: "fresh", Namespace: "ns-a"},
	}
	apps := []model.Application{
		{Name: "office", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: "env-1", Namespace: "ns-b"}},
		{Name: "rolled", Takeover: &model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-1"}},
	}
	envNames := map[string]string{"env-1": "prod"}
	annotatePlatformManaged(items, apps, envNames)

	if !items[0].PlatformManaged || items[0].PlatformManagedEnv != "prod" {
		t.Fatalf("office 应标注平台占用(环境 prod): %+v", items[0])
	}
	if !items[1].PlatformManaged || items[1].PlatformManagedEnv != "" {
		t.Fatalf("rolled 应标注占用且无环境名: %+v", items[1])
	}
	if items[2].PlatformManaged {
		t.Fatalf("fresh 未被占用: %+v", items[2])
	}

	if err := rejectPlatformManaged(items); err == nil {
		t.Fatal("存在占用项时应返回错误")
	}
	free := []takeover.ScannedDeployment{{Name: "fresh", Namespace: "ns-a"}}
	if err := rejectPlatformManaged(free); err != nil {
		t.Fatalf("无占用项不应报错: %v", err)
	}
}
```

Run: `cd backend && go test ./internal/service/ -run TestAnnotateAndRejectPlatformManaged -count=1 -v`(无需 DB)
Expected: 编译失败(函数未定义)。

- [ ] **Step 5: 实现 service 标注与校验**

`backend/internal/service/takeover_service.go`:

1. struct(28-39 行)加字段,构造函数不动,新增 setter:

```go
	// apps 平台应用表（接管占用校验；未装配时跳过标注，仅测试场景）
	apps *repository.ApplicationRepository
```

```go
// SetApplicationRepository 装配平台应用表（接管占用校验依赖）
func (s *TakeoverService) SetApplicationRepository(r *repository.ApplicationRepository) { s.apps = r }
```

2. 在 `Scan`(167-177 行)的 `result` 组装之后、`return` 之前插入:

```go
	if s.apps != nil && len(result) > 0 {
		names := make([]string, 0, len(result))
		for _, d := range result {
			names = append(names, d.Name)
		}
		if apps, err := s.apps.FindActiveByNames(ctx, names); err == nil && len(apps) > 0 {
			annotatePlatformManaged(result, apps, s.envNamesFor(ctx, apps))
		} else if err != nil {
			logger.L.Warn("接管占用标注查询失败，按未占用处理", zap.Error(err))
		}
	}
```

3. 在 `Execute`(234-240 行同批次同名检查)之后插入:

```go
	if err := s.rejectPlatformOccupied(ctx, selected); err != nil {
		return nil, err
	}
```

4. 在 `Preview`(652-655 行 resolve 之后)插入同样的:

```go
	if err := s.rejectPlatformOccupied(ctx, selected); err != nil {
		return nil, err
	}
```

5. 文件末尾追加三个函数:

```go
// annotatePlatformManaged 用平台应用记录标注扫描结果：存在同名未软删应用即视为占用
// （应用名全局唯一，登记阶段必然 Conflict；提前标注可避免无效接管产生 GitOps 残留）
func annotatePlatformManaged(items []takeover.ScannedDeployment, apps []model.Application, envNames map[string]string) {
	byName := make(map[string]model.Application, len(apps))
	for _, a := range apps {
		byName[a.Name] = a
	}
	for i := range items {
		app, ok := byName[items[i].Name]
		if !ok {
			continue
		}
		items[i].PlatformManaged = true
		if app.Takeover != nil && app.Takeover.Status == "registered" {
			items[i].PlatformManagedEnv = envNames[app.Takeover.EnvironmentID]
		}
	}
}

// rejectPlatformManaged 预览/执行前置校验：任一选中项被平台占用即整体拒绝
func rejectPlatformManaged(items []takeover.ScannedDeployment) error {
	for _, d := range items {
		if !d.PlatformManaged {
			continue
		}
		if d.PlatformManagedEnv != "" {
			return errx.Conflict(fmt.Sprintf("%s 已被本平台接管（环境 %s），不能重复接管", d.Name, d.PlatformManagedEnv))
		}
		return errx.Conflict(fmt.Sprintf("%s 存在历史接管记录（已回滚），请先在应用管理删除该应用后重试", d.Name))
	}
	return nil
}

// rejectPlatformOccupied 执行/预览前按选中项查询平台占用
func (s *TakeoverService) rejectPlatformOccupied(ctx context.Context, selected []takeover.DiscoveredDeployment) error {
	if s.apps == nil || len(selected) == 0 {
		return nil
	}
	names := make([]string, 0, len(selected))
	for _, d := range selected {
		names = append(names, d.Info.Name)
	}
	apps, err := s.apps.FindActiveByNames(ctx, names)
	if err != nil {
		return err
	}
	infos := make([]takeover.ScannedDeployment, 0, len(selected))
	for _, d := range selected {
		infos = append(infos, d.Info)
	}
	annotatePlatformManaged(infos, apps, s.envNamesFor(ctx, apps))
	return rejectPlatformManaged(infos)
}

// envNamesFor 批量解析接管绑定所在环境名（软删环境降级为「环境未知」）
func (s *TakeoverService) envNamesFor(ctx context.Context, apps []model.Application) map[string]string {
	out := map[string]string{}
	for _, a := range apps {
		if a.Takeover == nil || a.Takeover.Status != "registered" || a.Takeover.EnvironmentID == "" {
			continue
		}
		if _, ok := out[a.Takeover.EnvironmentID]; ok {
			continue
		}
		env, err := s.envRepo.FindByID(ctx, a.Takeover.EnvironmentID)
		if err != nil {
			out[a.Takeover.EnvironmentID] = "环境未知"
			continue
		}
		out[a.Takeover.EnvironmentID] = env.Name
	}
	return out
}
```

6. `backend/cmd/server/main.go:317` 构造之后追加一行:

```go
	takeoverSvc.SetApplicationRepository(appRepo)
```

7. `backend/tests/integration/application_test.go:210` 构造之后追加同样一行(该文件 appRepo 已存在)。

- [ ] **Step 6: 运行测试确认通过**

Run: `cd backend && go build ./... && go test ./internal/service/ -run 'TestAnnotateAndRejectPlatformManaged|TestTakeoverTargets' -count=1 -v && TEST_DB_URL="host=localhost port=15432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC" go test ./internal/repository/ -run TestApplicationListDeploymentLocations -count=1`
Expected: 全部 PASS,编译通过。

- [ ] **Step 7: 提交**

```bash
git add backend/internal/takeover/scan.go backend/internal/repository/application_repository.go backend/internal/service/takeover_service.go backend/internal/service/takeover_targets_test.go backend/internal/repository/application_repository_test.go backend/cmd/server/main.go backend/tests/integration/application_test.go
git commit -m "feat: 接管扫描标注平台占用并在预览/执行前置拒绝重复接管"
```

---

### Task 4: 前端扫描列表展示"本平台接管"并禁止选择

**Files:**
- Modify: `frontend/src/types/takeover.ts:4-17`
- Modify: `frontend/src/pages/takeover/workbench.ts`(resourceStatus/readPreferences)
- Modify: `frontend/src/pages/takeover/TakeoverPage.tsx`(isSelectable/blockReason/状态列/筛选选项)
- Test: `frontend/src/pages/takeover/TakeoverPage.test.tsx`(追加)

- [ ] **Step 1: 写失败测试**

`frontend/src/types/takeover.ts` 先行:本任务把 `platform_managed` / `platform_managed_env` 定义为**可选字段**(避免既有夹具类型报错;后端总是返回,前端按 truthy 判断):

```ts
  /** 已被本平台接管并登记（应用名被占用） */
  platform_managed?: boolean
  /** 占用应用名的接管绑定所在环境名 */
  platform_managed_env?: string
```

`frontend/src/pages/takeover/TakeoverPage.test.tsx` 在现有 describe 内追加用例(该文件有 `renderPage` 函数与 `scanTakeoverDeployments` mock):

```tsx
  const platformRow: ScannedDeployment = {
    name: 'platform-app',
    namespace: 'kr-local',
    image: 'harbor.example.com/dist/p:1.0',
    replicas: 1,
    status: 'running',
    already_managed: false,
    owner_referenced: false,
    matched_template: 'generic',
    confidence: 0.7,
    platform_managed: true,
    platform_managed_env: 'prod',
  }

  it('平台已接管的应用显示占用标签且不可选择', async () => {
    vi.mocked(scanTakeoverDeployments).mockResolvedValue({ env_id: 'env-1', deployments: [platformRow] })
    renderPage()
    expect(await screen.findByText('本平台接管')).toBeInTheDocument()
    const row = screen.getByText('platform-app').closest('tr')
    expect(row?.querySelector('input[type=checkbox]')).toBeDisabled()
  })
```

- [ ] **Step 2: 运行确认失败**

Run: `cd frontend && npx vitest run src/pages/takeover/TakeoverPage.test.tsx`
Expected: 新用例 FAIL(「本平台接管」文案不出现)。

- [ ] **Step 3: 实现**

`frontend/src/types/takeover.ts` 的 `ScannedDeployment` 追加(见 Step 1 的可选字段定义)。

`frontend/src/pages/takeover/workbench.ts`:

```ts
export const resourceStatus = (d: ScannedDeployment) =>
  d.platform_managed
    ? 'platform'
    : d.already_managed
      ? 'managed'
      : d.owner_referenced
        ? 'owned'
        : !d.matched_template
          ? 'unmatched'
          : 'ready'
```

`readPreferences` 中 status 白名单 `['', 'ready', 'managed', 'owned', 'unmatched']` 改为 `['', 'ready', 'managed', 'owned', 'unmatched', 'platform']`。

`frontend/src/pages/takeover/TakeoverPage.tsx`:

1. `isSelectable`(38-40 行)首位追加:

```ts
function isSelectable(d: ScannedDeployment): boolean {
  if (d.platform_managed) return false
  return !d.already_managed && !d.owner_referenced && d.matched_template !== ''
}
```

2. `blockReason`(43-48 行)首位追加:

```ts
function blockReason(d: ScannedDeployment): string {
  if (d.platform_managed)
    return d.platform_managed_env
      ? `已被本平台接管（环境 ${d.platform_managed_env}），不能重复接管`
      : '存在历史接管记录，请先在应用管理删除后重试'
  if (d.already_managed) return '已有管理标记或匹配到 ArgoCD 应用，需核对管理归属'
  if (d.owner_referenced) return '被其它资源（ownerReferences）管理'
  if (d.matched_template === '') return '未匹配到通用模板，无法反推接管'
  return ''
}
```

3. 状态列 render(211-217 行)首位追加:

```tsx
        if (record.platform_managed)
          return (
            <Tooltip title={blockReason(record)}>
              <Tag color="gold">本平台接管</Tag>
            </Tooltip>
          )
```

4. 状态筛选 options(约 349-354 行)追加一项 `{ value: 'platform', label: '本平台接管' }`。

- [ ] **Step 4: 运行测试确认通过**

Run: `cd frontend && npx vitest run src/pages/takeover/TakeoverPage.test.tsx && npx tsc -b --noEmit`
Expected: 测试 PASS、类型无错误(可选字段方案下既有夹具无需改动)。

- [ ] **Step 5: 提交**

```bash
git add frontend/src/types/takeover.ts frontend/src/pages/takeover/workbench.ts frontend/src/pages/takeover/TakeoverPage.tsx frontend/src/pages/takeover/TakeoverPage.test.tsx
git commit -m "feat: 接管扫描列表标注本平台已接管应用并禁止重复选择"
```

---

### Task 5: 应用删除分级(registered 禁止 / rolled_back 放行)

**Files:**
- Modify: `backend/internal/service/application_service.go:345-359`
- Test: `backend/internal/service/application_service_test.go`(追加)

- [ ] **Step 1: 写失败测试**

`backend/internal/service/application_service_test.go` 末尾追加:

```go
func TestDeleteApplicationTakeoverGuards(t *testing.T) {
	db := testServiceDB(t)
	migrate := func() {
		if err := db.AutoMigrate(&model.Application{}, &model.ApplicationMember{}); err != nil {
			t.Fatalf("迁移失败: %v", err)
		}
	}
	migrate()
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, nil, nil, repository.NewApplicationMemberRepository(db), nil)
	ctx := context.Background()

	app, err := svc.Create(ctx, CreateApplicationInput{Name: "ut-tk-del", GitRepo: "https://git.example.com/t/del.git"}, "ut", "00000000-0000-0000-0000-00000000d009")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })

	binding := model.TakeoverBinding{Status: "registered", EnvironmentID: "env-x", Namespace: "ns", ArgoCDApplication: "ut-tk-del-zh"}
	if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, app.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("registered 接管应用应拒绝删除,实际: %v", err)
	}

	rolled := model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-x", Namespace: "ns", ArgoCDApplication: "ut-tk-del-zh"}
	if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: &rolled}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, app.ID); err != nil {
		t.Fatalf("rolled_back 应用应允许删除释放应用名: %v", err)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-tk-del", ""); exists {
		t.Fatal("删除后应用名应已释放")
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `cd backend && TEST_DB_URL="host=localhost port=15432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC" go test ./internal/service/ -run TestDeleteApplicationTakeoverGuards -count=1 -v`
Expected: FAIL(当前 registered 也能删,第一个断言不通过)。

- [ ] **Step 3: 实现分级拦截**

`backend/internal/service/application_service.go` 的 `Delete`(345 行起),在 `FindByID` 成功后、`s.apps.Delete` 之前插入:

```go
	if app.Takeover != nil {
		// registered：GitOps 资源(ArgoCD Application + 模板仓文件)仍然在管，
		// 直接删除会留下无主资源；正规退出路径是接管任务整批回滚
		if app.Takeover.Status == "registered" {
			return nil, errx.Conflict("接管应用由 GitOps 管理，请先通过接管任务整批回滚后再删除")
		}
		// rolled_back：ArgoCD 与模板仓文件已清理，删除记录以释放应用名（允许重新接管）
	}
```

- [ ] **Step 4: 运行测试确认通过**

Run: 同 Step 2。
Expected: PASS。再跑 `go test ./internal/service/ -count=1` 确认无新增失败(基线 6 个存量夹具冲突)。

- [ ] **Step 5: 提交**

```bash
git add backend/internal/service/application_service.go backend/internal/service/application_service_test.go
git commit -m "feat: 应用删除分级——registered 接管应用禁止删除,rolled_back 放行释放应用名"
```

---

### Task 6: 全量回归与手工验证

- [ ] **Step 1: 后端全量**

```bash
cd backend && go build ./... && go vet ./... && TEST_DB_URL="host=localhost port=15432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC" go test ./internal/... -count=1
```
Expected: 编译通过、vet 干净、除既有 6 个存量夹具冲突外无失败。

- [ ] **Step 2: 前端全量**

```bash
cd frontend && npx tsc -b --noEmit && npx vitest run
```
Expected: 类型无错;测试失败仅允许 DeploymentHistory 并发抖动(单独重跑通过即可)。

- [ ] **Step 3: 手工验证清单(本地 compose 环境)**

1. 对接管应用(应用列表有「接管应用」Tag)调 `POST /api/v1/deployments/{历史success记录id}/rollback` → 409「接管应用由 GitOps 管理…」。
2. 同一应用调 `POST /api/v1/deployments/{id}/sync` → 409。
3. 让接管应用走一次审批(历史遗留 pending_approval)并批准 → 审批单收敛 failed,描述含拒绝原因。
4. dev 环境接管 `office` 后,prod 环境扫描列表中 `office` 显示「本平台接管」、复选框禁用、原因提示环境名。
5. 直接调 execute/preview API 携带 `office` → 409「已被本平台接管(环境 dev)」。
6. 应用管理删除 registered 接管应用 → 409 提示先回滚;整批回滚后再次删除 → 成功;随后 prod 扫描中 `office` 显示「存在历史接管记录…」(删除后)或可重新接管。
7. 部署历史页接管应用的「回滚到此版本」按钮禁用且有提示。

- [ ] **Step 4: 汇总提交(如手工验证发现修复遗漏,补丁单独提交)**

```bash
git add -A && git commit -m "fix: P0 手工验证问题修补"
```
