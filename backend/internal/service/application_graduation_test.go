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

	binding := model.TakeoverBinding{
		Status:            model.TakeoverBindingStatusRegistered,
		EnvironmentID:     model.NewUUID(),
		Namespace:         "ut-grad-ns",
		ArgoCDApplication: "ut-grad-zh",
		Project:           "zh",
		RepoURL:           "https://git.example/config.git",
		Revision:          "master",
		ChartPath:         "templates/generic",
		ValuesPath:        "apps/ut-grad/values.yaml",
	}
	app := &model.Application{
		Name:                 fmt.Sprintf("ut-grad-%d", time.Now().UnixNano()),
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

func graduateSeedItem(t *testing.T, db *gorm.DB, appName string, appID string) *model.TakeoverItem {
	t.Helper()
	task := &model.TakeoverTask{
		EnvID:     model.NewUUID(),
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
		Namespace:     "ut-grad-ns",
		Template:      "generic",
		Status:        model.TakeoverStatusSuccess,
		ArgoCDAppName: "ut-grad-zh",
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
	item := graduateSeedItem(t, db, app.Name, app.ID)
	ctx := context.Background()
	// 真实链路先登记：登记事务写绑定快照，毕业置 graduated_at
	if _, err := takeovers.RegisterApplication(ctx, item.ID, *app.Takeover); err != nil {
		t.Fatalf("登记失败: %v", err)
	}

	saved, err := appSvc.Graduate(ctx, app.ID)
	if err != nil {
		t.Fatalf("毕业失败: %v", err)
	}
	if saved.Takeover != nil || saved.GitOps == nil {
		t.Fatalf("毕业应清 takeover 并填充 GitOps: %+v", saved)
	}
	g := saved.GitOps
	if g.RepoURL != "https://git.example/config.git" || g.Revision != "master" ||
		g.ChartPath != "templates/generic" || g.ValuesPath != "apps/ut-grad/values.yaml" ||
		g.Namespace != "ut-grad-ns" || g.ArgoCDApplication != "ut-grad-zh" || g.EnvironmentID == "" {
		t.Fatalf("GitOps 六元组迁移不完整: %+v", g)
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
	if itemAfter.RepoURL != "https://git.example/config.git" || itemAfter.ValuesPath != "apps/ut-grad/values.yaml" {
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
	if _, err := appSvc.Graduate(ctx, app.ID); err == nil || !strings.Contains(err.Error(), "接管登记状态") {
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

// 缺口①前置校验：缺镜像仓库配置时毕业失败，状态不变
func TestGraduateTakeoverRequiresRegistry(t *testing.T) {
	appSvc, _, db, app, _ := graduateFixture(t)
	ctx := context.Background()
	if err := db.Model(app).Updates(map[string]any{"registry_type": "", "registry_credential_id": ""}).Error; err != nil {
		t.Fatalf("清空 registry 配置失败: %v", err)
	}
	if _, err := appSvc.Graduate(ctx, app.ID); err == nil || !strings.Contains(err.Error(), "前置校验") {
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
	item := graduateSeedItem(t, db, app.Name, "")
	binding := *app.Takeover
	if _, err := takeovers.RegisterApplication(ctx, item.ID, binding); err != nil {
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

// 部署成功自动毕业：finish Success 分支经 graduator 触发归属转移
func TestDeploySuccessAutoGraduatesTakeover(t *testing.T) {
	db := testServiceDB(t)
	creds := repository.NewRegistryCredentialRepository(db)
	appSvc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""), creds, nil, nil, nil, nil)
	appSvc.SetTakeoverRepository(repository.NewTakeoverRepository(db))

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

	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "admin", "", nil)
	var fixtureApp model.Application
	if err := db.First(&fixtureApp, "id = ?", record.ApplicationID).Error; err != nil {
		t.Fatalf("读取 fixture 应用失败: %v", err)
	}
	binding := model.TakeoverBinding{
		Status:            model.TakeoverBindingStatusRegistered,
		EnvironmentID:     model.NewUUID(),
		Namespace:         "ut-grad-ns",
		ArgoCDApplication: fixtureApp.Name + "-zh",
		RepoURL:           "https://git.example/config.git",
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
	graduateSeedItem(t, db, fixtureApp.Name, record.ApplicationID)

	deploySvc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db), repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	deploySvc.SetTakeoverGraduator(appSvc)

	deploySvc.finish(record.ID, model.DeploymentStatusSuccess, "")

	var saved model.Application
	if err := db.First(&saved, "id = ?", record.ApplicationID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if saved.Takeover != nil || saved.GitOps == nil || saved.GitOps.ArgoCDApplication != binding.ArgoCDApplication {
		t.Fatalf("部署成功应自动毕业且保留旧 ArgoCD 名: %+v", saved)
	}
}
