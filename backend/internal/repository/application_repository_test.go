package repository

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/database"
)

var (
	repoTestOnce sync.Once
	repoTestConn *gorm.DB
	repoTestErr  error
)

func repoTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	repoTestOnce.Do(func() {
		if err := crypto.Init("01234567890123456789012345678901"); err != nil {
			repoTestErr = err
			return
		}
		db, err := testdb.Open("ut_repository", database.AutoMigrate)
		if err != nil {
			repoTestErr = err
			return
		}
		repoTestConn = db
	})
	if repoTestErr != nil {
		if testdb.IsMigrateError(repoTestErr) {
			t.Fatalf("初始化测试表结构失败: %v", repoTestErr)
		}
		t.Skipf("Postgres 测试库不可用，跳过（TEST_DB_URL）: %v", repoTestErr)
	}
	return repoTestConn
}

// migrateLocationTables 建齐部署位置测试所需表（幂等，与 service 层测试同模式）
func migrateLocationTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.ApplicationMember{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
}

// seedLocationFixture 应用+环境+部署记录/环境绑定夹具（v2.0 统一写入 application_gitops_bindings）
func seedLocationFixture(
	t *testing.T,
	db *gorm.DB,
	name string,
	envName string,
	withDeployment bool,
	binding *model.TakeoverBinding,
) (*model.Application, *model.Environment) {
	t.Helper()
	app := &model.Application{Name: name, GitRepo: "https://git.example.com/team/" + name, CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:          envName,
		K8sClusterURL: "https://k8s-ut.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     "https://argo-ut.example.com",
		ArgoCDToken:   "fake-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	if withDeployment {
		record := &model.DeploymentRecord{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			ImageTag:      "v0.0.1",
			Status:        model.DeploymentStatusSuccess,
			Operator:      "ut",
		}
		if err := db.Create(record).Error; err != nil {
			t.Fatalf("创建部署记录失败: %v", err)
		}
	}
	if binding != nil && binding.Status == model.TakeoverBindingStatusRegistered {
		row := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     env.ID,
			Namespace:         binding.Namespace,
			KustomizePath:     "envs/" + env.Name + "/" + app.Name,
			WorkloadKind:      model.WorkloadKindDeployment,
			WorkloadName:      app.Name,
			TargetContainer:   app.Name,
			Origin:            model.GitOpsOriginImported,
			ArgoCDApplication: binding.ArgoCDApplication,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("写入环境绑定失败: %v", err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})
	return app, env
}

func TestApplicationListDeploymentLocations(t *testing.T) {
	db := repoTestDB(t)
	migrateLocationTables(t, db)
	ctx := context.Background()
	r := NewApplicationRepository(db)

	normalApp, normalEnv := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-app-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-env-a-%d", time.Now().UnixNano()), true, nil)
	boundApp, boundEnv := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-bnd-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-env-b-%d", time.Now().UnixNano()), false, &model.TakeoverBinding{
		Status: "registered", EnvironmentID: "", Namespace: "ns-bound", ArgoCDApplication: "ut-loc-bnd-zh",
	})
	rolledApp, _ := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-rlb-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-env-c-%d", time.Now().UnixNano()), false, &model.TakeoverBinding{
		Status: "rolled_back", EnvironmentID: "", Namespace: "ns-rolled",
	})

	findByName := func(items []model.Application, name string) *model.Application {
		for i := range items {
			if items[i].Name == name {
				return &items[i]
			}
		}
		return nil
	}

	t.Run("列表装配部署位置", func(t *testing.T) {
		// 标记普通环境为生产：位置行须携带 is_production，列表页据此渲染生产红标签
		if err := db.Model(normalEnv).Update("is_production", true).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Model(normalEnv).Update("is_production", false) })
		res, err := r.List(ctx, ApplicationListFilter{Query: "ut-loc-", Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		normal := findByName(res.Items, normalApp.Name)
		if normal == nil || len(normal.DeploymentLocations) != 1 {
			t.Fatalf("普通应用应装配 1 个部署位置: %+v", normal)
		}
		if loc := normal.DeploymentLocations[0]; loc.EnvironmentID != normalEnv.ID || loc.EnvironmentName != normalEnv.Name || loc.Namespace != normalApp.Name || !loc.IsProduction {
			t.Fatalf("普通应用部署位置不符（含 is_production）: %+v", loc)
		}
		bound := findByName(res.Items, boundApp.Name)
		if bound == nil || len(bound.DeploymentLocations) != 1 {
			t.Fatalf("接管应用应装配 1 个部署位置: %+v", bound)
		}
		if loc := bound.DeploymentLocations[0]; loc.EnvironmentID != boundEnv.ID || loc.Namespace != "ns-bound" {
			t.Fatalf("接管应用部署位置不符: %+v", loc)
		}
		rolled := findByName(res.Items, rolledApp.Name)
		if rolled == nil || len(rolled.DeploymentLocations) != 0 {
			t.Fatalf("已回滚绑定不应装配部署位置: %+v", rolled)
		}
	})

	t.Run("GitOps 应用无部署记录回退绑定位置", func(t *testing.T) {
		envName := fmt.Sprintf("ut-loc-env-g-%d", time.Now().UnixNano())
		app, env := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-gitops-%d", time.Now().UnixNano()), envName, false, nil)
		if err := db.Create(&model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     env.ID,
			Namespace:         "ns-gitops",
			RepoURL:           "https://git.example/config.git",
			Revision:          "main",
			KustomizePath:     "envs/" + envName + "/" + app.Name,
			WorkloadKind:      model.WorkloadKindDeployment,
			WorkloadName:      app.Name,
			TargetContainer:   app.Name,
			Origin:            model.GitOpsOriginCreated,
			ArgoCDApplication: app.Name + "-" + envName,
		}).Error; err != nil {
			t.Fatalf("写 GitOps 绑定失败: %v", err)
		}
		res, err := r.List(ctx, ApplicationListFilter{Query: "ut-loc-", Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		saved := findByName(res.Items, app.Name)
		if saved == nil || len(saved.DeploymentLocations) != 1 {
			t.Fatalf("无部署记录的 GitOps 应用应装配绑定位置: %+v", saved)
		}
		if loc := saved.DeploymentLocations[0]; loc.EnvironmentID != env.ID || loc.EnvironmentName != envName || loc.Namespace != "ns-gitops" {
			t.Fatalf("GitOps 应用部署位置不符: %+v", loc)
		}
	})

	t.Run("按环境筛选", func(t *testing.T) {
		res, err := r.List(ctx, ApplicationListFilter{Query: "ut-loc-", EnvironmentID: normalEnv.ID, Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		if findByName(res.Items, normalApp.Name) == nil {
			t.Fatalf("普通应用应命中环境筛选")
		}
		if findByName(res.Items, boundApp.Name) != nil {
			t.Fatalf("接管应用不应命中他人环境筛选")
		}
		res, err = r.List(ctx, ApplicationListFilter{Query: "ut-loc-", EnvironmentID: boundEnv.ID, Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		if findByName(res.Items, boundApp.Name) == nil || findByName(res.Items, normalApp.Name) != nil {
			t.Fatalf("接管绑定环境筛选结果不符: %+v", res.Items)
		}
	})

	t.Run("按命名空间筛选", func(t *testing.T) {
		res, err := r.List(ctx, ApplicationListFilter{Query: "ut-loc-", Namespace: "ns-bound", Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		if findByName(res.Items, boundApp.Name) == nil || findByName(res.Items, normalApp.Name) != nil {
			t.Fatalf("接管命名空间筛选结果不符: %+v", res.Items)
		}
		res, err = r.List(ctx, ApplicationListFilter{Query: "ut-loc-", Namespace: normalApp.Name, Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		if findByName(res.Items, normalApp.Name) == nil || findByName(res.Items, boundApp.Name) != nil {
			t.Fatalf("普通应用命名空间筛选结果不符: %+v", res.Items)
		}
		// 同名部署记录为空的应用（rolled）不应命中任何命名空间
		res, err = r.List(ctx, ApplicationListFilter{Query: "ut-loc-", Namespace: rolledApp.Name, Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("列表失败: %v", err)
		}
		if findByName(res.Items, rolledApp.Name) != nil {
			t.Fatalf("未部署普通应用不应命中命名空间筛选")
		}
	})

	t.Run("组合条件必须命中同一个位置且只展示有效绑定来源", func(t *testing.T) {
		withHistory, secondEnv := seedLocationFixture(t, db, "ut-loc-tuple", "ut-loc-tuple-secondary", false, nil)
		if err := db.Create(&model.ApplicationGitOpsBinding{
			ApplicationID:     withHistory.ID,
			EnvironmentID:     normalEnv.ID,
			Namespace:         "ns-fallback",
			KustomizePath:     "envs/" + normalEnv.Name + "/" + withHistory.Name,
			WorkloadKind:      model.WorkloadKindDeployment,
			WorkloadName:      withHistory.Name,
			TargetContainer:   withHistory.Name,
			Origin:            model.GitOpsOriginCreated,
			ArgoCDApplication: withHistory.Name + "-" + normalEnv.Name,
		}).Error; err != nil {
			t.Fatal(err)
		}
		records := []model.DeploymentRecord{
			{ApplicationID: withHistory.ID, EnvironmentID: normalEnv.ID, Namespace: "", ImageTag: "v1", Status: model.DeploymentStatusSuccess},
			{ApplicationID: withHistory.ID, EnvironmentID: normalEnv.ID, Namespace: "ns-fallback", ImageTag: "v2", Status: model.DeploymentStatusSuccess},
			{ApplicationID: withHistory.ID, EnvironmentID: secondEnv.ID, Namespace: "ns-second", ImageTag: "v3", Status: model.DeploymentStatusSuccess},
		}
		if err := db.Create(&records).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Delete(&records) })
		if err := r.AttachDeploymentLocationsByID(ctx, withHistory); err != nil {
			t.Fatal(err)
		}
		if len(withHistory.DeploymentLocations) != 2 {
			t.Fatalf("绑定环境与补充历史环境不重复，共应展示 2 个位置: %+v", withHistory.DeploymentLocations)
		}
		for _, tc := range []struct {
			name, environment, namespace string
			want                         int64
		}{
			{withHistory.Name, normalEnv.ID, "ns-fallback", 1},
			{withHistory.Name, normalEnv.ID, "ns-second", 0},
			{withHistory.Name, boundEnv.ID, "ns-fallback", 0},
		} {
			res, err := r.List(ctx, ApplicationListFilter{Query: tc.name, EnvironmentID: tc.environment, Namespace: tc.namespace})
			if err != nil || res.Total != tc.want {
				t.Fatalf("筛选 %s/%s: want=%d, got=%+v, err=%v", tc.name, tc.namespace, tc.want, res, err)
			}
		}
		if err := db.Delete(secondEnv).Error; err != nil {
			t.Fatal(err)
		}
		if err := r.AttachDeploymentLocationsByID(ctx, withHistory); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(withHistory.DeploymentLocations, model.DeploymentLocation{
			EnvironmentID: secondEnv.ID, EnvironmentName: secondEnv.Name, Namespace: "ns-second",
		}) {
			t.Fatalf("删除环境后仍保留历史显示: %+v", withHistory.DeploymentLocations)
		}
		opts, err := r.ListDeploymentLocationOptions(ctx, "", true, "")
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(opts.Environments, EnvironmentOption{ID: secondEnv.ID, Name: secondEnv.Name}) ||
			slices.Contains(opts.Namespaces, "ns-second") {
			t.Fatalf("下拉不应包含已软删环境的位置: %+v", opts)
		}
	})

	t.Run("筛选选项", func(t *testing.T) {
		opts, err := r.ListDeploymentLocationOptions(ctx, "", false, "")
		if err != nil {
			t.Fatalf("选项查询失败: %v", err)
		}
		hasEnv := func(id string) bool {
			for _, e := range opts.Environments {
				if e.ID == id {
					return true
				}
			}
			return false
		}
		hasNS := func(ns string) bool {
			for _, n := range opts.Namespaces {
				if n == ns {
					return true
				}
			}
			return false
		}
		if !hasEnv(normalEnv.ID) || !hasEnv(boundEnv.ID) {
			t.Fatalf("环境下拉应包含部署与接管环境: %+v", opts.Environments)
		}
		if !hasNS(normalApp.Name) || !hasNS("ns-bound") {
			t.Fatalf("命名空间下拉应包含应用名与接管命名空间: %+v", opts.Namespaces)
		}
		// 环境选项必须携带 is_production：前端据此把生产环境下拉/标签渲染为红色
		envProduction := func(list []EnvironmentOption, id string) (bool, bool) {
			for _, e := range list {
				if e.ID == id {
					return e.IsProduction, true
				}
			}
			return false, false
		}
		if prod, ok := envProduction(opts.Environments, normalEnv.ID); !ok || prod {
			t.Fatalf("普通环境 is_production 应为 false: %+v", opts.Environments)
		}
		if err := db.Model(normalEnv).Update("is_production", true).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Model(normalEnv).Update("is_production", false) })
		prodOpts, err := r.ListDeploymentLocationOptions(ctx, "", false, "")
		if err != nil {
			t.Fatalf("生产环境选项查询失败: %v", err)
		}
		if prod, ok := envProduction(prodOpts.Environments, normalEnv.ID); !ok || !prod {
			t.Fatalf("生产环境 is_production 应为 true: %+v", prodOpts.Environments)
		}
		if hasNS("ns-rolled") {
			t.Fatalf("已回滚绑定不应出现在命名空间下拉: %+v", opts.Namespaces)
		}

		// 选定环境后：环境选项仍为全量（可直接切换），仅命名空间按环境级联过滤
		filtered, err := r.ListDeploymentLocationOptions(ctx, "", false, normalEnv.ID)
		if err != nil {
			t.Fatalf("按环境过滤选项查询失败: %v", err)
		}
		filteredEnv := func(id string) bool {
			for _, e := range filtered.Environments {
				if e.ID == id {
					return true
				}
			}
			return false
		}
		if !filteredEnv(normalEnv.ID) || !filteredEnv(boundEnv.ID) {
			t.Fatalf("选定环境后环境下拉应保持全量: %+v", filtered.Environments)
		}
		for _, ns := range filtered.Namespaces {
			if ns == "ns-bound" {
				t.Fatalf("命名空间应只取选定环境: %+v", filtered.Namespaces)
			}
		}
	})

	t.Run("归属过滤:非成员仅见成员应用的位置", func(t *testing.T) {
		memberUserID := fmt.Sprintf("00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000)
		mem := &model.ApplicationMember{ApplicationID: normalApp.ID, UserID: memberUserID, Role: "viewer"}
		if err := db.Create(mem).Error; err != nil {
			t.Fatalf("创建成员失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(mem) })
		// 无成员应用 + 部署记录:member 视角不应见其环境/命名空间
		soloApp, soloEnv := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-solo-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-env-d-%d", time.Now().UnixNano()), true, nil)

		hasEnv := func(opts *DeploymentLocationOptions, id string) bool {
			for _, e := range opts.Environments {
				if e.ID == id {
					return true
				}
			}
			return false
		}
		hasNS := func(opts *DeploymentLocationOptions, ns string) bool {
			for _, n := range opts.Namespaces {
				if n == ns {
					return true
				}
			}
			return false
		}

		// 非成员用户:仅见成员应用(normalApp)的环境与命名空间,
		// 无成员应用的部署位置(solo)与接管绑定(boundApp)均不可见
		opts, err := r.ListDeploymentLocationOptions(ctx, memberUserID, false, "")
		if err != nil {
			t.Fatalf("member 视角选项查询失败: %v", err)
		}
		if !hasEnv(opts, normalEnv.ID) || !hasNS(opts, normalApp.Name) {
			t.Fatalf("member 视角应见成员应用的位置: %+v", opts)
		}
		if hasEnv(opts, soloEnv.ID) || hasNS(opts, soloApp.Name) {
			t.Fatalf("member 视角不应见无成员应用的位置: %+v", opts)
		}
		if hasEnv(opts, boundEnv.ID) || hasNS(opts, "ns-bound") {
			t.Fatalf("member 视角不应见非成员应用的接管绑定位置: %+v", opts)
		}

		// admin 视角:全量可见
		adminOpts, err := r.ListDeploymentLocationOptions(ctx, memberUserID, true, "")
		if err != nil {
			t.Fatalf("admin 视角选项查询失败: %v", err)
		}
		if !hasEnv(adminOpts, normalEnv.ID) || !hasEnv(adminOpts, boundEnv.ID) || !hasEnv(adminOpts, soloEnv.ID) {
			t.Fatalf("admin 视角应见全部环境: %+v", adminOpts.Environments)
		}
		if !hasNS(adminOpts, normalApp.Name) || !hasNS(adminOpts, "ns-bound") || !hasNS(adminOpts, soloApp.Name) {
			t.Fatalf("admin 视角应见全部命名空间: %+v", adminOpts.Namespaces)
		}
		filter := ApplicationListFilter{Query: "ut-loc-", MemberUserID: memberUserID}
		res, err := r.List(ctx, filter)
		if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != normalApp.ID {
			t.Fatalf("列表应只返回成员应用: %+v (%v)", res, err)
		}
		if err := db.Delete(mem).Error; err != nil {
			t.Fatal(err)
		}
		res, err = r.List(ctx, filter)
		if err != nil || res.Total != 0 {
			t.Fatalf("软删成员不再看到应用: %+v (%v)", res, err)
		}
		opts, err = r.ListDeploymentLocationOptions(ctx, memberUserID, false, "")
		if err != nil || len(opts.Environments) != 0 || len(opts.Namespaces) != 0 {
			t.Fatalf("软删成员不再看到下拉选项: %+v (%v)", opts, err)
		}
	})

	t.Run("FindActiveByNames 命中未软删同名应用", func(t *testing.T) {
		apps, err := r.FindActiveByNames(ctx, []string{normalApp.Name, boundApp.Name, "no-such-app"})
		if err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if len(apps) != 2 {
			t.Fatalf("应命中 2 个应用,实际 %d", len(apps))
		}
	})

	t.Run("FindEnvironmentIDsByApplication 按首次部署时间排序", func(t *testing.T) {
		dr := NewDeploymentRepository(db)
		appX, envFirst := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-ord-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-ord-e1-%d", time.Now().UnixNano()), false, nil)
		_, envSecond := seedLocationFixture(t, db, fmt.Sprintf("ut-loc-ord2-%d", time.Now().UnixNano()), fmt.Sprintf("ut-loc-ord-e2-%d", time.Now().UnixNano()), false, nil)
		// UUID 字典序不可控,动态交换保证「先部署的环境字典序更大」:字典序与时间序相反,
		// 按 environment_id 排序(旧实现)会颠倒,按首次部署时间排序(正确语义)保持插入顺序
		firstDeployed, lastDeployed := envFirst, envSecond
		if firstDeployed.ID < lastDeployed.ID {
			firstDeployed, lastDeployed = lastDeployed, firstDeployed
		}
		base := time.Now().Add(-time.Hour)
		for i, env := range []*model.Environment{firstDeployed, lastDeployed} {
			rec := &model.DeploymentRecord{
				ApplicationID: appX.ID,
				EnvironmentID: env.ID,
				ImageTag:      "v0.0.1",
				Status:        model.DeploymentStatusSuccess,
				Operator:      "ut",
				CreatedAt:     base.Add(time.Duration(i) * time.Minute),
			}
			if err := db.Create(rec).Error; err != nil {
				t.Fatalf("创建部署记录失败: %v", err)
			}
		}
		ids, err := dr.FindEnvironmentIDsByApplication(ctx, appX.ID)
		if err != nil {
			t.Fatalf("查询环境 ID 失败: %v", err)
		}
		if len(ids) != 2 || ids[0] != firstDeployed.ID || ids[1] != lastDeployed.ID {
			t.Fatalf("应按首次部署时间排序 [%s, %s],实际 %v", firstDeployed.ID, lastDeployed.ID, ids)
		}
	})

	t.Run("单应用装配 deployment_locations", func(t *testing.T) {
		single := *normalApp
		if err := r.AttachDeploymentLocationsByID(ctx, &single); err != nil {
			t.Fatalf("装配失败: %v", err)
		}
		if len(single.DeploymentLocations) != 1 {
			t.Fatalf("普通应用应装配 1 个部署位置: %+v", single.DeploymentLocations)
		}
		if loc := single.DeploymentLocations[0]; loc.EnvironmentID != normalEnv.ID || loc.EnvironmentName != normalEnv.Name || loc.Namespace != single.Name {
			t.Fatalf("普通应用部署位置不符: %+v", loc)
		}
		singleBound := *boundApp
		if err := r.AttachDeploymentLocationsByID(ctx, &singleBound); err != nil {
			t.Fatalf("装配失败: %v", err)
		}
		if len(singleBound.DeploymentLocations) != 1 {
			t.Fatalf("接管应用应装配 1 个部署位置: %+v", singleBound.DeploymentLocations)
		}
		if loc := singleBound.DeploymentLocations[0]; loc.EnvironmentID != boundEnv.ID || loc.Namespace != "ns-bound" {
			t.Fatalf("接管应用部署位置不符: %+v", loc)
		}
	})
}

func TestUpdateDeploymentConfigSnapshot(t *testing.T) {
	db := repoTestDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	app := &model.Application{
		Name:            fmt.Sprintf("snap-%d", time.Now().UnixNano()),
		CreatedBy:       "admin",
		DefaultReplicas: 2,
		CPULimit:        "250m",
		MemoryLimit:     "512Mi",
	}
	if err := tx.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewApplicationRepository(tx)
	ctx := context.Background()

	t.Run("正常快照同步派生列", func(t *testing.T) {
		cfg := &model.ApplicationDeploymentConfig{Replicas: 3, Containers: []model.ApplicationContainerLimit{{Name: "app", CPULimit: "500m", MemoryLimit: "1Gi"}}}
		if err := repo.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); err != nil {
			t.Fatal(err)
		}
		saved, err := repo.FindByID(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DeploymentConfigSnapshot == nil || saved.DeploymentConfigSnapshot.Replicas != 3 {
			t.Fatalf("snapshot not persisted: %+v", saved.DeploymentConfigSnapshot)
		}
		if len(saved.DeploymentConfigSnapshot.Containers) == 0 {
			t.Fatalf("snapshot containers empty: %+v", saved.DeploymentConfigSnapshot)
		}
		if saved.DeploymentConfigSnapshot.Containers[0].CPULimit != "500m" ||
			saved.DeploymentConfigSyncedAt == nil ||
			saved.DefaultReplicas != 3 || saved.CPULimit != "500m" || saved.MemoryLimit != "1Gi" {
			t.Fatalf("snapshot not persisted: %+v synced=%v", saved.DeploymentConfigSnapshot, saved.DeploymentConfigSyncedAt)
		}
	})

	t.Run("零值配置同样写入", func(t *testing.T) {
		cfg := &model.ApplicationDeploymentConfig{Replicas: 0, Containers: []model.ApplicationContainerLimit{{Name: "app", CPULimit: "", MemoryLimit: ""}}}
		if err := repo.UpdateDeploymentConfigSnapshot(ctx, app.ID, cfg); err != nil {
			t.Fatal(err)
		}
		saved, err := repo.FindByID(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DefaultReplicas != 0 || saved.CPULimit != "" || saved.MemoryLimit != "" {
			t.Fatalf("零值列未写入: replicas=%d cpu=%q mem=%q", saved.DefaultReplicas, saved.CPULimit, saved.MemoryLimit)
		}
	})

	t.Run("nil 快照清空且派生列不动", func(t *testing.T) {
		before, err := repo.FindByID(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.UpdateDeploymentConfigSnapshot(ctx, app.ID, nil); err != nil {
			t.Fatal(err)
		}
		saved, err := repo.FindByID(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.DeploymentConfigSnapshot != nil || saved.DeploymentConfigSyncedAt != nil {
			t.Fatalf("快照未清空: %+v synced=%v", saved.DeploymentConfigSnapshot, saved.DeploymentConfigSyncedAt)
		}
		if saved.DefaultReplicas != before.DefaultReplicas || saved.CPULimit != before.CPULimit || saved.MemoryLimit != before.MemoryLimit {
			t.Fatalf("派生列被改动: before=%d/%s/%s after=%d/%s/%s",
				before.DefaultReplicas, before.CPULimit, before.MemoryLimit,
				saved.DefaultReplicas, saved.CPULimit, saved.MemoryLimit)
		}
	})
}

// Update 白名单必须包含 registry_project，否则编辑应用保存后项目名静默丢失
// （历史缺陷：响应返回内存对象看似成功，重新打开永远为空）
func TestUpdatePersistsRegistryProject(t *testing.T) {
	db := repoTestDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	app := &model.Application{
		Name:      fmt.Sprintf("proj-%d", time.Now().UnixNano()),
		CreatedBy: "admin",
	}
	if err := tx.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewApplicationRepository(tx)
	ctx := context.Background()

	app.RegistryType = "harbor"
	app.RegistryURL = "https://harbor.example.com/dist"
	app.RegistryProject = "dist"
	until := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	if err := repo.ClaimExternalWrite(ctx, app.ID, until, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(ctx, app, until); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.FindByID(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.RegistryProject != "dist" || saved.RegistryURL != "https://harbor.example.com/dist" {
		t.Fatalf("registry_project 未持久化: project=%q url=%q", saved.RegistryProject, saved.RegistryURL)
	}
}

// 租约续期必须基于当前值条件更新：命中才延长，未命中（已被接管/释放）不得静默成功
func TestRenewExternalWriteRequiresMatchingLease(t *testing.T) {
	db := repoTestDB(t)
	tx := db.Begin()
	defer tx.Rollback()
	app := &model.Application{Name: fmt.Sprintf("lease-%d", time.Now().UnixNano()), CreatedBy: "admin"}
	if err := tx.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewApplicationRepository(tx)
	ctx := context.Background()
	first := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	if err := repo.ClaimExternalWrite(ctx, app.ID, first, false); err != nil {
		t.Fatal(err)
	}
	next := first.Add(time.Minute)
	if err := repo.RenewExternalWrite(ctx, app.ID, first, next); err != nil {
		t.Fatalf("租约续期失败: %v", err)
	}
	saved, err := repo.FindByID(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ExternalWriteUntil == nil || !saved.ExternalWriteUntil.Equal(next) {
		t.Fatalf("租约未延长到预期值: %+v", saved.ExternalWriteUntil)
	}
	// 过期基线续期必须失败，且不覆盖当前租约
	if err := repo.RenewExternalWrite(ctx, app.ID, first, next.Add(time.Minute)); err == nil {
		t.Fatal("基线不匹配时续期应失败")
	}
	after, err := repo.FindByID(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ExternalWriteUntil == nil || !after.ExternalWriteUntil.Equal(next) {
		t.Fatalf("续期失败时不应改动租约: %+v", after.ExternalWriteUntil)
	}
}

func TestApplicationAttachLatestDeployments(t *testing.T) {
	db := repoTestDB(t)
	tx := db.Begin()
	defer tx.Rollback()

	ctx := context.Background()
	r := NewApplicationRepository(tx)
	now := time.Now().UTC().Truncate(time.Second)

	envK8s := &model.Environment{
		Name:          fmt.Sprintf("ut-ld-k8s-%d", time.Now().UnixNano()),
		K8sClusterURL: "https://k8s-ut.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     "https://argo-ut.example.com",
		ArgoCDToken:   "fake-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	envHost := &model.Environment{
		Name:     fmt.Sprintf("ut-ld-host-%d", time.Now().UnixNano()),
		EnvType:  model.EnvTypeHost,
		IsActive: true,
	}
	if err := tx.Create(envK8s).Error; err != nil {
		t.Fatalf("create k8s env: %v", err)
	}
	if err := tx.Create(envHost).Error; err != nil {
		t.Fatalf("create host env: %v", err)
	}

	appK8s := &model.Application{Name: fmt.Sprintf("ut-ld-app-k8s-%d", time.Now().UnixNano()), CreatedBy: "ut"}
	appHost := &model.Application{Name: fmt.Sprintf("ut-ld-app-host-%d", time.Now().UnixNano()), CreatedBy: "ut"}
	if err := tx.Create(appK8s).Error; err != nil {
		t.Fatalf("create k8s app: %v", err)
	}
	if err := tx.Create(appHost).Error; err != nil {
		t.Fatalf("create host app: %v", err)
	}

	older := now.Add(-10 * time.Minute)
	newer := now.Add(-1 * time.Minute)
	if err := tx.Create(&model.DeploymentRecord{
		ApplicationID: appK8s.ID,
		EnvironmentID: envK8s.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "alice",
		FinishedAt:    &older,
	}).Error; err != nil {
		t.Fatalf("create old deployment: %v", err)
	}
	if err := tx.Create(&model.DeploymentRecord{
		ApplicationID: appK8s.ID,
		EnvironmentID: envK8s.ID,
		ImageTag:      "v1.2.3",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "bob",
		FinishedAt:    &newer,
	}).Error; err != nil {
		t.Fatalf("create new deployment: %v", err)
	}

	pipe := &model.Pipeline{
		ApplicationID: appHost.ID,
		EnvironmentID: &envHost.ID,
		JenkinsJob:    "host-job",
		Provider:      model.PipelineProviderDAG,
	}
	if err := tx.Create(pipe).Error; err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	nodeDef := &model.PipelineNode{
		PipelineID: pipe.ID,
		NodeName:   "ssh_deploy",
		NodeType:   model.NodeTypeSSHDeploy,
	}
	if err := tx.Create(nodeDef).Error; err != nil {
		t.Fatalf("create pipeline node: %v", err)
	}
	run := &model.PipelineRun{
		PipelineID:  pipe.ID,
		Provider:    model.PipelineProviderDAG,
		Status:      model.PipelineRunStatusSuccess,
		TriggeredBy: "carol",
		FinishedAt:  &newer,
	}
	if err := tx.Create(run).Error; err != nil {
		t.Fatalf("create pipeline run: %v", err)
	}
	runNode := &model.PipelineRunNode{
		RunID:      run.ID,
		NodeID:     nodeDef.ID,
		NodeName:   "ssh_deploy",
		NodeType:   model.NodeTypeSSHDeploy,
		Status:     model.NodeStatusSuccess,
		Outputs:    model.JSONMap{"DEPLOY_IMAGE": "registry.example.com/team/web:v2.5.0"},
		FinishedAt: &newer,
	}
	if err := tx.Create(runNode).Error; err != nil {
		t.Fatalf("create pipeline run node: %v", err)
	}

	items := []model.Application{*appK8s, *appHost}
	if err := r.AttachLatestDeployments(ctx, items); err != nil {
		t.Fatalf("AttachLatestDeployments failed: %v", err)
	}

	if items[0].LatestDeployment == nil {
		t.Fatalf("expected k8s app LatestDeployment to be populated")
	}
	if items[0].LatestDeployment.ImageTag != "v1.2.3" ||
		items[0].LatestDeployment.DeployedBy != "bob" ||
		items[0].LatestDeployment.EnvironmentName != envK8s.Name ||
		items[0].LatestDeployment.Source != "deployment" {
		t.Fatalf("unexpected k8s LatestDeployment: %+v", items[0].LatestDeployment)
	}

	if items[1].LatestDeployment == nil {
		t.Fatalf("expected host app LatestDeployment to be populated")
	}
	if items[1].LatestDeployment.ImageTag != "v2.5.0" ||
		items[1].LatestDeployment.DeployedBy != "carol" ||
		items[1].LatestDeployment.EnvironmentName != envHost.Name ||
		items[1].LatestDeployment.Source != "pipeline" {
		t.Fatalf("unexpected host LatestDeployment: %+v", items[1].LatestDeployment)
	}
}
