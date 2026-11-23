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

// TestUpdateGitRepoOptionalForGitOps 源码仓库必填口径：普通应用不允许清空；
// GitOps 托管（含毕业后纯镜像）与接管应用允许留空，部署走镜像 Tag
func TestUpdateGitRepoOptionalForGitOps(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	apps := repository.NewApplicationRepository(db)
	svc := NewApplicationService(apps, registry.NewManager("", "", "", ""), nil, nil, nil, nil, nil)

	seed := func(t *testing.T, gitRepo string, gitops *model.GitOpsBinding, takeover *model.TakeoverBinding) *model.Application {
		t.Helper()
		app := &model.Application{
			Name:      fmt.Sprintf("ut-gitrepo-%d", time.Now().UnixNano()),
			GitRepo:   gitRepo,
			CreatedBy: "ut",
			GitOps:    gitops,
			Takeover:  takeover,
		}
		if err := apps.Create(ctx, app); err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })
		return app
	}
	empty := ""

	t.Run("普通应用清空拒绝", func(t *testing.T) {
		app := seed(t, "https://git.example.com/t/a.git", nil, nil)
		if _, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty}); err == nil || !strings.Contains(err.Error(), "Git 仓库地址不能为空") {
			t.Fatalf("普通应用清空源码仓库应拒绝: %v", err)
		}
	})

	t.Run("毕业后纯镜像应用留空可保存", func(t *testing.T) {
		app := seed(t, "", &model.GitOpsBinding{
			Namespace:  "ut-ns",
			RepoURL:    "https://git.example.com/t/config.git",
			Revision:   "master",
			ChartPath:  "templates/generic",
			ValuesPath: "apps/x/values.yaml",
		}, nil)
		saved, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty})
		if err != nil {
			t.Fatalf("GitOps 纯镜像应用留空应可保存: %v", err)
		}
		if saved.GitRepo != "" {
			t.Fatalf("源码仓库应保持空: %q", saved.GitRepo)
		}
	})

	t.Run("GitOps 应用清空源码仓库放行", func(t *testing.T) {
		app := seed(t, "https://git.example.com/t/b.git", &model.GitOpsBinding{
			Namespace:  "ut-ns",
			RepoURL:    "https://git.example.com/t/config.git",
			Revision:   "master",
			ChartPath:  "templates/generic",
			ValuesPath: "apps/x/values.yaml",
		}, nil)
		saved, err := svc.Update(ctx, app.ID, UpdateApplicationInput{GitRepo: &empty})
		if err != nil || saved.GitRepo != "" {
			t.Fatalf("GitOps 应用清空源码仓库应放行: (%q, %v)", saved.GitRepo, err)
		}
	})
}
