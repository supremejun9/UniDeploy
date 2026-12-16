package service

import (
	"context"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

func (s *TakeoverService) takeoverOperationEnvironment(ctx context.Context, item *model.TakeoverItem) (*model.Environment, *argocd.Client, error) {
	if item.EnvironmentID == "" || item.ArgoCDAppName == "" || item.ArgoProject == "" || item.ArgoUID == "" || item.ArgoURL == "" {
		return nil, nil, errx.Conflict("缺少原接管环境、项目或 Application 标识，请先核对登记")
	}
	env, err := s.envRepo.FindByID(ctx, item.EnvironmentID)
	if err != nil {
		return nil, nil, err
	}
	if takeoverArgoURL(env.ArgoCDURL) != item.ArgoURL {
		return nil, nil, errx.Conflict("环境的 ArgoCD 地址已变化，保留原接管资源")
	}
	return env, argocd.NewClient(item.ArgoURL, env.ArgoCDToken), nil
}

func readBoundTakeoverApp(ctx context.Context, client *argocd.Client, item *model.TakeoverItem, env *model.Environment) (map[string]any, error) {
	live, err := client.GetApplicationInProject(ctx, item.ArgoCDAppName, item.ArgoProject)
	if err != nil {
		return nil, err
	}
	binding, _, err := verifyTakeoverApp(live, item, env)
	if err != nil {
		return nil, err
	}
	if !binding.Equal(repository.TakeoverItemBinding(item)) {
		return nil, errx.Conflict("Application 与原接管绑定不一致")
	}
	return live, nil
}

func (s *TakeoverService) takeoverGitClient(ctx context.Context, repoURL string) (*gitlab.Client, string, error) {
	repos, err := s.gitlabRepoRepo.List(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil {
		return nil, "", err
	}
	canonical := func(url string) string {
		return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(url), "/"), ".git")
	}
	for _, repo := range repos {
		if repoURL == "" || canonical(repo.URL) != canonical(repoURL) {
			continue
		}
		project, err := gitlab.ParseProjectID(repo.URL)
		if err != nil {
			return nil, "", err
		}
		return gitlab.NewClient(repo.URL, repo.Token, gitlab.WithRetries(1)), project, nil
	}
	return nil, "", errx.Conflict("未找到原模板仓库的配置与凭据，保留原接管资源")
}

func (s *TakeoverService) ConfirmItemCleanup(ctx context.Context, itemID string, user middleware.CurrentUser, reason, ip string) error {
	audit, err := newLifecycleAudit(ctx, user, model.AuditTakeoverConfirmCleanup, "takeover_item", itemID, reason, ip)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	item, err := s.takeoverRepo.FindItemByID(ctx, itemID)
	if err != nil {
		return err
	}
	if err := repository.CheckTakeoverCleanupSnapshot(item); err != nil {
		return err
	}
	env, argo, err := s.takeoverOperationEnvironment(ctx, item)
	if err != nil {
		return err
	}
	binding := item.CleanupTarget.Binding
	git, project, err := s.takeoverGitClient(ctx, binding.RepoURL)
	if err != nil {
		return err
	}
	head, err := verifyTakeoverGitAbsence(ctx, git, project, env.Name, item)
	if err != nil {
		return err
	}
	if err := verifyArgoAbsence(ctx, argo, binding.ArgoCDApplication, binding.Project); err != nil {
		return err
	}
	return s.takeoverRepo.ConfirmCleanup(ctx, item, env.Name, head, audit)
}

func verifyTakeoverGitAbsence(ctx context.Context, git *gitlab.Client, project, envName string, item *model.TakeoverItem) (string, error) {
	target := item.CleanupTarget
	paths, err := takeover.BoundAppFilePaths(envName, item.AppName, target.Binding.ValuesPath)
	if err != nil {
		return "", errx.Conflict("原模板目录不明确，保留接管记录")
	}
	for file, version := range target.FileVersions {
		if version == "" || (file != paths[0] && file != paths[1] && file != paths[2]) {
			return "", errx.Conflict("原模板文件版本快照不匹配，保留接管记录")
		}
	}
	p, err := git.GetProject(ctx, project)
	if err != nil || p.ID <= 0 || p.PathWithNamespace != project {
		return "", errx.Conflict("无法确认原模板仓库可读，保留接管记录")
	}
	projectID := strconv.Itoa(p.ID)
	if !git.HasCommit(ctx, projectID, item.GitCommitSHA) {
		return "", errx.Conflict("无法确认原接管提交仍属于此模板仓，保留接管记录")
	}
	revision := target.Binding.Revision
	branch, err := git.GetBranch(ctx, projectID, revision)
	if err != nil || branch.Name != revision || branch.Commit.ID == "" {
		return "", errx.Conflict("无法确认原模板仓分支及其提交，保留接管记录")
	}
	head := branch.Commit.ID
	if err := verifyGitTreeAbsence(ctx, git, projectID, head, path.Dir(paths[0]), paths); err != nil {
		return "", err
	}
	latest, err := git.GetBranch(ctx, projectID, revision)
	if err != nil || latest.Name != revision || latest.Commit.ID != head {
		return "", errx.Conflict("原分支已变化，请重新核验")
	}
	return head, nil
}

func verifyGitTreeAbsence(ctx context.Context, git *gitlab.Client, project, head, dir string, files []string) error {
	parent := ""
	for _, part := range strings.Split(dir, "/") {
		child := path.Join(parent, part)
		nodes, err := git.ListTreeEntries(ctx, project, parent, head)
		if err != nil {
			return errx.Conflict("无法读取原分支目录树，保留接管记录")
		}
		found := false
		for _, node := range nodes {
			if node.Path != child {
				continue
			}
			if node.Type != "tree" {
				return errx.Conflict("原模板目录已被其他文件占用，保留接管记录")
			}
			found = true
			break
		}
		if !found {
			return nil
		}
		parent = child
	}
	nodes, err := git.ListTreeEntries(ctx, project, dir, head)
	if err != nil {
		return errx.Conflict("无法读取原模板目录，保留接管记录")
	}
	for _, node := range nodes {
		for _, file := range files {
			if node.Path == file {
				return errx.Conflict("原模板文件仍存在，平台未清理：" + file)
			}
		}
	}
	return nil
}

func (s *TakeoverService) RollbackTask(ctx context.Context, taskID string) error {
	if _, err := s.takeoverRepo.FindTaskByID(ctx, taskID); err != nil {
		return err
	}
	return errx.Conflict("已暂停批量外部回滚；已有清理请在原任务明细中核验")
}
