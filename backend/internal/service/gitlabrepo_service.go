package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/takeover/seedcharts"
	"github.com/unideploy/unideploy/pkg/errx"
)

// GitLabRepoService GitLab 仓库配置管理（模板仓等用途的接入配置）
type GitLabRepoService struct {
	repos             *repository.GitLabRepoRepository
	apps              *repository.ApplicationRepository
	bindings          *repository.ApplicationGitOpsBindingRepository
	gitOpsLocker      gitops.Locker
	onTemplatesSynced func()
}

func NewGitLabRepoService(repos *repository.GitLabRepoRepository, apps *repository.ApplicationRepository, bindings *repository.ApplicationGitOpsBindingRepository) *GitLabRepoService {
	return &GitLabRepoService{repos: repos, apps: apps, bindings: bindings}
}

func (s *GitLabRepoService) SetGitOpsLocker(l gitops.Locker) { s.gitOpsLocker = l }

func (s *GitLabRepoService) SetOnTemplatesSynced(f func()) { s.onTemplatesSynced = f }

// List 仓库列表（Token 不回显，model json:"-" 天然脱敏）
func (s *GitLabRepoService) List(ctx context.Context) ([]model.GitLabRepo, error) {
	return s.repos.List(ctx, "")
}

type SaveGitLabRepoInput struct {
	Name          string
	URL           string
	Token         string
	DefaultBranch string
	Purpose       string
}

// validateGitLabRepoInput 创建/更新共用的字段校验
func validateGitLabRepoInput(in SaveGitLabRepoInput) error {
	if in.Name == "" {
		return errx.Validation("仓库名称不能为空")
	}
	if in.URL == "" {
		return errx.Validation("仓库地址不能为空")
	}
	projectID, err := gitlab.ParseProjectID(in.URL)
	if err != nil {
		return errx.Validation("仓库地址非法: " + err.Error())
	}
	if projectID == "" {
		return errx.Validation("仓库地址缺少项目路径（如 gitlab.example.com/team/repo.git）")
	}
	if in.Purpose == "" {
		return errx.Validation("仓库用途不能为空")
	}
	if in.Purpose != model.GitLabRepoPurposeTemplate && in.Purpose != model.GitLabRepoPurposeClone {
		return errx.Validation("不支持的仓库用途（可选 template=应用模板仓、clone=代码克隆凭证）")
	}
	return nil
}

// Create 创建仓库配置（Token 加密由 model 钩子完成）
func (s *GitLabRepoService) Create(ctx context.Context, in SaveGitLabRepoInput) (*model.GitLabRepo, error) {
	in.Name = trim(in.Name)
	in.URL = trim(in.URL)
	in.Token = trim(in.Token)
	in.DefaultBranch = trim(in.DefaultBranch)
	if in.Token == "" {
		return nil, errx.Validation("访问 Token 不能为空")
	}
	if in.DefaultBranch == "" {
		in.DefaultBranch = "main"
	}
	if err := validateGitLabRepoInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.repos.ExistsByName(ctx, in.Name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("仓库名称已存在: " + in.Name)
	}
	repo := &model.GitLabRepo{
		Name:          in.Name,
		URL:           in.URL,
		Token:         in.Token,
		DefaultBranch: in.DefaultBranch,
		Purpose:       in.Purpose,
	}
	if err := s.repos.Create(ctx, repo); err != nil {
		return nil, err
	}
	return repo, nil
}

// Update 更新仓库配置（Token 留空表示沿用已保存值）
func (s *GitLabRepoService) Update(ctx context.Context, id string, in SaveGitLabRepoInput) (*model.GitLabRepo, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("仓库不存在")
	}
	repo, err := s.repos.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return nil, errx.NotFound("仓库不存在")
		}
		return nil, err
	}
	in.Name = trim(in.Name)
	in.URL = trim(in.URL)
	in.DefaultBranch = trim(in.DefaultBranch)
	if in.DefaultBranch == "" {
		in.DefaultBranch = "main"
	}
	if err := validateGitLabRepoInput(in); err != nil {
		return nil, err
	}
	if exists, err := s.repos.ExistsByName(ctx, in.Name, id); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("仓库名称已存在: " + in.Name)
	}
	// 修改仓库地址或用途前检查是否仍被应用/绑定引用，避免孤立现存应用的 GitOps/接管/克隆引用
	if canonicalRepoURL(in.URL) != canonicalRepoURL(repo.URL) || in.Purpose != repo.Purpose {
		if err := s.ensureNotReferenced(ctx, repo); err != nil {
			return nil, err
		}
	}
	repo.Name = in.Name
	repo.URL = in.URL
	repo.DefaultBranch = in.DefaultBranch
	repo.Purpose = in.Purpose
	if trim(in.Token) != "" {
		repo.Token = trim(in.Token)
	}
	if err := s.repos.Update(ctx, repo); err != nil {
		return nil, err
	}
	return repo, nil
}

// Delete 删除仓库配置
// Delete 删除仓库配置；仍被引用时拒绝：
//   - 模板仓：应用 GitOps 绑定的 repo_url（归一化后）指向该仓库
//   - 克隆凭证：应用源码仓库 host 与该 GitLab 实例相同（凭证按实例匹配）
func (s *GitLabRepoService) Delete(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return errx.NotFound("仓库不存在")
	}
	repo, err := s.repos.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return errx.NotFound("仓库不存在")
		}
		return err
	}
	if err := s.ensureNotReferenced(ctx, repo); err != nil {
		return err
	}
	if err := s.repos.Delete(ctx, id); err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return errx.NotFound("仓库不存在")
		}
		return err
	}
	return nil
}

func canonicalRepoURL(v string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(v), "/"), ".git")
}

func (s *GitLabRepoService) ensureNotReferenced(ctx context.Context, repo *model.GitLabRepo) error {
	if repo.Purpose == model.GitLabRepoPurposeTemplate {
		target := canonicalRepoURL(repo.URL)
		if s.bindings != nil {
			urls, err := s.bindings.ListRepoURLs(ctx)
			if err != nil {
				return err
			}
			for _, u := range urls {
				if canonicalRepoURL(u) == target {
					return errx.Conflict("该模板仓仍被应用的部署配置绑定，请先解除相关应用的环境绑定后再修改或删除")
				}
			}
		}
		if s.apps != nil {
			appURLs, err := s.apps.ListTemplateRepoURLs(ctx)
			if err != nil {
				return err
			}
			for _, u := range appURLs {
				if canonicalRepoURL(u) == target {
					return errx.Conflict("该模板仓仍被应用的 GitOps 或接管配置引用，请先解除关联后再修改或删除")
				}
			}
		}
		return nil
	}
	// 克隆凭证按 GitLab 实例（host）匹配，不看具体项目路径
	urls, err := s.apps.ListGitRepos(ctx)
	if err != nil {
		return err
	}
	host := gitRepoHost(repo.URL)
	for _, u := range urls {
		if gitRepoHost(u) == host {
			return errx.Conflict("该 GitLab 实例的克隆凭证仍被应用源码仓库使用，请先更换相关应用的克隆凭证后再修改或删除")
		}
	}
	return nil
}

// Test 测试仓库连通性与 Token 有效性（使用已保存配置）
func (s *GitLabRepoService) Test(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return errx.NotFound("仓库不存在")
	}
	repo, err := s.repos.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return errx.NotFound("仓库不存在")
		}
		return err
	}
	client := gitlab.NewClient(repo.URL, repo.Token)
	// clone 凭证是只读 Token，GET /user 会 403（权限不足以查用户信息），
	// 改按 git 协议验证真实克隆路径（info/refs 协商）；template 仍查 /user 验证写权限载体
	if repo.Purpose == model.GitLabRepoPurposeClone {
		if err := client.TestCloneAccess(ctx, repo.URL); err != nil {
			return errx.Validation("GitLab 克隆权限验证失败: " + err.Error())
		}
		return nil
	}
	if err := client.TestConnection(ctx); err != nil {
		return errx.Validation("GitLab 连接失败: " + err.Error())
	}
	return nil
}

// SyncBuiltinTemplatesResult 一键同步内置通用 Helm 模板到 GitLab 模板仓的执行结果
type SyncBuiltinTemplatesResult struct {
	Branch       string   `json:"branch"`
	CommitID     string   `json:"commit_id,omitempty"`
	Templates    []string `json:"templates"`
	FilesChecked int      `json:"files_checked"`
	FilesCreated int      `json:"files_created"`
	FilesUpdated int      `json:"files_updated"`
	UpToDate     bool     `json:"up_to_date"`
}

// SyncBuiltinTemplates 将平台内置的 4 套通用 Helm 模板（java-springboot / go-generic /
// node-generic / generic）单次原子提交到指定 GitLab 模板仓，并主动失效本地 Chart 缓存。
func (s *GitLabRepoService) SyncBuiltinTemplates(ctx context.Context, id, operator string) (*SyncBuiltinTemplatesResult, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("仓库不存在")
	}
	repo, err := s.repos.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, model.ErrGitLabRepoNotFound) {
			return nil, errx.NotFound("仓库不存在")
		}
		return nil, err
	}
	if repo.Purpose != model.GitLabRepoPurposeTemplate {
		return nil, errx.Validation("仅应用模板仓（purpose=template）支持同步内置 Helm 模板")
	}
	projectID, err := gitlab.ParseProjectID(repo.URL)
	if err != nil || projectID == "" {
		return nil, errx.Validation("模板仓地址非法，无法解析项目路径")
	}
	files, names, err := seedcharts.RenderAll()
	if err != nil {
		return nil, errx.InternalDetail("加载内置 Helm 模板失败: ", err)
	}

	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, repo.URL)
	if err != nil {
		return nil, err
	}
	defer release()

	client := gitlab.NewClient(repo.URL, repo.Token)
	branch := strings.TrimSpace(repo.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	if _, err := client.GetBranch(lockCtx, projectID, branch); err != nil {
		return nil, valuesGitError(err)
	}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	actions := make([]gitlab.CommitAction, 0, len(paths))
	created, updated := 0, 0
	for _, p := range paths {
		want := files[p]
		existing, gerr := client.GetFile(lockCtx, projectID, p, branch)
		switch {
		case gerr == nil:
			cur, derr := existing.DecodedContent()
			if derr == nil && cur == want {
				continue
			}
			actions = append(actions, gitlab.CommitAction{
				Action:       "update",
				FilePath:     p,
				Content:      want,
				LastCommitID: existing.LastCommitID,
			})
			updated++
		case errors.Is(gerr, gitlab.ErrNotFound):
			actions = append(actions, gitlab.CommitAction{
				Action:   "create",
				FilePath: p,
				Content:  want,
			})
			created++
		default:
			return nil, valuesGitError(gerr)
		}
	}

	out := &SyncBuiltinTemplatesResult{
		Branch:       branch,
		Templates:    names,
		FilesChecked: len(paths),
		FilesCreated: created,
		FilesUpdated: updated,
	}
	if len(actions) == 0 {
		out.UpToDate = true
		if s.onTemplatesSynced != nil {
			s.onTemplatesSynced()
		}
		return out, nil
	}

	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "unknown"
	}
	msg := fmt.Sprintf("chore(templates): sync built-in generic helm templates (%s)\n\nSynced via UniDeploy by %s",
		strings.Join(names, "/"), operator)
	commitID, err := client.CommitFiles(lockCtx, projectID, branch, msg, actions)
	if err != nil {
		return nil, valuesGitError(err)
	}
	out.CommitID = commitID
	if s.onTemplatesSynced != nil {
		s.onTemplatesSynced()
	}
	return out, nil
}
