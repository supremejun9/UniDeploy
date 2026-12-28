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

// TestUpdateGitRepoOptionalForGitOps 源码仓库必填口径：未绑定 GitOps 的普通应用不允许清空；
// 已绑定 GitOps（含存量导入纯镜像）应用允许留空，部署走镜像 Tag。
func TestUpdateGitRepoOptionalForGitOps(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	apps := repository.NewApplicationRepository(db)
	bindings := repository.NewApplicationGitOpsBindingRepository(db)
	svc := NewApplicationService(apps, registry.NewManager("", "", "", ""), nil, nil, nil, nil, nil)
	svc.SetGitOpsBindingRepo(bindings)

	seed := func(t *testing.T, gitRepo string, withBinding bool) *model.Application {
		t.Helper()
		app := &model.Application{
			Name:      fmt.Sprintf("ut-gitrepo-%d", time.Now().UnixNano()),
			GitRepo:   gitRepo,
			CreatedBy: "ut",
		}
		if err := apps.Create(ctx, app); err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
		if withBinding {
			row := &model.ApplicationGitOpsBinding{
				ApplicationID: app.ID,
				EnvironmentID: model.NewUUID(),
				Namespace:     "ut-ns",
				RepoURL:       "https://git.example.com/t/config.git",
				Revision:      "master",
				KustomizePath: "envs/dev/" + app.Name,
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("创建 GitOps 绑定失败: %v", err)
			}
		}
		t.Cleanup(func() {
			db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
			db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		})
		return app
	}
	empty := ""

	t.Run("普通应用清空拒绝", func(t *testing.T) {
		app := seed(t, "https://git.example.com/t/a.git", false)
		if _, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty}); err == nil || !strings.Contains(err.Error(), "Git 仓库地址不能为空") {
			t.Fatalf("普通应用清空源码仓库应拒绝: %v", err)
		}
	})

	t.Run("纯镜像导入应用留空可保存", func(t *testing.T) {
		app := seed(t, "", true)
		saved, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty})
		if err != nil {
			t.Fatalf("GitOps 纯镜像应用留空应可保存: %v", err)
		}
		if saved.GitRepo != "" {
			t.Fatalf("源码仓库应保持空: %q", saved.GitRepo)
		}
	})

	t.Run("GitOps 应用清空源码仓库放行", func(t *testing.T) {
		app := seed(t, "https://git.example.com/t/b.git", true)
		saved, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty})
		if err != nil {
			t.Fatalf("GitOps 应用清空源码仓库应放行: %v", err)
		}
		if saved.GitRepo != "" {
			t.Fatalf("源码仓库应为空, 实际: %q", saved.GitRepo)
		}
	})
}
