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

// 应用 Dockerfile 三选一保存期校验：repo 归一化清空托管字段、
// template 前置拦截参数错误、inline 内容兜底校验
func TestValidateDockerfileSource(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	tmplRepo := repository.NewBuildTemplateRepository(db)
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""), nil, nil, nil, nil, nil)
	svc.SetBuildTemplateRepository(tmplRepo)

	tmpl := &model.BuildTemplate{
		Name:     fmt.Sprintf("ut-dfsrc-%d", time.Now().UnixNano()),
		Content:  "ARG BUILD_COMMAND\nARG SERVER_PORT\nFROM alpine\nRUN sh -c \"${BUILD_COMMAND}\"\nARG SERVER_PORT=8080",
		Category: "test",
		ParamsSchema: []model.BuildTemplateParam{
			{Name: "BUILD_COMMAND", Required: true},
			{Name: "SERVER_PORT", Default: "8080"},
		},
	}
	if err := tmplRepo.Create(ctx, tmpl); err != nil {
		t.Fatalf("创建模板失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Where("id = ?", tmpl.ID).Delete(&model.BuildTemplate{}) })

	t.Run("repo 归一化并清空托管字段", func(t *testing.T) {
		app := &model.Application{DockerfileSource: "", DockerfilePath: "/Dockerfile", BuildTemplateID: "stale", DockerfileInline: "FROM stale"}
		if err := svc.validateDockerfileSource(ctx, app); err != nil {
			t.Fatalf("repo 模式应通过: %v", err)
		}
		if app.DockerfileSource != model.DockerfileSourceRepo || app.BuildTemplateID != "" || app.DockerfileInline != "" || app.BuildTemplateParams == nil || len(app.BuildTemplateParams) != 0 {
			t.Fatalf("repo 模式应清空托管字段（params 归一化空 map）: %+v", app)
		}
	})
	t.Run("repo 空路径归一化默认值", func(t *testing.T) {
		app := &model.Application{DockerfileSource: "repo"}
		if err := svc.validateDockerfileSource(ctx, app); err != nil {
			t.Fatalf("空路径应归一化而非拒绝: %v", err)
		}
		if app.DockerfilePath != "/Dockerfile" {
			t.Fatalf("空路径应回退 /Dockerfile: %q", app.DockerfilePath)
		}
	})
	t.Run("template 合法参数通过", func(t *testing.T) {
		app := &model.Application{
			DockerfileSource:    model.DockerfileSourceTemplate,
			BuildTemplateID:     tmpl.ID,
			BuildTemplateParams: map[string]string{"BUILD_COMMAND": "mvn package"},
			DockerfileInline:    "FROM stale",
		}
		if err := svc.validateDockerfileSource(ctx, app); err != nil {
			t.Fatalf("template 模式应通过: %v", err)
		}
		if app.DockerfileInline != "" {
			t.Fatal("template 模式应清空 inline 内容")
		}
	})
	t.Run("template 必填缺失拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceTemplate, BuildTemplateID: tmpl.ID}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("必填参数缺失应拒绝")
		}
	})
	t.Run("template 不存在拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceTemplate, BuildTemplateID: "no-such-template"}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("模板不存在应拒绝")
		}
	})
	t.Run("template 未选模板拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceTemplate}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("未选择模板应拒绝")
		}
	})
	t.Run("template 未装配拒绝", func(t *testing.T) {
		bare := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""), nil, nil, nil, nil, nil)
		app := &model.Application{DockerfileSource: model.DockerfileSourceTemplate, BuildTemplateID: tmpl.ID}
		if err := bare.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("模板库未装配应拒绝")
		}
	})
	t.Run("inline 合法内容通过", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceInline, DockerfileInline: "FROM alpine\nRUN echo hi", BuildTemplateID: "stale"}
		if err := svc.validateDockerfileSource(ctx, app); err != nil {
			t.Fatalf("inline 模式应通过: %v", err)
		}
		if app.BuildTemplateID != "" || app.BuildTemplateParams == nil || len(app.BuildTemplateParams) != 0 {
			t.Fatal("inline 模式应清空模板字段（params 归一化空 map）")
		}
	})
	t.Run("inline 空内容拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceInline, DockerfileInline: "  "}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("空 inline 内容应拒绝")
		}
	})
	t.Run("inline 缺 FROM 拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: model.DockerfileSourceInline, DockerfileInline: "RUN echo hi"}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("缺 FROM 应拒绝")
		}
	})
	t.Run("非法来源拒绝", func(t *testing.T) {
		app := &model.Application{DockerfileSource: "git"}
		if err := svc.validateDockerfileSource(ctx, app); err == nil {
			t.Fatal("非法来源应拒绝")
		}
	})
}

// 回归（接管登记实踩 23502）：未设置模板参数的新建路径（如接管登记）也须落库为空 map
func TestCreateApplicationWithoutBuildTemplateParams(t *testing.T) {
	db := testServiceDB(t)
	app := &model.Application{
		Name:      fmt.Sprintf("ut-dfnil-%d", time.Now().UnixNano()),
		CreatedBy: "admin",
		Takeover:  &model.TakeoverBinding{Status: model.TakeoverBindingStatusRegistered},
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("未设置模板参数的应用应可创建: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID) })
	var saved model.Application
	if err := db.First(&saved, "id = ?", app.ID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if saved.BuildTemplateParams == nil || len(saved.BuildTemplateParams) != 0 {
		t.Fatalf("模板参数应落库为空 map: %#v", saved.BuildTemplateParams)
	}
}

// 回归（UAT 实踩 23502）：Dockerfile 三选一切换经环境构建配置保存归一化后的
// params 为空 map 而非 nil，否则 build_template_params NOT NULL 约束炸 500；
// 且仅目标环境生效，其他环境仍回退应用级初始值
func TestSaveBuildConfigInlinePersistsNormalizedParams(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	apps := repository.NewApplicationRepository(db)
	app := &model.Application{
		Name:                fmt.Sprintf("ut-dfupd-%d", time.Now().UnixNano()),
		CreatedBy:           "admin",
		DockerfileSource:    model.DockerfileSourceRepo,
		BuildTemplateParams: map[string]string{},
	}
	if err := apps.Create(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID) })
	env := &model.Environment{Name: "ut-dfupd-env"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(env) })
	otherEnv := &model.Environment{Name: "ut-dfupd-other"}
	if err := db.Create(otherEnv).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(otherEnv) })

	svc := NewApplicationService(apps, registry.NewManager("", "", "", ""), nil, repository.NewEnvironmentRepository(db), nil, nil, nil)
	svc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))
	inline := "FROM alpine\nRUN echo hi"
	if _, err := svc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource: model.DockerfileSourceInline,
		DockerfileInline: inline,
	}, "admin"); err != nil {
		t.Fatalf("切换 inline 保存失败: %v", err)
	}
	saved, err := repository.NewApplicationBuildConfigRepository(db).Find(ctx, app.ID, env.ID)
	if err != nil || saved == nil {
		t.Fatalf("环境构建配置未落库: %v", err)
	}
	if saved.DockerfileSource != model.DockerfileSourceInline || saved.DockerfileInline != inline ||
		saved.BuildTemplateID != "" || len(saved.BuildTemplateParams) != 0 {
		t.Fatalf("inline 切换落库不符合归一化预期: %+v", saved)
	}
	other, err := svc.GetBuildConfig(ctx, app.ID, otherEnv.ID)
	if err != nil || !other.Inherited || other.DockerfileSource != model.DockerfileSourceRepo {
		t.Fatalf("其他环境应回退应用级初始值: %+v, %v", other, err)
	}
}

// inline 参数（0072）随环境构建配置保存：非空值落库、未知 ARG 键保存即拒
func TestSaveBuildConfigInlineParamsPersistAndValidate(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	apps := repository.NewApplicationRepository(db)
	app := &model.Application{
		Name:                fmt.Sprintf("ut-ilprm-%d", time.Now().UnixNano()),
		CreatedBy:           "admin",
		DockerfileSource:    model.DockerfileSourceRepo,
		BuildTemplateParams: map[string]string{},
	}
	if err := apps.Create(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID) })
	env := &model.Environment{Name: "ut-ilprm-env"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(env) })
	svc := NewApplicationService(apps, registry.NewManager("", "", "", ""), nil, repository.NewEnvironmentRepository(db), nil, nil, nil)
	svc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))
	repo := repository.NewApplicationBuildConfigRepository(db)

	// 未知 ARG 键：保存即拒（防误配静默不生效）
	_, err := svc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource: model.DockerfileSourceInline,
		DockerfileInline: "ARG NPM_REGISTRY\nFROM alpine",
		InlineParams:     map[string]string{"NOT_DECLARED": "x"},
	}, "admin")
	if err == nil || !strings.Contains(err.Error(), "未在 Dockerfile 声明") {
		t.Fatalf("未知 ARG 键应保存即拒: %v", err)
	}

	inline := "ARG NPM_REGISTRY=https://registry.npmmirror.com\nFROM alpine\nRUN echo hi"
	if _, err := svc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource: model.DockerfileSourceInline,
		DockerfileInline: inline,
		InlineParams:     map[string]string{"NPM_REGISTRY": "https://npm.bitv-ex.com", "EMPTY": "  "},
	}, "admin"); err != nil {
		t.Fatalf("合法 inline 参数保存失败: %v", err)
	}
	saved, err := repo.Find(ctx, app.ID, env.ID)
	if err != nil || saved == nil {
		t.Fatalf("环境构建配置未落库: %v", err)
	}
	if saved.InlineParams["NPM_REGISTRY"] != "https://npm.bitv-ex.com" {
		t.Fatalf("inline 参数应落库: %#v", saved.InlineParams)
	}
	if _, has := saved.InlineParams["EMPTY"]; has {
		t.Fatalf("空值不应落库（空=ARG 默认值生效）: %#v", saved.InlineParams)
	}

	// Dockerfile 与参数解耦更新：改内容重存后参数仍在
	if _, err := svc.SaveBuildConfig(ctx, app.ID, env.ID, SaveApplicationBuildConfig{
		DockerfileSource: model.DockerfileSourceInline,
		DockerfileInline: inline + "\nRUN echo v2",
		InlineParams:     map[string]string{"NPM_REGISTRY": "https://npm.bitv-ex.com"},
	}, "admin"); err != nil {
		t.Fatalf("重存失败: %v", err)
	}
	saved2, err := repo.Find(ctx, app.ID, env.ID)
	if err != nil || saved2 == nil || saved2.InlineParams["NPM_REGISTRY"] == "" {
		t.Fatalf("重存后参数应保留: %#v, %v", saved2, err)
	}
}
