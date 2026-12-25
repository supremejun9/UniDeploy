package service

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestDeleteEnvironmentGuards(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	svc := NewEnvironmentService(repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), repository.NewApplicationRepository(db),
		repository.NewUserRepository(db))
	ctx := context.Background()
	seq := 0
	mkEnv := func() *model.Environment {
		seq++
		env := &model.Environment{Name: time.Now().Format("150405") + "-ut-env-" + string(rune('a'+seq)), K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
		return env
	}

	// 干净环境可删
	clean := mkEnv()
	if err := svc.Delete(ctx, clean.ID); err != nil {
		t.Fatalf("无关联环境应可删除: %v", err)
	}

	// 在途部署阻塞
	busy := mkEnv()
	busyApp := &model.Application{Name: "ut-env-del-busy", GitRepo: "https://git.example.com/t/b.git"}
	if err := db.Create(busyApp).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(busyApp) })
	rec := &model.DeploymentRecord{ApplicationID: busyApp.ID, EnvironmentID: busy.ID, ImageTag: "1.0", Status: model.DeploymentStatusPendingApproval, Operator: "ut"}
	if err := db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rec) })
	if err := svc.Delete(ctx, busy.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("存在在途部署应拒绝删除(409),实际: %v", err)
	}

	// 存量导入绑定（origin=imported）阻塞
	bound := mkEnv()
	app := &model.Application{Name: "ut-env-del-app", GitRepo: "https://git.example.com/t/e.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	importedRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     bound.ID,
		Namespace:         "ns",
		ArgoCDApplication: "ut-env-del-app-zh",
		Origin:            model.GitOpsOriginImported,
	}
	if err := db.Create(importedRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(importedRow) })
	err := svc.Delete(ctx, bound.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("存在存量导入绑定应拒绝删除(409),实际: %v", err)
	}

	// 自建 GitOps 绑定（origin=created）阻塞
	gitopsEnv := mkEnv()
	gitopsApp := &model.Application{Name: "ut-env-del-gitops", GitRepo: ""}
	if err := db.Create(gitopsApp).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(gitopsApp) })
	gitopsRow := &model.ApplicationGitOpsBinding{
		ApplicationID: gitopsApp.ID,
		EnvironmentID: gitopsEnv.ID,
		Namespace:     "ns",
		RepoURL:       "https://git.example.com/t/config.git",
		Revision:      "master",
		KustomizePath: "envs/dev/ut-env-del-gitops",
		Origin:        model.GitOpsOriginCreated,
	}
	if err := db.Create(gitopsRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(gitopsRow) })
	err = svc.Delete(ctx, gitopsEnv.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) || !strings.Contains(err.Error(), "ut-env-del-gitops") {
		t.Fatalf("存在 GitOps 绑定应拒绝删除(409)并点名应用,实际: %v", err)
	}

	// 未绑定该环境的应用不计入环境删除拦截
	legacyEnv := mkEnv()
	legacyApp := &model.Application{Name: "ut-env-del-legacy"}
	if err := db.Create(legacyApp).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(legacyApp) })
	if err := svc.Delete(ctx, legacyEnv.ID); err != nil {
		t.Fatalf("未绑定应用不应拦截环境删除: %v", err)
	}

	// 活跃应用存在历史部署记录阻塞删除；软删除该应用后环境恢复可删
	histEnv := mkEnv()
	histApp := &model.Application{Name: "ut-env-del-hist-app", GitRepo: "https://git.example.com/t/h.git"}
	if err := db.Create(histApp).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(histApp) })
	histRec := &model.DeploymentRecord{ApplicationID: histApp.ID, EnvironmentID: histEnv.ID, ImageTag: "1.0", Status: model.DeploymentStatusSuccess, Operator: "ut"}
	if err := db.Create(histRec).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(histRec) })
	if err := svc.Delete(ctx, histEnv.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) || !strings.Contains(err.Error(), "ut-env-del-hist-app") {
		t.Fatalf("存在关联活跃应用应拒绝删除(409)并点名应用,实际: %v", err)
	}
	if err := db.Delete(histApp).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, histEnv.ID); err != nil {
		t.Fatalf("关联应用软删除后环境应可删除,实际: %v", err)
	}
}

func TestUpdateEnvironmentRollbackApprovalRequiresApprovers(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.User{}, &model.Role{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	svc := NewEnvironmentService(repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), repository.NewApplicationRepository(db),
		repository.NewUserRepository(db))
	env := &model.Environment{Name: time.Now().Format("150405") + "-ut-rb-approval", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
	ctx := context.Background()
	on := true

	_, err := svc.Update(ctx, env.ID, UpdateEnvironmentInput{RollbackRequireApproval: &on})
	if err == nil || errx.Code(err) != errx.Code(errx.Validation("")) {
		t.Fatalf("仅开回滚审批且无审批人应拒绝保存(校验错误)，实际: %v", err)
	}

	// default_approvers 按审批校验语义存用户名：不存在的用户名保存时即拒绝
	bad := []string{"59955449-not-a-username", "ghost-user"}
	_, err = svc.Update(ctx, env.ID, UpdateEnvironmentInput{RollbackRequireApproval: &on, DefaultApprovers: &bad})
	if err == nil || errx.Code(err) != errx.Code(errx.Validation("")) {
		t.Fatalf("审批人填不存在用户名/用户ID应拒绝保存(校验错误)，实际: %v", err)
	}

	approver := &model.User{Username: "ops-approver", Email: "ops-approver@test.local", Role: model.RoleOps}
	if err := db.Create(approver).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(approver) })
	approvers := []string{"ops-approver", model.RoleOps}
	updated, err := svc.Update(ctx, env.ID, UpdateEnvironmentInput{RollbackRequireApproval: &on, DefaultApprovers: &approvers})
	if err != nil {
		t.Fatalf("配置审批人后应允许开启回滚审批: %v", err)
	}
	if !updated.RollbackRequireApproval || updated.RequireApproval {
		t.Fatalf("回滚审批应独立开启且不影响部署审批: rollback=%v deploy=%v", updated.RollbackRequireApproval, updated.RequireApproval)
	}
}

// 生产标记仅认显式字段（生产就绪第 14 项）：名称含 prod 不再运行时推断，
// 避免命名与门禁属性松耦合导致误判；改名同样不得翻转生产标记
func TestCreateEnvironmentProductionFlagExplicitOnly(t *testing.T) {
	db := testServiceDB(t)
	svc := NewEnvironmentService(repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), repository.NewApplicationRepository(db),
		repository.NewUserRepository(db))
	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	newInput := func(name string, isProd *bool) CreateEnvironmentInput {
		return CreateEnvironmentInput{
			Name:          name,
			K8sClusterURL: "https://k8s.example.com",
			KubeconfigB64: "apiVersion: v1\nkind: Config",
			ArgoCDURL:     "https://argo.example.com",
			ArgoCDToken:   "t",
			RegistryURL:   "https://reg.example.com",
			IsProduction:  isProd,
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("name LIKE ?", "ut-%-"+suffix).Delete(&model.Environment{})
	})

	// 名称含 prod 但未显式传值 → 非生产（旧实现会推断为生产）
	implicit, err := svc.Create(ctx, newInput("ut-prod-lookalike-"+suffix, nil))
	if err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	if implicit.IsProduction {
		t.Fatalf("名称含 prod 未显式标记时应为非生产，实际 is_production=true")
	}

	// 任意名称显式标记 → 生产
	on := true
	explicit, err := svc.Create(ctx, newInput("ut-explicit-"+suffix, &on))
	if err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	if !explicit.IsProduction {
		t.Fatalf("显式 is_production=true 应落库为生产，实际 false")
	}

	// 改名为含 prod 的名称不得翻转生产标记（双向）
	renamed := "ut-prod-renamed-" + suffix
	updated, err := svc.Update(ctx, implicit.ID, UpdateEnvironmentInput{Name: &renamed})
	if err != nil {
		t.Fatalf("更新环境失败: %v", err)
	}
	if updated.IsProduction {
		t.Fatalf("改名含 prod 不应翻转生产标记，实际 is_production=true")
	}
	plain := "ut-plain-renamed-" + suffix
	updated, err = svc.Update(ctx, explicit.ID, UpdateEnvironmentInput{Name: &plain})
	if err != nil {
		t.Fatalf("更新环境失败: %v", err)
	}
	if !updated.IsProduction {
		t.Fatalf("改名不含 prod 不应清除显式生产标记，实际 is_production=false")
	}
}

func TestListEnvironmentCounts(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	svc := NewEnvironmentService(repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), repository.NewApplicationRepository(db),
		repository.NewUserRepository(db))
	ctx := context.Background()

	env := &model.Environment{Name: time.Now().Format("150405") + "-ut-counts-env", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	app1 := &model.Application{Name: "ut-counts-app1-" + env.ID[:8], GitRepo: "https://git.example.com/t/c1.git"}
	app2 := &model.Application{Name: "ut-counts-app2-" + env.ID[:8], GitRepo: "https://git.example.com/t/c2.git"}
	for _, app := range []*model.Application{app1, app2} {
		if err := db.Create(app).Error; err != nil {
			t.Fatal(err)
		}
		a := app
		t.Cleanup(func() { _ = db.Unscoped().Delete(a) })
	}
	// 3 条部署记录：2 条 success + 1 条在途（pending_approval），覆盖 app1/app2 两个应用
	records := []*model.DeploymentRecord{
		{ApplicationID: app1.ID, EnvironmentID: env.ID, ImageTag: "1.0", Status: model.DeploymentStatusSuccess, Operator: "ut"},
		{ApplicationID: app1.ID, EnvironmentID: env.ID, ImageTag: "1.1", Status: model.DeploymentStatusPendingApproval, Operator: "ut"},
		{ApplicationID: app2.ID, EnvironmentID: env.ID, ImageTag: "2.0", Status: model.DeploymentStatusSuccess, Operator: "ut"},
	}
	for _, rec := range records {
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
		r := rec
		t.Cleanup(func() { _ = db.Unscoped().Delete(r) })
	}
	importedCountRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app2.ID,
		EnvironmentID:     env.ID,
		Namespace:         "ns",
		ArgoCDApplication: "ut-counts-app2-zh",
		Origin:            model.GitOpsOriginImported,
	}
	if err := db.Create(importedCountRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(importedCountRow) })

	envs, err := svc.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var got *model.EnvironmentCounts
	for i := range envs {
		if envs[i].ID == env.ID {
			got = envs[i].Counts
		}
	}
	if got == nil {
		t.Fatal("List 未装配 counts")
	}
	if got.Applications != 2 {
		t.Errorf("applications = %d, 期望 2", got.Applications)
	}
	if got.Deployments != 3 {
		t.Errorf("deployments = %d, 期望 3", got.Deployments)
	}
	if got.ActiveDeployments != 1 {
		t.Errorf("active_deployments = %d, 期望 1", got.ActiveDeployments)
	}
	if got.RegisteredTakeovers != 1 {
		t.Errorf("registered_takeovers = %d, 期望 1", got.RegisteredTakeovers)
	}
}

func TestEnvironmentCountsCacheReusesAndExpires(t *testing.T) {
	db := testServiceDB(t)
	// 短 TTL（80ms）注入：直接构造服务替换缓存，压缩过期等待
	svc := &EnvironmentService{
		envs:        repository.NewEnvironmentRepository(db),
		deploys:     repository.NewDeploymentRepository(db),
		apps:        repository.NewApplicationRepository(db),
		countsCache: newSimpleTTLCache[*model.EnvironmentCounts](80*time.Millisecond, 512),
	}
	ctx := context.Background()

	env := &model.Environment{Name: time.Now().Format("150405") + "-ut-cc-env", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
	app := &model.Application{Name: "ut-cc-app-" + env.ID[:8], GitRepo: "https://git.example.com/t/cc.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	mkRec := func(tag string) {
		rec := &model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: tag, Status: model.DeploymentStatusSuccess, Operator: "ut"}
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(rec) })
	}
	mkRec("1.0")

	listCounts := func() *model.EnvironmentCounts {
		t.Helper()
		envs, err := svc.List(ctx, repository.EnvironmentListFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for i := range envs {
			if envs[i].ID == env.ID {
				return envs[i].Counts
			}
		}
		t.Fatal("List 未返回目标环境")
		return nil
	}

	// 首次 List 回源
	first := listCounts()
	if first == nil || first.Deployments != 1 {
		t.Fatalf("首次 List deployments = %v, 期望 1", first)
	}

	// 插入新部署后立即 List：数据已变而结果不变，证明第二次命中缓存未回源计数
	mkRec("1.1")
	if cached := listCounts(); cached.Deployments != 1 {
		t.Fatalf("TTL 内二次 List 应命中缓存，deployments = %d, 期望 1（缓存旧值）", cached.Deployments)
	}

	// TTL 过期后回源：反映新数据
	time.Sleep(100 * time.Millisecond)
	if refreshed := listCounts(); refreshed.Deployments != 2 {
		t.Fatalf("TTL 过期后 List 应回源，deployments = %d, 期望 2", refreshed.Deployments)
	}
}

func TestEnvironmentCountsCacheLimit(t *testing.T) {
	c := newSimpleTTLCache[*model.EnvironmentCounts](time.Minute, 512)
	for i := 0; i < 512; i++ {
		c.put(strconv.Itoa(i), &model.EnvironmentCounts{})
	}
	if len(c.entries) != 512 {
		t.Fatalf("应保留 512 个键，实际 %d", len(c.entries))
	}
	c.put("overflow", &model.EnvironmentCounts{})
	if len(c.entries) != 1 {
		t.Fatalf("超限应整体清空后仅保留新键，实际 %d", len(c.entries))
	}
}
