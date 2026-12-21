package repository

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// 删除保护回归：环境级构建配置（application_build_configs）可脱离应用级
// build_template_id 独立引用模板，任一处绑定都应计为引用
func TestBuildTemplateCountBoundApplicationsIncludesEnvConfigs(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	repo := NewBuildTemplateRepository(db)

	app := &model.Application{Name: "ut-bt-env-app", GitRepo: "https://git.example.com/team/app", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	const templateID = "ut-bt-env-template"
	n, err := repo.CountBoundApplications(ctx, templateID)
	if err != nil {
		t.Fatalf("统计引用失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("无绑定期望 0，实际 %d", n)
	}

	cfg := &model.ApplicationBuildConfig{ApplicationID: app.ID, EnvironmentID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", BuildTemplateID: templateID}
	if err := db.Create(cfg).Error; err != nil {
		t.Fatalf("创建环境级构建配置失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(cfg) })

	n, err = repo.CountBoundApplications(ctx, templateID)
	if err != nil {
		t.Fatalf("统计引用失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("环境级绑定应计为 1，实际 %d", n)
	}
}
