package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"gorm.io/gorm"
)

// graduationValuesGit 假 GitLab + 模板仓库登记：values 主容器镜像为 image，
// 供毕业门禁回查；返回仓库 URL（绑定 RepoURL 须用它才能命中假服务器）
func graduationValuesGit(t *testing.T, db *gorm.DB, appName, namespace, image string) string {
	t.Helper()
	content := fmt.Sprintf("app:\n  name: %s\n  namespace: %s\ncontainers:\n  - name: %s\n    image: %s\n",
		appName, namespace, appName, image)
	var commits []map[string]any
	server := imageTagGitServer(t, content, &commits)
	t.Cleanup(server.Close)
	repoURL := server.URL + "/team/config.git"
	repo := model.GitLabRepo{Name: fmt.Sprintf("ut-grad-config-%d", time.Now().UnixNano()), URL: repoURL,
		Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&repo) })
	return repoURL
}

// graduateFixture 接管应用毕业测试夹具：注册接管应用（六元组绑定+registry 配置）
// 与成功登记的 item 快照，返回应用服务与依赖
func graduateFixture(t *testing.T) (*ApplicationService, *repository.TakeoverRepository, *gorm.DB, *model.Application, *model.RegistryCredential) {
	t.Helper()
	db := testServiceDB(t)
	ctx := context.Background()
	apps := repository.NewApplicationRepository(db)
	creds := repository.NewRegistryCredentialRepository(db)
	takeovers := repository.NewTakeoverRepository(db)
	appSvc := NewApplicationService(apps, registry.NewManager("", "", "", ""), creds, nil, nil, nil, nil)
	appSvc.SetTakeoverRepository(takeovers)
	appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(db))

	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-grad-cred-%d", time.Now().UnixNano()),
		Type:        "harbor",
		RegistryURL: "https://harbor.example.com",
		Username:    "robot",
		Secret:      "fixture",
	}
	if err := creds.Create(ctx, cred); err != nil {
		t.Fatalf("创建镜像凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })

	appName := fmt.Sprintf("ut-grad-%d", time.Now().UnixNano())
	repoURL := graduationValuesGit(t, db, appName, "ut-grad-ns", "harbor.example.com/team-a/"+appName+":v1")
	binding := model.TakeoverBinding{
		Status:            model.TakeoverBindingStatusRegistered,
		EnvironmentID:     model.NewUUID(),
		Namespace:         "ut-grad-ns",
		ArgoCDApplication: "ut-grad-zh",
		Project:           "zh",
		RepoURL:           repoURL,
		Revision:          "master",
		ChartPath:         "templates/generic",
		ValuesPath:        fmt.Sprintf("apps/%s/values.yaml", appName),
	}
	app := &model.Application{
		Name:                 appName,
		CreatedBy:            "admin",
		RegistryType:         "harbor",
		RegistryProject:      "team-a",
		RegistryCredentialID: cred.ID,
		Takeover:             &binding,
	}
	if err := apps.Create(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID) })
	return appSvc, takeovers, db, app, cred
}

func graduateSeedItem(t *testing.T, db *gorm.DB, appName, appID string, binding model.TakeoverBinding) *model.TakeoverItem {
	t.Helper()
	task := &model.TakeoverTask{
		EnvID:     binding.EnvironmentID,
		Status:    model.TakeoverStatusSuccess,
		Total:     1,
		Completed: 1,
		CreatedBy: "admin",
	}
	if err := db.Create(task).Error; err != nil {
		t.Fatalf("创建接管任务失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(task) })
	item := &model.TakeoverItem{
		TaskID:        task.ID,
		AppName:       appName,
		ApplicationID: appID,
		Namespace:     binding.Namespace,
		Template:      "generic",
		Status:        model.TakeoverStatusSuccess,
		ArgoCDAppName: binding.ArgoCDApplication,
		EnvironmentID: task.EnvID,
	}
	if err := db.Create(item).Error; err != nil {
		t.Fatalf("创建接管明细失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(item) })
	return item
}

// 毕业主链路：绑定迁 GitOps（保留既有 ArgoCD 名）、清 takeover、registry_url 派生、
// item 置 graduated_at；重复毕业幂等拒绝
func TestGraduateTakeover(t *testing.T) {
	appSvc, takeovers, db, app, _ := graduateFixture(t)
	events := repository.NewPlatformEventRepository(db)
	appSvc.SetPlatformEvents(events)
	item := graduateSeedItem(t, db, app.Name, app.ID, *app.Takeover)
	repoURL := app.Takeover.RepoURL
	valuesPath := app.Takeover.ValuesPath
	ctx := context.Background()
	if _, err := takeovers.RegisterApplication(ctx, item.ID, *app.Takeover, "fixture-uid", "https://argo.example"); err != nil {
		t.Fatalf("登记失败: %v", err)
	}

	saved, err := appSvc.Graduate(ctx, app.ID, false)
	if err != nil {
		t.Fatalf("毕业失败: %v", err)
	}
	if saved.Takeover != nil || saved.GitOps == nil {
		t.Fatalf("毕业应清 takeover 并填充 GitOps: %+v", saved)
	}
	g := saved.GitOps
	if g.RepoURL != repoURL || g.Revision != "master" ||
		g.ChartPath != "templates/generic" || g.ValuesPath != valuesPath ||
		g.Namespace != "ut-grad-ns" || g.ArgoCDApplication != "ut-grad-zh" || g.EnvironmentID != app.Takeover.EnvironmentID || g.Project != "zh" {
		t.Fatalf("GitOps 绑定迁移不完整: %+v", g)
	}
	if saved.RegistryURL != "https://harbor.example.com/team-a" {
		t.Fatalf("registry_url 应按凭证+项目派生: %q", saved.RegistryURL)
	}
	var itemAfter model.TakeoverItem
	if err := db.First(&itemAfter, "id = ?", item.ID).Error; err != nil {
		t.Fatalf("读取 item 失败: %v", err)
	}
	if itemAfter.GraduatedAt == nil {
		t.Fatal("item 应置 graduated_at")
	}
	if itemAfter.RepoURL != repoURL || itemAfter.ValuesPath != valuesPath {
		t.Fatalf("item 快照应留痕: %+v", itemAfter)
	}

	var graduatedEvents int64
	if err := db.Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduated, app.ID).
		Count(&graduatedEvents).Error; err != nil {
		t.Fatalf("查询毕业事件失败: %v", err)
	}
	if graduatedEvents != 1 {
		t.Fatalf("毕业应发布一条审计事件，实际 %d 条", graduatedEvents)
	}

	// 重复毕业：幂等拒绝且状态不变，不重复发事件
	if _, err := appSvc.Graduate(ctx, app.ID, false); err == nil || !strings.Contains(err.Error(), "接管登记状态") {
		t.Fatalf("重复毕业应拒绝: %v", err)
	}
	var again model.Application
	if err := db.First(&again, "id = ?", app.ID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if again.Takeover != nil || again.GitOps == nil {
		t.Fatalf("重复毕业不应改变状态: %+v", again)
	}
	var eventsAfter int64
	if err := db.Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduated, app.ID).
		Count(&eventsAfter).Error; err != nil {
		t.Fatalf("复查毕业事件失败: %v", err)
	}
	if eventsAfter != 1 {
		t.Fatalf("重复毕业不应重复发事件，实际 %d 条", eventsAfter)
	}
	_ = takeovers
}

// 跨环境毕业选「解除离开」：清 takeover、保留主绑定；重复提交幂等成功且不重复发事件
func TestGraduateUnbindOnlyIsIdempotent(t *testing.T) {
	appSvc, takeovers, db, app, _ := graduateFixture(t)
	events := repository.NewPlatformEventRepository(db)
	appSvc.SetPlatformEvents(events)
	ctx := context.Background()

	item := graduateSeedItem(t, db, app.Name, app.ID, *app.Takeover)
	if _, err := takeovers.RegisterApplication(ctx, item.ID, *app.Takeover, "fixture-uid", "https://argo.example"); err != nil {
		t.Fatalf("登记失败: %v", err)
	}

	// 主绑定指向另一个环境 → 本次毕业按跨环境处理（须在登记后写入，避免登记冲突校验）
	mainBinding := model.GitOpsBinding{
		EnvironmentID: model.NewUUID(), Namespace: app.Takeover.Namespace,
		ArgoCDApplication: app.Takeover.ArgoCDApplication, Project: app.Takeover.Project,
		RepoURL: app.Takeover.RepoURL, Revision: app.Takeover.Revision,
		ChartPath: app.Takeover.ChartPath, ValuesPath: app.Takeover.ValuesPath,
	}
	app.GitOps = &mainBinding
	if err := db.Model(app).Select("GitOps").Updates(app).Error; err != nil {
		t.Fatalf("写入主绑定失败: %v", err)
	}

	first, err := appSvc.Graduate(ctx, app.ID, true)
	if err != nil {
		t.Fatalf("解除离开毕业失败: %v", err)
	}
	if first.Takeover != nil || first.GitOps == nil || first.GitOps.EnvironmentID != mainBinding.EnvironmentID {
		t.Fatalf("解除离开应清 takeover 并保留主绑定: %+v", first)
	}

	again, err := appSvc.Graduate(ctx, app.ID, true)
	if err != nil {
		t.Fatalf("重复解除离开应幂等成功: %v", err)
	}
	if again.Takeover != nil || again.GitOps == nil || again.GitOps.EnvironmentID != mainBinding.EnvironmentID {
		t.Fatalf("重复调用不应改变状态: %+v", again)
	}

	var graduatedEvents int64
	if err := db.Model(&model.PlatformEvent{}).
		Where("topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduated, app.ID).
		Count(&graduatedEvents).Error; err != nil {
		t.Fatalf("查询毕业事件失败: %v", err)
	}
	if graduatedEvents != 1 {
		t.Fatalf("重复解除离开不应重复发事件，实际 %d 条", graduatedEvents)
	}
}

// 缺口①前置校验：缺镜像仓库配置时毕业失败，状态不变
func TestGraduateTakeoverRequiresRegistry(t *testing.T) {
	appSvc, _, db, app, _ := graduateFixture(t)
	ctx := context.Background()
	if err := db.Model(app).Updates(map[string]any{"registry_type": "", "registry_credential_id": ""}).Error; err != nil {
		t.Fatalf("清空 registry 配置失败: %v", err)
	}
	if _, err := appSvc.Graduate(ctx, app.ID, false); err == nil || !strings.Contains(err.Error(), "前置校验") {
		t.Fatalf("缺 registry 配置应被前置校验拒绝: %v", err)
	}
	var saved model.Application
	if err := db.First(&saved, "id = ?", app.ID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if saved.Takeover == nil || saved.GitOps != nil {
		t.Fatalf("校验失败不应改变应用状态: %+v", saved)
	}
}

// 登记写快照：RegisterApplication 事务内 item 落绑定元组（毕业后的审计回溯依据）
func TestRegisterApplicationWritesSnapshot(t *testing.T) {
	appSvc, takeovers, db, app, _ := graduateFixture(t)
	_ = appSvc
	ctx := context.Background()
	binding := *app.Takeover
	item := graduateSeedItem(t, db, app.Name, "", binding)
	if _, err := takeovers.RegisterApplication(ctx, item.ID, binding, "fixture-uid", "https://argo.example"); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	var after model.TakeoverItem
	if err := db.First(&after, "id = ?", item.ID).Error; err != nil {
		t.Fatalf("读取 item 失败: %v", err)
	}
	if after.ApplicationID == "" {
		t.Fatal("登记应回填 application_id")
	}
	if after.RepoURL != binding.RepoURL || after.Revision != binding.Revision ||
		after.ChartPath != binding.ChartPath || after.ValuesPath != binding.ValuesPath ||
		after.EnvironmentID != binding.EnvironmentID {
		t.Fatalf("登记应写绑定快照: %+v", after)
	}
}

func TestDeploySuccessAutoGraduatesTakeover(t *testing.T) {
	for _, source := range []string{"finish", "webhook", "reconcile", "polling"} {
		t.Run(source, func(t *testing.T) { checkDeploySuccessAutoGraduates(t, source) })
	}
}

func newGraduationTestService(t *testing.T, db *gorm.DB) *DeploymentService {
	t.Helper()
	events := repository.NewPlatformEventRepository(db)
	appSvc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		repository.NewRegistryCredentialRepository(db), repository.NewEnvironmentRepository(db), nil, nil, DefaultArgoCDClientFactory)
	appSvc.SetTakeoverRepository(repository.NewTakeoverRepository(db))
	appSvc.SetPlatformEvents(events)
	appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(db))
	deploySvc := newPollingTestService(t, db, events)
	deploySvc.SetTakeoverGraduator(appSvc)
	return deploySvc
}

func seedAutomaticGraduation(t *testing.T, db *gorm.DB) (*model.DeploymentRecord, *model.TakeoverItem, *fakeArgoWriter) {
	t.Helper()
	creds := repository.NewRegistryCredentialRepository(db)
	takeovers := repository.NewTakeoverRepository(db)

	cred := &model.RegistryCredential{
		Name:        fmt.Sprintf("ut-grad-hook-cred-%d", time.Now().UnixNano()),
		Type:        "harbor",
		RegistryURL: "https://harbor.example.com",
		Username:    "robot",
		Secret:      "fixture",
	}
	if err := creds.Create(context.Background(), cred); err != nil {
		t.Fatalf("创建镜像凭证失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(cred) })

	argo, keeper := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	var fixtureApp model.Application
	if err := db.First(&fixtureApp, "id = ?", record.ApplicationID).Error; err != nil {
		t.Fatalf("读取 fixture 应用失败: %v", err)
	}
	binding := model.TakeoverBinding{
		Status:            model.TakeoverBindingStatusRegistered,
		EnvironmentID:     record.EnvironmentID,
		Namespace:         "ut-grad-ns",
		ArgoCDApplication: record.ArgoCDApplicationName,
		Project:           "zh",
		RepoURL:           graduationValuesGit(t, db, fixtureApp.Name, "ut-grad-ns", "harbor.example.com/team-a/"+fixtureApp.Name+":v2"),
		Revision:          "master",
		ChartPath:         "templates/generic",
		ValuesPath:        fmt.Sprintf("apps/%s/values.yaml", fixtureApp.Name),
	}
	if err := db.Model(&model.Application{}).Where("id = ?", record.ApplicationID).
		Select("takeover", "registry_type", "registry_project", "registry_credential_id").
		Updates(model.Application{
			Takeover:             &binding,
			RegistryType:         "harbor",
			RegistryProject:      "team-a",
			RegistryCredentialID: cred.ID,
		}).Error; err != nil {
		t.Fatalf("挂接接管绑定失败: %v", err)
	}
	if err := db.Model(record).Updates(map[string]any{"path": binding.ChartPath, "target_revision": binding.Revision, "namespace": binding.Namespace}).Error; err != nil {
		t.Fatal(err)
	}
	uid := keeper.seedDeployment(t, db, record, "v2", true)
	pinExistingDeploymentFixture(t, db, record, uid, true)
	item := graduateSeedItem(t, db, fixtureApp.Name, record.ApplicationID, binding)
	if _, err := takeovers.RegisterApplication(context.Background(), item.ID, binding, uid, argo.URL); err != nil {
		t.Fatalf("登记失败: %v", err)
	}

	t.Cleanup(func() {
		db.Where("aggregate_id IN ?", []string{record.ID, record.ApplicationID}).Delete(&model.PlatformEvent{})
	})
	return record, item, keeper
}

func checkDeploySuccessAutoGraduates(t *testing.T, source string) {
	t.Helper()
	db := testServiceDB(t)
	record, _, _ := seedAutomaticGraduation(t, db)
	deploySvc := newGraduationTestService(t, db)
	ctx := context.Background()
	switch source {
	case "finish":
		deploySvc.finish(record.ID, model.DeploymentStatusSuccess, "")
	case "webhook":
		if _, handled, err := deploySvc.HandleArgoCDStatusChange(ctx, record.ArgoCDApplicationName); err != nil || !handled {
			t.Fatalf("Webhook 未收敛: handled=%v err=%v", handled, err)
		}
	case "reconcile":
		stale := time.Now().Add(-30 * time.Minute)
		if err := db.Model(record).Updates(map[string]any{"started_at": stale, "applied_at": stale}).Error; err != nil {
			t.Fatal(err)
		}
		if n, err := deploySvc.ReconcileTimedOutDeployments(ctx); err != nil || n != 1 {
			t.Fatalf("补偿扫描未收敛: count=%d err=%v", n, err)
		}
	case "polling":
		deploySvc.startPolling(record)
		t.Cleanup(func() { deploySvc.DrainPollers(context.Background()) })
		waitUntil(t, 5*time.Second, func() bool {
			var n int64
			err := db.Model(&model.PlatformEvent{}).Where("topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduated, record.ApplicationID).Count(&n).Error
			return err == nil && n == 1
		}, "轮询应触发毕业事件")
	}
	deploySvc.finish(record.ID, model.DeploymentStatusSuccess, "")
	requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "重复收敛不可重复发事件")

	var saved model.Application
	if err := db.First(&saved, "id = ?", record.ApplicationID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if saved.Takeover != nil || saved.GitOps == nil || saved.GitOps.ArgoCDApplication != record.ArgoCDApplicationName {
		t.Fatalf("部署成功应自动毕业且保留旧 ArgoCD 名: %+v", saved)
	}
}

func TestReconcilePendingGraduationsAfterRestart(t *testing.T) {
	db := testServiceDB(t)
	record, item, argo := seedAutomaticGraduation(t, db)
	argo.setBlockReads(true)
	newGraduationTestService(t, db).finish(record.ID, model.DeploymentStatusSuccess, "")
	requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "发布终态独立于毕业回查")
	requireGraduationState(t, db, record.ApplicationID, item.ID, false)

	argo.setBlockReads(false)
	replica := newGraduationTestService(t, db)
	ctx := context.Background()
	if n, err := replica.ReconcilePendingGraduations(ctx); n != 1 || err != nil {
		t.Fatalf("新实例应补偿毕业: count=%d err=%v", n, err)
	}
	if n, err := replica.ReconcilePendingGraduations(ctx); n != 0 || err != nil {
		t.Fatalf("重复扫描不再毕业: count=%d err=%v", n, err)
	}
	requireGraduationState(t, db, record.ApplicationID, item.ID, true)
	requireEventCount(t, db, model.TopicDeploymentSucceeded, record.ID, 1, "补偿不重发发布终态事件")
	if argo.writeCount() != 0 || argo.syncCount() != 0 {
		t.Fatal("毕业补偿只能读取 ArgoCD")
	}
}

func TestAutomaticGraduationRejectsStaleEvidence(t *testing.T) {
	for _, mode := range []string{"live UID", "live source", "environment", "newer confirmed record", "unconfirmed", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			db := testServiceDB(t)
			record, item, argo := seedAutomaticGraduation(t, db)
			ctx := context.Background()
			svc := newGraduationTestService(t, db)
			record.Status = model.DeploymentStatusSuccess
			if err := db.Model(record).Update("status", record.Status).Error; err != nil {
				t.Fatal(err)
			}
			record, err := svc.deploys.FindByID(ctx, record.ID)
			if err != nil {
				t.Fatal(err)
			}
			changed := make(chan error, 1)
			switch mode {
			case "live UID", "live source":
				argo.mu.Lock()
				manifest := argo.apps[record.ArgoCDApplicationName]
				if mode == "live UID" {
					manifest["metadata"].(map[string]any)["uid"] = "replacement-uid"
				} else {
					manifest["spec"].(map[string]any)["source"].(map[string]any)["path"] = "templates/other"
				}
				argo.mu.Unlock()
			case "environment":
				if err := db.Model(&model.Environment{}).Where("id = ?", record.EnvironmentID).
					UpdateColumn("argocd_url", "http://127.0.0.1:1").Error; err != nil {
					t.Fatal(err)
				}
			case "newer confirmed record":
				// The old proof is valid during GET but not when ownership transfers.
				later := record.AppliedAt.Add(time.Minute)
				next := &model.DeploymentRecord{ID: model.NewUUID(), ApplicationID: record.ApplicationID,
					EnvironmentID: record.EnvironmentID, Operator: record.Operator, ImageTag: "v3",
					Status: model.DeploymentStatusFailed, Target: record.Target, AppliedAt: &later}
				t.Cleanup(func() { db.Delete(next) })
				argo.mu.Lock()
				argo.beforeGet = func() { changed <- db.Create(next).Error }
				argo.mu.Unlock()
			case "unconfirmed":
				record.AppliedAt = nil
			case "rollback":
				record.RollbackFrom = &record.ID
			}
			graduated, err := svc.graduator.GraduateDeployment(ctx, record)
			eligible := mode != "unconfirmed" && mode != "rollback"
			if graduated || (err != nil) != eligible {
				t.Fatalf("无效证据不能毕业: graduated=%v err=%v", graduated, err)
			}
			if mode == "newer confirmed record" {
				select {
				case err := <-changed:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("未在 GET 期间写入更新的记录")
				}
				if n, err := svc.ReconcilePendingGraduations(ctx); n != 0 || err != nil {
					t.Fatalf("后续失败发布不能被旧成功绕过: count=%d err=%v", n, err)
				}
			}
			requireGraduationSnapshot(t, db, record.ApplicationID, item.ID, false, eligible)
		})
	}
}

// 毕业门禁：values 镜像仓库与平台构建推送仓库不一致时拒绝毕业，状态不变
func TestGraduateRejectsImageRepositoryMismatch(t *testing.T) {
	appSvc, _, db, app, _ := graduateFixture(t)
	ctx := context.Background()
	if err := db.Model(&model.Application{}).Where("id = ?", app.ID).Update("registry_project", "other-team").Error; err != nil {
		t.Fatal(err)
	}
	_, err := appSvc.Graduate(ctx, app.ID, false)
	if err == nil || !strings.Contains(err.Error(), "不一致") ||
		!strings.Contains(err.Error(), "harbor.example.com/team-a/") || !strings.Contains(err.Error(), "harbor.example.com/other-team/") {
		t.Fatalf("仓库不一致应拒绝毕业并指明两侧仓库: %v", err)
	}
	var saved model.Application
	if err := db.First(&saved, "id = ?", app.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.Takeover == nil || saved.GitOps != nil {
		t.Fatalf("门禁失败不应改变应用状态: %+v", saved)
	}
}

// 自动毕业同受仓库门禁约束：不一致时不毕业、留痕尝试，等待修正后补偿
func TestAutomaticGraduationBlockedByRepositoryMismatch(t *testing.T) {
	db := testServiceDB(t)
	record, item, _ := seedAutomaticGraduation(t, db)
	if err := db.Model(&model.Application{}).Where("id = ?", record.ApplicationID).Update("registry_project", "other-team").Error; err != nil {
		t.Fatal(err)
	}
	svc := newGraduationTestService(t, db)
	ctx := context.Background()
	if err := db.Model(record).Update("status", model.DeploymentStatusSuccess).Error; err != nil {
		t.Fatal(err)
	}
	fresh, err := svc.deploys.FindByID(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	graduated, err := svc.graduator.GraduateDeployment(ctx, fresh)
	if graduated || err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("仓库不一致不能自动毕业: graduated=%v err=%v", graduated, err)
	}
	requireGraduationSnapshot(t, db, record.ApplicationID, item.ID, false, true)

	// 失败可见性：补偿重试落受阻事件（含原因），同一部署记录幂等不重复发
	for range 2 {
		if n, err := svc.ReconcilePendingGraduations(ctx); n != 0 || err != nil {
			t.Fatalf("门禁未修正时补偿不应毕业: count=%d err=%v", n, err)
		}
	}
	requireEventCount(t, db, model.TopicTakeoverGraduationBlocked, record.ID, 1, "受阻事件应按部署记录幂等")
	var blocked model.PlatformEvent
	if err := db.First(&blocked, "topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduationBlocked, record.ID).Error; err != nil {
		t.Fatalf("读取受阻事件失败: %v", err)
	}
	if reason, _ := blocked.Payload["reason"].(string); !strings.Contains(reason, "不一致") {
		t.Fatalf("受阻事件应携带失败原因: %+v", blocked.Payload)
	}
}

func TestSameImageRepository(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"harbor.example.com:8443/dist/app", "harbor.example.com:8443/dist/app:v1", true},
		{"harbor.example.com:8443/dist/app", "harbor.example.com:8443/other/app", false},
		{"harbor.example.com/dist/app", "harbor.example.com:8443/dist/app", false},
		{"docker.io/org/app", "org/app", true},
		{"index.docker.io/org/app", "docker.io/org/app", true},
		{"nginx", "docker.io/library/nginx", true},
		{"harbor.example.com/dist/app", "harbor.example.com/dist/APP", false},
	}
	for _, c := range cases {
		if got := sameImageRepository(c.a, c.b); got != c.want {
			t.Errorf("sameImageRepository(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestPlatformImageRepository(t *testing.T) {
	cases := []struct {
		name string
		app  model.Application
		want string
	}{
		{"显式项目", model.Application{Name: "demo", RegistryURL: "https://harbor.example.com:8443", RegistryProject: "dist"}, "harbor.example.com:8443/dist/demo"},
		{"URL 路径段推导", model.Application{Name: "demo", RegistryURL: "https://harbor.example.com:8443/dist"}, "harbor.example.com:8443/dist/demo"},
		{"应用名清洗", model.Application{Name: "Demo App", RegistryURL: "https://harbor.example.com", RegistryProject: "dist"}, "harbor.example.com/dist/demo-app"},
	}
	for _, c := range cases {
		if got := platformImageRepository(&c.app); got != c.want {
			t.Errorf("%s: platformImageRepository = %q, want %q", c.name, got, c.want)
		}
	}
}

func requireGraduationState(t *testing.T, db *gorm.DB, appID, itemID string, graduated bool) {
	t.Helper()
	requireGraduationSnapshot(t, db, appID, itemID, graduated, !graduated)
}

func requireGraduationSnapshot(t *testing.T, db *gorm.DB, appID, itemID string, graduated, attempted bool) {
	t.Helper()
	var app model.Application
	if err := db.First(&app, "id = ?", appID).Error; err != nil {
		t.Fatal(err)
	}
	var item model.TakeoverItem
	if err := db.First(&item, "id = ?", itemID).Error; err != nil {
		t.Fatal(err)
	}
	if (app.Takeover == nil) != graduated || (app.GitOps != nil) != graduated ||
		(item.GraduatedAt != nil) != graduated || (app.GraduationAttemptedAt != nil) != attempted {
		t.Fatalf("应用与登记明细的状态不一致: graduated=%v attempted=%v", graduated, attempted)
	}
	var count int64
	if err := db.Model(&model.PlatformEvent{}).Where("topic = ? AND aggregate_id = ?", model.TopicTakeoverGraduated, appID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	want := int64(0)
	if graduated {
		want = 1
	}
	if count != want {
		t.Fatalf("毕业事件数=%d, want %d", count, want)
	}
}
