package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// 毕业应用的漂移归因/回填解析：takeover 已清空，部署源在 (应用×环境) 绑定表或
// 主绑定 gitops，resolveDriftBackfillApp 必须按同一 ArgoCD 应用名命中
func TestResolveDriftBackfillAppGraduated(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}
	// 仅作为寻址键使用，不落库（resolve 只读 env.ID/Name）
	env := &model.Environment{ID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Name: "ut-drift-env"}

	seedApp := func(t *testing.T, gitops *model.GitOpsBinding) *model.Application {
		t.Helper()
		fixtureSeq++
		app := &model.Application{
			Name:      fmt.Sprintf("ut-drift-app-%d", fixtureSeq),
			GitRepo:   "https://git.example.com/team/ut-drift.git",
			CreatedBy: "ut",
			GitOps:    gitops,
		}
		if err := db.Create(app).Error; err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(app) })
		return app
	}

	t.Run("毕业应用按环境绑定行的 argocd_application 命中", func(t *testing.T) {
		app := seedApp(t, nil)
		row := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     env.ID,
			RepoURL:           "https://git.example.com/team/values.git",
			ArgoCDApplication: "legacy-grad-name",
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("创建绑定行失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(row) })

		got, err := svc.resolveDriftBackfillApp(ctx, env, "legacy-grad-name")
		if err != nil {
			t.Fatalf("解析失败: %v", err)
		}
		if got == nil || got.ID != app.ID {
			t.Fatalf("毕业应用应经绑定行命中, got %v", got)
		}
	})

	t.Run("毕业应用按绑定行规范名命中", func(t *testing.T) {
		app := seedApp(t, nil)
		row := &model.ApplicationGitOpsBinding{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			RepoURL:       "https://git.example.com/team/values.git",
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("创建绑定行失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(row) })

		got, err := svc.resolveDriftBackfillApp(ctx, env, ArgoCDApplicationName(app.Name, env.Name))
		if err != nil {
			t.Fatalf("解析失败: %v", err)
		}
		if got == nil || got.ID != app.ID {
			t.Fatalf("毕业应用应经绑定行规范名命中, got %v", got)
		}
	})

	t.Run("自建绑定应用按 gitops 绑定行自定义 ArgoCD 名命中", func(t *testing.T) {
		app := seedApp(t, nil)
		row := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     env.ID,
			RepoURL:           "https://git.example.com/team/values.git",
			ArgoCDApplication: "main-argo-name",
			Origin:            model.GitOpsOriginCreated,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("创建绑定行失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(row) })
		got, err := svc.resolveDriftBackfillApp(ctx, env, "main-argo-name")
		if err != nil {
			t.Fatalf("解析失败: %v", err)
		}
		if got == nil || got.ID != app.ID {
			t.Fatalf("主绑定应用应命中, got %v", got)
		}
	})

	t.Run("无关应用返回 nil 不报错", func(t *testing.T) {
		got, err := svc.resolveDriftBackfillApp(ctx, env, "totally-unmanaged-app")
		if err != nil {
			t.Fatalf("非管辖漂移不应报错: %v", err)
		}
		if got != nil {
			t.Fatalf("非管辖漂移应返回 nil, got %v", got)
		}
	})
}
