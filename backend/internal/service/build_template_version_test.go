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
)

// P1-14 模板版本快照与钉住：
// 模板升级出新版本不改变已钉住应用解析结果；旧客户端未携带版本保存保留既有钉住；
// 显式版本可升级/降级（参数按对应版本 schema 校验），不存在的版本拒绝
func TestBuildTemplateVersionSnapshotPinAndUpgrade(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	tmplRepo := repository.NewBuildTemplateRepository(db)
	tmplSvc := NewBuildTemplateService(tmplRepo)
	appsRepo := repository.NewApplicationRepository(db)
	appSvc := NewApplicationService(appsRepo, registry.NewManager("", "", "", ""), nil, repository.NewEnvironmentRepository(db), nil, nil, nil)
	appSvc.SetBuildTemplateRepository(tmplRepo)
	appSvc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))

	suffix := time.Now().UnixNano()
	v1 := "ARG SERVER_PORT=8080\nFROM alpine\nENV SERVER_PORT=${SERVER_PORT}"
	tmpl, err := tmplSvc.Create(ctx, SaveBuildTemplateInput{
		Name:         fmt.Sprintf("ut-btver-%d", suffix),
		Content:      v1,
		ParamsSchema: []model.BuildTemplateParam{{Name: "SERVER_PORT", Default: "8080"}},
	}, "ut")
	if err != nil {
		t.Fatalf("创建模板失败: %v", err)
	}
	app := &model.Application{Name: fmt.Sprintf("ut-btver-app-%d", suffix), CreatedBy: "ut"}
	env := &model.Environment{Name: fmt.Sprintf("ut-btver-env-%d", suffix)}
	t.Cleanup(func() {
		db.Unscoped().Where("template_id = ?", tmpl.ID).Delete(&model.BuildTemplateVersion{})
		db.Unscoped().Delete(&model.BuildTemplate{}, "id = ?", tmpl.ID)
		if app.ID != "" {
			db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID)
			db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationBuildConfig{})
		}
		if env.ID != "" {
			db.Unscoped().Delete(env)
		}
	})
	if tmpl.Version != 1 {
		t.Fatalf("新建模板版本应为 1，实际 %d", tmpl.Version)
	}
	versions, err := tmplSvc.ListVersions(ctx, tmpl.ID)
	if err != nil || len(versions) != 1 || versions[0].Version != 1 || versions[0].Content != v1 {
		t.Fatalf("新建模板应落 v1 快照: %+v, %v", versions, err)
	}

	// 新绑定 template 应用：版本 0 保存后解析当前版本并钉住 v1
	app.DockerfileSource = model.DockerfileSourceTemplate
	app.BuildTemplateID = tmpl.ID
	app.BuildTemplateParams = map[string]string{"SERVER_PORT": "9090"}
	if err := appSvc.validateDockerfileSource(ctx, app); err != nil {
		t.Fatalf("模板校验应通过: %v", err)
	}
	if app.BuildTemplateVersion != 1 {
		t.Fatalf("新绑定应钉住当前版本 1，实际 %d", app.BuildTemplateVersion)
	}
	if err := appsRepo.Create(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	// 模板升级 v2：新增参数与正文变更
	v2 := v1 + "\nARG JAVA_OPTS\nENV JAVA_OPTS=${JAVA_OPTS}"
	v2Params := []model.BuildTemplateParam{{Name: "SERVER_PORT", Default: "8080"}, {Name: "JAVA_OPTS"}}
	updated, err := tmplSvc.Update(ctx, tmpl.ID, UpdateBuildTemplateInput{Content: &v2, ParamsSchema: &v2Params})
	if err != nil {
		t.Fatalf("模板升级失败: %v", err)
	}
	if updated.Version != 2 {
		t.Fatalf("内容/参数变更应升至 v2，实际 %d", updated.Version)
	}
	versions, err = tmplSvc.ListVersions(ctx, tmpl.ID)
	if err != nil || len(versions) != 2 || versions[0].Version != 2 || versions[0].Content != v2 || versions[1].Version != 1 || versions[1].Content != v1 {
		t.Fatalf("版本历史应保留 v1/v2 快照: %+v, %v", versions, err)
	}
	// 已钉住 v1 的应用解析结果不受 v2 影响
	pinned, err := resolveBuildTemplate(ctx, tmplRepo, tmpl.ID, app.BuildTemplateVersion)
	if err != nil {
		t.Fatalf("解析钉住版本失败: %v", err)
	}
	if pinned.Version != 1 || pinned.Content != v1 {
		t.Fatalf("钉住 v1 应用应解析 v1 快照，实际 version=%d content=%q", pinned.Version, pinned.Content)
	}
	if args, err := ResolveTemplateParams(pinned, app.BuildTemplateParams); err != nil || args["SERVER_PORT"] != "9090" {
		t.Fatalf("按 v1 schema 解析参数失败: %v, %v", args, err)
	}
	// 下拉选项附带各版本 schema，供前端按钉住版本渲染参数表单
	opts, err := tmplSvc.ListOptions(ctx)
	if err != nil {
		t.Fatalf("选项查询失败: %v", err)
	}
	foundOpt := false
	for _, opt := range opts {
		if opt.ID != tmpl.ID {
			continue
		}
		foundOpt = true
		if len(opt.Versions) != 2 {
			t.Fatalf("选项应带 2 个版本快照: %+v", opt.Versions)
		}
		for _, v := range opt.Versions {
			switch v.Version {
			case 1:
				if len(v.ParamsSchema) != 1 || v.ParamsSchema[0].Name != "SERVER_PORT" {
					t.Fatalf("v1 参数 schema 不符: %+v", v.ParamsSchema)
				}
			case 2:
				if len(v.ParamsSchema) != 2 {
					t.Fatalf("v2 参数 schema 不符: %+v", v.ParamsSchema)
				}
			}
		}
	}
	if !foundOpt {
		t.Fatal("选项未包含新建模板")
	}

	// 环境级显式升级到 v2（参数按 v2 schema 校验）
	cfg, err := appSvc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource:     model.DockerfileSourceTemplate,
		BuildTemplateID:      tmpl.ID,
		BuildTemplateVersion: 2,
		BuildTemplateParams:  map[string]string{"SERVER_PORT": "9091", "JAVA_OPTS": "-Xmx1g"},
	}, "ut")
	if err != nil {
		t.Fatalf("显式升级 v2 保存失败: %v", err)
	}
	if cfg.BuildTemplateVersion != 2 {
		t.Fatalf("保存返回版本应为 2，实际 %d", cfg.BuildTemplateVersion)
	}

	// 模板继续升级 v3；旧客户端（未携带版本=0）同模板保存应保留既有钉住 v2，不得静默跟随最新
	v3 := v2 + "\nENV V3=1"
	if _, err := tmplSvc.Update(ctx, tmpl.ID, UpdateBuildTemplateInput{Content: &v3}); err != nil {
		t.Fatalf("模板升级 v3 失败: %v", err)
	}
	cfgKeep, err := appSvc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource:    model.DockerfileSourceTemplate,
		BuildTemplateID:     tmpl.ID,
		BuildTemplateParams: map[string]string{"SERVER_PORT": "9092", "JAVA_OPTS": "-Xmx2g"},
	}, "ut")
	if err != nil {
		t.Fatalf("旧客户端保存失败: %v", err)
	}
	if cfgKeep.BuildTemplateVersion != 2 {
		t.Fatalf("未携带版本保存应保留钉住 v2，实际 %d", cfgKeep.BuildTemplateVersion)
	}
	got, err := appSvc.GetBuildConfig(ctx, app.ID, env.ID)
	if err != nil || got.BuildTemplateVersion != 2 {
		t.Fatalf("读取配置版本应为 2: %+v, %v", got, err)
	}
	if p2, err := resolveBuildTemplate(ctx, tmplRepo, tmpl.ID, cfgKeep.BuildTemplateVersion); err != nil || p2.Content != v2 {
		t.Fatalf("钉住 v2 应解析 v2 快照: %v, %v", p2, err)
	}

	// 显式升级 v3
	cfg3, err := appSvc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource:     model.DockerfileSourceTemplate,
		BuildTemplateID:      tmpl.ID,
		BuildTemplateVersion: 3,
		BuildTemplateParams:  map[string]string{"SERVER_PORT": "9093", "JAVA_OPTS": "-Xmx3g"},
	}, "ut")
	if err != nil || cfg3.BuildTemplateVersion != 3 {
		t.Fatalf("显式升级 v3 失败: %+v, %v", cfg3, err)
	}
	// 显式降级回 v1：仅按 v1 schema 提供参数即通过（v2 新增参数不应要求）
	cfgDown, err := appSvc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource:     model.DockerfileSourceTemplate,
		BuildTemplateID:      tmpl.ID,
		BuildTemplateVersion: 1,
		BuildTemplateParams:  map[string]string{"SERVER_PORT": "9094"},
	}, "ut")
	if err != nil || cfgDown.BuildTemplateVersion != 1 {
		t.Fatalf("显式降级 v1 失败: %+v, %v", cfgDown, err)
	}
	if p1, err := resolveBuildTemplate(ctx, tmplRepo, tmpl.ID, 1); err != nil || p1.Content != v1 {
		t.Fatalf("钉住 v1 应解析 v1 快照: %v, %v", p1, err)
	}
	// 不存在的版本拒绝
	if _, err := appSvc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource:     model.DockerfileSourceTemplate,
		BuildTemplateID:      tmpl.ID,
		BuildTemplateVersion: 99,
		BuildTemplateParams:  map[string]string{"SERVER_PORT": "9094"},
	}, "ut"); err == nil || !strings.Contains(err.Error(), "版本不存在") {
		t.Fatalf("不存在版本应拒绝: %v", err)
	}
	// 新绑定（另一应用）版本 0 仍钉当前最新 v3
	newApp := &model.Application{
		DockerfileSource:    model.DockerfileSourceTemplate,
		BuildTemplateID:     tmpl.ID,
		BuildTemplateParams: map[string]string{"SERVER_PORT": "9095", "JAVA_OPTS": "-Xmx4g"},
	}
	if err := appSvc.validateDockerfileSource(ctx, newApp); err != nil {
		t.Fatalf("新应用模板校验失败: %v", err)
	}
	if newApp.BuildTemplateVersion != 3 {
		t.Fatalf("新绑定应钉当前最新 v3，实际 %d", newApp.BuildTemplateVersion)
	}
}
