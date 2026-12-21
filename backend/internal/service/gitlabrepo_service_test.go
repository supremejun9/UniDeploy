package service

import (
	"context"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestGitLabRepoDeleteBlocksReferencedRepos(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	repos := repository.NewGitLabRepoRepository(db)
	svc := NewGitLabRepoService(repos, repository.NewApplicationRepository(db), repository.NewApplicationGitOpsBindingRepository(db))

	seed := func(purpose, url, name string) *model.GitLabRepo {
		t.Helper()
		repo := &model.GitLabRepo{Name: name, URL: url, Token: "tok", DefaultBranch: "main", Purpose: purpose}
		if err := repos.Create(ctx, repo); err != nil {
			t.Fatalf("创建 %s 仓库失败: %v", purpose, err)
		}
		t.Cleanup(func() { _ = repos.Delete(ctx, repo.ID) })
		return repo
	}

	t.Run("模板仓被 GitOps 绑定引用时拒绝删除", func(t *testing.T) {
		repo := seed(model.GitLabRepoPurposeTemplate, "https://git.example.com/team/values.git", "ut-values-bound")
		binding := &model.ApplicationGitOpsBinding{
			ApplicationID: "11111111-2222-3333-4444-555555555555",
			EnvironmentID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			RepoURL:       "https://git.example.com/team/values",
		}
		if err := db.Create(binding).Error; err != nil {
			t.Fatalf("创建绑定失败: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

		err := svc.Delete(ctx, repo.ID)
		if errx.Code(err) != 40901 {
			t.Fatalf("期望 Conflict，实际 %v", err)
		}
	})

	t.Run("克隆凭证同 host 应用在用时拒绝删除", func(t *testing.T) {
		repo := seed(model.GitLabRepoPurposeClone, "https://gitlab.example.com/team/any", "ut-clone-bound")
		app := &model.Application{Name: "ut-clone-ref-app", GitRepo: "https://gitlab.example.com/team/src.git", CreatedBy: "ut"}
		if err := db.Create(app).Error; err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

		err := svc.Delete(ctx, repo.ID)
		if errx.Code(err) != 40901 {
			t.Fatalf("期望 Conflict，实际 %v", err)
		}
	})

	t.Run("无引用仓库可删除", func(t *testing.T) {
		repo := seed(model.GitLabRepoPurposeTemplate, "https://git.example.com/orphan/values.git", "ut-values-orphan")
		if err := svc.Delete(ctx, repo.ID); err != nil {
			t.Fatalf("无引用仓库删除失败: %v", err)
		}
		if _, err := repos.FindByID(ctx, repo.ID); err == nil || !strings.Contains(err.Error(), "not") {
			t.Fatalf("删除后应查不到仓库，实际 %v", err)
		}
	})
}
