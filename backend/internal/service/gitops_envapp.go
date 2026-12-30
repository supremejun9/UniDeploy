package service

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"golang.org/x/sync/errgroup"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/client-go/kubernetes"
)

// ApplicationValues 应用在指定环境的 GitOps Kustomize 目录读视图（GET /template-values）。
// 字段保持向后兼容：content/file_path 指向 kustomization.yaml，chart_path 恒为空；
// v2.0 扩展 files（目录内全部 YAML）、rendered_yaml、manifest_summary、requires_approval。
type ApplicationValues struct {
	DeploymentConfig      *model.ApplicationDeploymentConfig `json:"deployment_config"`
	DeploymentConfigError string                             `json:"deployment_config_error,omitempty"`
	RepoURL               string                             `json:"repo_url"`
	Branch                string                             `json:"branch"`
	KustomizePath         string                             `json:"kustomize_path"`
	ChartPath             string                             `json:"chart_path"`
	FilePath              string                             `json:"file_path"`
	Content               string                             `json:"content"`
	Files                 map[string]string                  `json:"files"`
	RenderedYAML          string                             `json:"rendered_yaml"`
	ManifestSummary       *kustomize.ManifestSummary         `json:"manifest_summary,omitempty"`
	RequiresApproval      bool                               `json:"requires_approval"`
	AutoSync              bool                               `json:"auto_sync"`
	SelfHeal              bool                               `json:"self_heal"`
	LastCommitID          string                             `json:"last_commit_id"`
	ReadOnlyReason        string                             `json:"read_only_reason,omitempty"`
	EnvironmentID         string                             `json:"environment_id,omitempty"`
	EnvNote               string                             `json:"env_note,omitempty"`
}

// SaveApplicationValues 在线编辑提交：单文件 content（kustomization.yaml）或多文件 files（目录内文件名 → 内容）。
type SaveApplicationValues struct {
	Content       string            `json:"content"`
	FilePath      string            `json:"file_path,omitempty"`
	Files         map[string]string `json:"files"`
	LastCommitID  string            `json:"last_commit_id"`
	BaseCommitSHA string            `json:"base_commit_sha"`
	Message       string            `json:"message"`
}

// ConfigChangeResult 配置变更提交结果：免审批环境直接提交（commit_id / commit_sha），
// 生产/审批环境生成待审批配置变更单（pending_approval + deployment_id + rendered_diff）。
type ConfigChangeResult struct {
	CommitID        string                  `json:"commit_id,omitempty"`
	CommitSHA       string                  `json:"commit_sha,omitempty"`
	PendingApproval bool                    `json:"pending_approval,omitempty"`
	DeploymentID    string                  `json:"deployment_id,omitempty"`
	RenderedDiff    string                  `json:"rendered_diff,omitempty"`
	Record          *model.DeploymentRecord `json:"record,omitempty"`
}

func effectiveBaseCommit(baseCommitSHA, lastCommitID string) string {
	if v := strings.TrimSpace(baseCommitSHA); v != "" {
		return v
	}
	return strings.TrimSpace(lastCommitID)
}

// ConfigChangeRequest 配置变更单受理请求（ApplicationService → DeploymentService）。
type ConfigChangeRequest struct {
	ApplicationID string
	EnvironmentID string
	// ChangeType config | restart | drift_backfill | scale
	ChangeType    string
	PendingFiles  []model.DeploymentPendingFile
	BaseCommitSHA string
	RenderedDiff  string
	Description   string
	Operator      string
}

// ConfigChangeSubmitter 由 DeploymentService 实现：生产/审批环境创建 pending_approval 记录与审批链；
// 免审批环境创建记录后立即执行（原子提交 PendingFiles → 驱动 ArgoCD 同步观察）。
type ConfigChangeSubmitter interface {
	SubmitConfigChange(ctx context.Context, req ConfigChangeRequest) (*model.DeploymentRecord, error)
}

// SetConfigChangeSubmitter 装配配置变更单受理器（main 装配点）；未装配时免审批环境直接提交、审批环境拒绝。
func (s *ApplicationService) SetConfigChangeSubmitter(c ConfigChangeSubmitter) { s.configChanges = c }

// envAppTarget 应用×环境的 GitOps Kustomize 目录读写目标（唯一事实源 application_gitops_bindings）。
type envAppTarget struct {
	app     *model.Application
	env     *model.Environment
	binding *model.ApplicationGitOpsBinding
	client  *gitlab.Client
	project string
	repoURL string
	branch  string
	dir     string
}

func (t *envAppTarget) header() kustomize.HeaderMeta {
	return buildEnvHeaderMeta(
		t.env,
		t.binding.Namespace,
		t.app.Name,
		t.binding.EffectiveWorkloadKind(),
		t.binding.EffectiveWorkloadName(t.app.Name),
	)
}

// buildEnvHeaderMeta 从环境元数据派生带真实环境显示名与集群标识的 YAML 横幅上下文（消除硬编码 default-cluster）。
func buildEnvHeaderMeta(env *model.Environment, namespace, appName, workloadKind, workloadName string) kustomize.HeaderMeta {
	envName := ""
	envDisplay := ""
	clusterName := ""
	if env != nil {
		envName = strings.TrimSpace(env.Name)
		switch {
		case env.IsProduction:
			envDisplay = "生产环境"
		case strings.EqualFold(envName, "dev") || strings.HasPrefix(strings.ToLower(envName), "dev-"):
			envDisplay = "开发环境"
		case strings.EqualFold(envName, "test") || strings.EqualFold(envName, "qa") || strings.EqualFold(envName, "sit") ||
			strings.HasPrefix(strings.ToLower(envName), "test-"):
			envDisplay = "测试环境"
		case strings.EqualFold(envName, "uat") || strings.EqualFold(envName, "staging") || strings.EqualFold(envName, "pre") ||
			strings.HasPrefix(strings.ToLower(envName), "uat-") || strings.HasPrefix(strings.ToLower(envName), "staging-"):
			envDisplay = "预发环境"
		case envName != "":
			envDisplay = "非生产环境"
		}
		clusterName = deriveClusterNameFromEnv(env)
	}
	return kustomize.HeaderMeta{
		EnvName:      envName,
		EnvDisplay:   envDisplay,
		ClusterName:  clusterName,
		Namespace:    namespace,
		AppName:      appName,
		WorkloadKind: workloadKind,
		WorkloadName: workloadName,
	}
}

func deriveClusterNameFromEnv(env *model.Environment) string {
	if env == nil {
		return ""
	}
	extractHost := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		if !strings.Contains(trimmed, "://") {
			trimmed = "https://" + trimmed
		}
		u, err := url.Parse(trimmed)
		if err != nil || strings.TrimSpace(u.Host) == "" {
			return ""
		}
		return strings.TrimSpace(u.Host)
	}
	if h := extractHost(env.K8sClusterURL); h != "" {
		return h
	}
	if dest := strings.TrimSpace(env.ArgoCDDestinationServer); dest != "" && !strings.Contains(dest, "kubernetes.default") {
		if h := extractHost(dest); h != "" {
			return h
		}
	}
	if name := strings.TrimSpace(env.Name); name != "" {
		return name + "-cluster"
	}
	return ""
}

func (t *envAppTarget) requiresApproval() bool {
	return t.env != nil && (t.env.IsProduction || t.env.RequireApproval)
}

// resolveEnvAppTarget 解析应用在目标环境的 Kustomize 目录读写目标：
// 必须存在绑定行，目录必须为标准 envs/<env>/<app>（即便环境按分支隔离也不降级）。
func (s *ApplicationService) resolveEnvAppTarget(ctx context.Context, appID, envID string) (*envAppTarget, error) {
	return s.resolveEnvAppTargetWithOpts(ctx, appID, envID, false)
}

func (s *ApplicationService) resolveEnvAppTargetWithOpts(ctx context.Context, appID, envID string, allowSelfExternalWrite bool) (*envAppTarget, error) {
	appID, envID = strings.TrimSpace(appID), strings.TrimSpace(envID)
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}
	if len(app.DeletionPlan) > 0 || (app.DeletionClaimUntil != nil && app.DeletionClaimUntil.After(time.Now())) ||
		(!allowSelfExternalWrite && app.ExternalWriteUntil != nil && app.ExternalWriteUntil.After(time.Now())) {
		return nil, errx.Conflict("应用正在执行删除或清理操作，暂不可修改配置")
	}
	if s.gitopsBindings == nil {
		return nil, errx.ServiceUnavailable("GitOps 绑定仓储未装配")
	}
	if envID == "" {
		rows, err := s.gitopsBindings.ListByApp(ctx, app.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, errx.Validation("请指定目标环境（environment_id）")
		}
		envID = rows[0].EnvironmentID
	}
	if _, perr := uuid.Parse(envID); perr != nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	if s.envs == nil {
		return nil, errx.ServiceUnavailable("环境服务未配置")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if env == nil {
		return nil, errx.NotFound("目标环境不存在")
	}
	row, err := s.gitopsBindings.Find(ctx, app.ID, env.ID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, errx.Conflict("该应用尚未接入环境 " + env.Name + "，请先在应用详情页「接入环境」")
	}
	dir := row.EffectiveKustomizePath(env.Name, app.Name)
	if !kustomize.IsManagedEnvAppDir(dir, env.Name, app.Name) {
		return nil, errx.Conflict("GitOps 绑定目录 " + dir + " 不是标准 envs/" + env.Name + "/" + app.Name + " 目录，请重新接入环境")
	}
	if strings.TrimSpace(row.RepoURL) == "" || strings.TrimSpace(row.Revision) == "" {
		return nil, errx.Conflict("GitOps 绑定缺少配置仓或分支，请重新接入环境")
	}
	c, project, err := s.gitopsClientForRepo(ctx, row.RepoURL)
	if err != nil {
		return nil, err
	}
	return &envAppTarget{app: app, env: env, binding: row, client: c, project: project, repoURL: row.RepoURL, branch: row.Revision, dir: dir}, nil
}

// gitopsClientForRepo 按仓库地址匹配系统设置中登记的 GitLab 仓库与凭据（凭据永不来自请求入参）。
func (s *ApplicationService) gitopsClientForRepo(ctx context.Context, repoURL string) (*gitlab.Client, string, error) {
	if s.gitlabs == nil {
		return nil, "", errx.ServiceUnavailable("GitLab 仓库服务未配置")
	}
	repos, err := s.gitlabs.List(ctx, "")
	if err != nil {
		return nil, "", err
	}
	for _, r := range repos {
		if canonicalRepoURL(r.URL) == canonicalRepoURL(repoURL) {
			project, err := gitlab.ParseProjectID(r.URL)
			if err != nil {
				return nil, "", errx.Validation("GitOps 配置仓地址无效")
			}
			return gitlab.NewClient(r.URL, r.Token, gitlab.WithRetries(1)), project, nil
		}
	}
	return nil, "", errx.Conflict("系统设置中没有匹配此应用的 GitOps 配置仓及凭据")
}

// gitopsLockTarget 仓库锁粒度：repoURL#revision（与接管写入 TemplateWriter 同口径）。
func gitopsLockTarget(repoURL, branch string) string {
	u := canonicalRepoURL(repoURL)
	if b := strings.TrimSpace(branch); u != "" && b != "" {
		return u + "#" + b
	}
	return u
}

func valuesGitError(err error) error {
	switch {
	case errors.Is(err, gitlab.ErrUnauthorized), errors.Is(err, gitlab.ErrForbidden):
		return errx.Forbidden("GitLab 凭据无效或没有访问权限，请检查系统设置及分支保护")
	case errors.Is(err, gitlab.ErrNotFound):
		return errx.NotFound("GitLab 仓库、分支或 Kustomize 目录不存在")
	case errors.Is(err, gitlab.ErrConflict):
		return errx.Conflict("GitLab 文件已发生变化，请重新加载后合并修改")
	default:
		return errx.ServiceUnavailable("GitLab 操作未完成，请检查连接；提交失败时请先重新加载确认结果")
	}
}

// envAppSnapshot 目录快照：文件名 → 内容 / 文件名 → LastCommitID / 目录版本令牌。
type envAppSnapshot struct {
	files    map[string]string
	versions map[string]string
	token    string
}

const maxEnvAppFileSize = 1 << 20

// readEnvAppDir 读取 envs/<env>/<app>/ 目录下全部顶层 YAML 以及 configs/* 受管配置文件（有界并发 limit=5 消除串行 RTT 叠加）。
func readEnvAppDir(ctx context.Context, c *gitlab.Client, project, dir, ref string) (*envAppSnapshot, error) {
	nodes, err := c.ListTreeEntries(ctx, project, dir, ref)
	if err != nil {
		return nil, err
	}
	type fileTask struct {
		relPath  string
		fullPath string
		isConfig bool
	}
	tasks := make([]fileTask, 0, len(nodes))
	hasConfigsDir := false
	for _, n := range nodes {
		if n.Type == "tree" && path.Base(n.Path) == "configs" {
			hasConfigsDir = true
			continue
		}
		if n.Type != "blob" {
			continue
		}
		name := path.Base(n.Path)
		if !isEnvAppYAMLName(name) {
			continue
		}
		tasks = append(tasks, fileTask{relPath: name, fullPath: path.Join(dir, name)})
	}
	if hasConfigsDir {
		cfgNodes, cerr := c.ListTreeEntries(ctx, project, path.Join(dir, "configs"), ref)
		if cerr != nil {
			return nil, cerr
		}
		for _, cn := range cfgNodes {
			if cn.Type != "blob" {
				continue
			}
			cfgName := path.Base(cn.Path)
			if _, verr := kustomize.ValidateConfigFileName(cfgName); verr != nil {
				continue
			}
			relPath := "configs/" + cfgName
			tasks = append(tasks, fileTask{relPath: relPath, fullPath: path.Join(dir, relPath), isConfig: true})
		}
	}
	if len(tasks) == 0 {
		return nil, gitlab.ErrNotFound
	}
	snap := &envAppSnapshot{
		files:    make(map[string]string, len(tasks)),
		versions: make(map[string]string, len(tasks)),
	}
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(5)
	for _, task := range tasks {
		task := task
		g.Go(func() error {
			f, ferr := c.GetFile(gctx, project, task.fullPath, ref)
			if ferr != nil {
				return ferr
			}
			content, derr := f.DecodedContent()
			if derr != nil {
				if task.isConfig {
					return errx.Validation("GitLab 配置文件 " + task.relPath + " 无法解码")
				}
				return errx.Validation("GitLab 文件 " + task.relPath + " 无法解码")
			}
			if len(content) > maxEnvAppFileSize {
				if task.isConfig {
					return errx.Validation("配置文件 " + task.relPath + " 超过 1 MiB")
				}
				return errx.Validation("文件 " + task.relPath + " 超过 1 MiB，暂不支持在线编辑")
			}
			mu.Lock()
			snap.files[task.relPath] = content
			snap.versions[task.relPath] = strings.TrimSpace(f.LastCommitID)
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	snap.token = dirVersionToken(snap.versions)
	return snap, nil
}

// dirVersionToken 目录级乐观锁令牌：全部文件 LastCommitID 一致时即该 SHA，
// 否则取排序后 path=sha 序列的 SHA-1（40 位，与 Commit SHA 同形）。
func dirVersionToken(versions map[string]string) string {
	if len(versions) == 0 {
		return ""
	}
	names := make([]string, 0, len(versions))
	same := ""
	allSame := true
	for name, v := range versions {
		names = append(names, name)
		if same == "" {
			same = v
		} else if v != same {
			allSame = false
		}
	}
	if allSame && same != "" {
		return same
	}
	sort.Strings(names)
	h := sha1.New()
	for _, n := range names {
		_, _ = fmt.Fprintf(h, "%s=%s\n", n, versions[n])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func isEnvAppYAMLName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		return false
	}
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

func isManagedConfigFileRelPath(rel string) bool {
	rel = strings.TrimSpace(rel)
	if !strings.HasPrefix(rel, "configs/") {
		return false
	}
	_, err := kustomize.ValidateConfigFileName(strings.TrimPrefix(rel, "configs/"))
	return err == nil
}

// normalizeEnvAppFiles 校验并规范化提交文件集（目录内相对文件名，仅顶层 YAML 与 configs/*，必须含 kustomization.yaml 与主工作负载清单）。
func normalizeEnvAppFiles(files map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(files))
	for name, content := range files {
		name = strings.TrimSpace(name)
		if !isEnvAppYAMLName(name) && !isManagedConfigFileRelPath(name) {
			return nil, errx.Validation("不支持的文件名: " + name + "（仅允许目录内 .yaml/.yml 或 configs/* 受管配置文件）")
		}
		if len(content) > maxEnvAppFileSize {
			return nil, errx.Validation("文件 " + name + " 超过 1 MiB")
		}
		out[name] = content
	}
	if strings.TrimSpace(out["kustomization.yaml"]) == "" {
		return nil, errx.Validation("缺少 kustomization.yaml")
	}
	if strings.TrimSpace(out["deployment.yaml"]) == "" &&
		strings.TrimSpace(out["statefulset.yaml"]) == "" &&
		strings.TrimSpace(out["cronjob.yaml"]) == "" {
		return nil, errx.Validation("缺少工作负载清单（deployment.yaml / statefulset.yaml / cronjob.yaml）")
	}
	return out, nil
}

// renderGate 写入 GitLab 前的 krusty 门禁：契约校验 + 内存试渲染 + Post-Krusty K8s 语义校验。
func renderGate(files map[string]string) (*kustomize.RenderResult, error) {
	rendered, err := kustomize.RenderInMemory(files, true)
	if err != nil {
		return nil, errx.Validation("Kustomize 试渲染未通过: " + err.Error())
	}
	if err := kustomize.LintRenderedManifests(rendered); err != nil {
		return nil, errx.Validation("Kubernetes 清单语义校验未通过: " + err.Error())
	}
	return rendered, nil
}

// renderedDiff 计算两组文件 krusty 最终渲染态的 Unified Diff。
func renderedDiff(label string, before, after map[string]string) string {
	beforeYAML, afterYAML := "", ""
	if len(before) > 0 {
		if r, err := kustomize.RenderInMemory(before, false); err == nil {
			beforeYAML = r.YAML
		}
	}
	if r, err := kustomize.RenderInMemory(after, false); err == nil {
		afterYAML = r.YAML
	}
	return kustomize.UnifiedDiff(label, beforeYAML, label, afterYAML)
}

func sameFileSet(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || strings.TrimSpace(bv) != strings.TrimSpace(v) {
			return false
		}
	}
	return true
}

// pendingFilesFor 生成相对仓库根路径的待提交文件集（含目录内多余文件的删除动作）。
func pendingFilesFor(dir string, current, next map[string]string) []model.DeploymentPendingFile {
	names := make([]string, 0, len(next))
	for name := range next {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]model.DeploymentPendingFile, 0, len(next))
	for _, name := range names {
		out = append(out, model.DeploymentPendingFile{Path: path.Join(dir, name), Content: next[name]})
	}
	var removed []string
	for name := range current {
		if _, ok := next[name]; !ok {
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	for _, name := range removed {
		out = append(out, model.DeploymentPendingFile{Path: path.Join(dir, name), Delete: true})
	}
	return out
}

// commitEnvAppFiles 在仓库锁内原子提交目录文件集：
//   - baseToken 非空时校验目录版本未被并发修改（乐观锁）；
//   - 写入前强制过 krusty 门禁；内容无变化返回 changed=false。
func (s *ApplicationService) commitEnvAppFiles(ctx context.Context, t *envAppTarget, next map[string]string, baseToken, message string) (string, bool, error) {
	if _, err := renderGate(next); err != nil {
		return "", false, err
	}
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, gitopsLockTarget(t.repoURL, t.branch))
	if err != nil {
		return "", false, err
	}
	defer release()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	branchInfo, err := t.client.GetBranch(opCtx, t.project, t.branch)
	if err != nil {
		return "", false, valuesGitError(err)
	}
	cur, err := readEnvAppDir(opCtx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return "", false, valuesGitError(err)
	}
	if baseToken != "" && cur.token != baseToken {
		return "", false, errx.Conflict("GitOps 配置已被他人更新，请重新加载并合并修改")
	}
	actions := envAppCommitActions(t.dir, cur, next)
	if len(actions) == 0 {
		headSHA := ""
		if branchInfo != nil {
			headSHA = strings.TrimSpace(branchInfo.Commit.ID)
		}
		if headSHA == "" {
			headSHA = singleRealVersionSHA(cur.versions)
		}
		return headSHA, false, nil
	}
	sha, err := t.client.CommitFiles(opCtx, t.project, t.branch, message, actions)
	if err != nil {
		return "", false, valuesGitError(err)
	}
	trimmedSHA := strings.TrimSpace(sha)
	if trimmedSHA != "" && t.binding != nil && t.binding.ID != "" && s.gitopsBindings != nil {
		_ = s.gitopsBindings.UpdateLastSyncedCommitSHA(opCtx, t.binding.ID, trimmedSHA)
		t.binding.LastSyncedCommitSHA = trimmedSHA
	}
	return trimmedSHA, true, nil
}

func envAppCommitActions(dir string, cur *envAppSnapshot, next map[string]string) []gitlab.CommitAction {
	names := make([]string, 0, len(next))
	for n := range next {
		names = append(names, n)
	}
	sort.Strings(names)
	actions := make([]gitlab.CommitAction, 0, len(next))
	for _, name := range names {
		content := next[name]
		old, exists := cur.files[name]
		switch {
		case !exists:
			actions = append(actions, gitlab.CommitAction{Action: "create", FilePath: path.Join(dir, name), Content: content})
		case old != content:
			actions = append(actions, gitlab.CommitAction{Action: "update", FilePath: path.Join(dir, name), Content: content, LastCommitID: cur.versions[name]})
		}
	}
	var removed []string
	for name := range cur.files {
		if _, ok := next[name]; !ok {
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	for _, name := range removed {
		actions = append(actions, gitlab.CommitAction{Action: "delete", FilePath: path.Join(dir, name), LastCommitID: cur.versions[name]})
	}
	return actions
}

// enrichManifestSummaryFromLiveK8s 当 Git 清单未包含 service.yaml / ingress.yaml（存量应用仅收编工作负载）时，
// 在 1.5s 超时预算内非阻塞地从目标集群实时补充匹配 selector/工作负载名的 Service 与 Ingress 访问入口。
func (s *ApplicationService) enrichManifestSummaryFromLiveK8s(ctx context.Context, t *envAppTarget, sum *kustomize.ManifestSummary) {
	if sum == nil || t == nil || t.env == nil || t.env.IsHost() || strings.TrimSpace(t.env.K8sKubeconfig) == "" {
		return
	}
	if len(sum.Services) > 0 && len(sum.Ingresses) > 0 {
		return
	}
	liveCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	var (
		client kubernetes.Interface
		err    error
	)
	if s.clientsets != nil {
		client, err = s.clientsets.Get(t.env.ID, []byte(t.env.K8sKubeconfig))
	} else {
		client, err = k8s.ClientsetForKubeconfig([]byte(t.env.K8sKubeconfig))
	}
	if err != nil || client == nil {
		return
	}
	svcs, ings := k8s.DiscoverWorkloadAccessEntries(
		liveCtx,
		client,
		t.binding.Namespace,
		t.binding.EffectiveWorkloadName(t.app.Name),
		sum.PodLabels,
	)
	if len(sum.Services) == 0 && len(svcs) > 0 {
		liveSvcs := kustomize.SummarizeServices(svcs)
		for i := range liveSvcs {
			liveSvcs[i].Source = "live_k8s"
		}
		sum.Services = liveSvcs
	}
	if len(sum.Ingresses) == 0 && len(ings) > 0 {
		liveIngs := kustomize.SummarizeIngresses(ings)
		for i := range liveIngs {
			liveIngs[i].Source = "live_k8s"
		}
		sum.Ingresses = liveIngs
	}
}

// NetworkCompanionCandidate 单应用「从集群补录伴生 Service/Ingress」探测候选项。
type NetworkCompanionCandidate struct {
	Kind           string   `json:"kind"` // "Service" | "Ingress"
	Name           string   `json:"name"`
	Namespace      string   `json:"namespace"`
	FileName       string   `json:"file_name"`
	Summary        string   `json:"summary"`
	YAML           string   `json:"yaml,omitempty"`
	AlreadyManaged bool     `json:"already_managed"`
	IsShared       bool     `json:"is_shared,omitempty"`
	SharedWith     []string `json:"shared_with,omitempty"`
	ConflictReason string   `json:"conflict_reason,omitempty"`
	Importable     bool     `json:"importable"`
}

// NetworkCompanionDiscoveryResult 单应用现网伴生网络资源探测结果（纯只读，落库前统一经 SaveValues 门禁与审批流）。
type NetworkCompanionDiscoveryResult struct {
	EnvironmentName string                      `json:"environment_name"`
	Namespace       string                      `json:"namespace"`
	WorkloadName    string                      `json:"workload_name"`
	Items           []NetworkCompanionCandidate `json:"items"`
}

// DiscoverNetworkCompanions 只读探测目标集群中与当前应用工作负载匹配的 Service 与 Ingress，
// 自动执行共享网关 Ingress 独占校验、其他 ArgoCD 应用托管冲突校验及 Finalizers/ClusterIP 清洗，
// 返回可直接回填到部署清单编辑器的干净 YAML 候选，提交仍统一走 SaveValues（krusty + 跨 NS + 生产审批）。
func (s *ApplicationService) DiscoverNetworkCompanions(ctx context.Context, appID, envID string) (*NetworkCompanionDiscoveryResult, error) {
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	if t.env.IsHost() {
		return nil, errx.Validation("Docker 主机环境不支持 K8s Service/Ingress 伴生资源探测")
	}
	if strings.TrimSpace(t.env.K8sKubeconfig) == "" {
		return nil, errx.Validation("目标环境未配置 K8s Kubeconfig，无法从集群探测 Service/Ingress")
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	workloadName := t.binding.EffectiveWorkloadName(t.app.Name)
	expectedArgoApp := strings.TrimSpace(t.binding.ArgoCDApplication)
	if expectedArgoApp == "" {
		expectedArgoApp = ArgoCDApplicationName(t.app.Name, t.env.Name)
	}

	var podLabels map[string]string
	managedSvcs := map[string]bool{}
	managedIngs := map[string]bool{}
	if rendered, rerr := kustomize.RenderInMemory(snap.files, false); rerr == nil && rendered != nil {
		if dep := rendered.PrimaryDeployment(workloadName); dep != nil {
			podLabels = dep.Spec.Template.Labels
		} else if sts := rendered.PrimaryStatefulSet(workloadName); sts != nil {
			podLabels = sts.Spec.Template.Labels
		}
		for _, svc := range rendered.Services {
			if svc != nil {
				managedSvcs[svc.Name] = true
			}
		}
		for _, ing := range rendered.Ingresses {
			if ing != nil {
				managedIngs[ing.Name] = true
			}
		}
	}

	var client kubernetes.Interface
	if s.clientsets != nil {
		client, err = s.clientsets.Get(t.env.ID, []byte(t.env.K8sKubeconfig))
	} else {
		client, err = k8s.ClientsetForKubeconfig([]byte(t.env.K8sKubeconfig))
	}
	if err != nil {
		return nil, errx.ServiceUnavailable("连接目标 K8s 集群失败: " + err.Error())
	}

	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	svcs, ings := k8s.DiscoverWorkloadAccessEntries(probeCtx, client, t.binding.Namespace, workloadName, podLabels)

	svcSet := make(map[string]bool, len(svcs)+len(managedSvcs)+1)
	for _, svc := range svcs {
		if svc != nil {
			svcSet[svc.Name] = true
		}
	}
	for name := range managedSvcs {
		svcSet[name] = true
	}
	if len(svcSet) == 0 && workloadName != "" {
		svcSet[workloadName] = true
	}

	header := t.header()

	items := make([]NetworkCompanionCandidate, 0, len(svcs)+len(ings))
	for idx, svc := range svcs {
		if svc == nil {
			continue
		}
		fname := "service.yaml"
		if len(svcs) > 1 && !(idx == 0 && svc.Name == workloadName) {
			fname = fmt.Sprintf("service-%s.yaml", svc.Name)
		}
		if _, exists := snap.files[fname]; exists && !managedSvcs[svc.Name] {
			fname = fmt.Sprintf("service-%s.yaml", svc.Name)
		}
		ports := make([]string, 0, len(svc.Spec.Ports))
		for _, p := range svc.Spec.Ports {
			ports = append(ports, fmt.Sprintf(":%d", p.Port))
		}
		svcType := string(svc.Spec.Type)
		if svcType == "" {
			svcType = "ClusterIP"
		}
		summary := svcType
		if len(ports) > 0 {
			summary += " " + strings.Join(ports, ", ")
		}

		already := managedSvcs[svc.Name]
		conflict := k8s.ExternalManagementConflict(svc.ObjectMeta, expectedArgoApp)
		var yamlText string
		if !already && conflict == "" {
			if _, cleaned, serr := kustomize.SanitizeService(svc, header); serr == nil {
				yamlText = cleaned
			} else {
				conflict = "清洗 Service YAML 失败: " + serr.Error()
			}
		}
		items = append(items, NetworkCompanionCandidate{
			Kind:           "Service",
			Name:           svc.Name,
			Namespace:      svc.Namespace,
			FileName:       fname,
			Summary:        summary,
			YAML:           yamlText,
			AlreadyManaged: already,
			ConflictReason: conflict,
			Importable:     !already && conflict == "" && yamlText != "",
		})
	}

	for idx, ing := range ings {
		if ing == nil {
			continue
		}
		fname := "ingress.yaml"
		if len(ings) > 1 && !(idx == 0 && ing.Name == workloadName) {
			fname = fmt.Sprintf("ingress-%s.yaml", ing.Name)
		}
		if _, exists := snap.files[fname]; exists && !managedIngs[ing.Name] {
			fname = fmt.Sprintf("ingress-%s.yaml", ing.Name)
		}
		ingSummaries := kustomize.SummarizeIngresses([]*networkingv1.Ingress{ing})
		hosts := make([]string, 0, len(ingSummaries))
		for _, hs := range ingSummaries {
			scheme := "http"
			if hs.TLS {
				scheme = "https"
			}
			p := hs.Path
			if p == "/" {
				p = ""
			}
			hosts = append(hosts, fmt.Sprintf("%s://%s%s", scheme, hs.Host, p))
		}
		summary := strings.Join(hosts, ", ")
		if summary == "" {
			summary = ing.Name
		}

		already := managedIngs[ing.Name]
		conflict := k8s.ExternalManagementConflict(ing.ObjectMeta, expectedArgoApp)
		isShared := false
		var sharedWith []string
		if exclusive, others := k8s.IngressExclusiveToServices(ing, svcSet); !exclusive && len(others) > 0 {
			isShared = true
			sharedWith = others
			conflict = fmt.Sprintf("该 Ingress 为多服务共享网关（同时指向 %s），禁止被单应用纳管，避免 ArgoCD 抢占冲突或误 Prune 断流", strings.Join(others, "、"))
		}
		var yamlText string
		if !already && conflict == "" {
			if _, cleaned, serr := kustomize.SanitizeIngress(ing, header); serr == nil {
				yamlText = cleaned
			} else {
				conflict = "清洗 Ingress YAML 失败: " + serr.Error()
			}
		}
		items = append(items, NetworkCompanionCandidate{
			Kind:           "Ingress",
			Name:           ing.Name,
			Namespace:      ing.Namespace,
			FileName:       fname,
			Summary:        summary,
			YAML:           yamlText,
			AlreadyManaged: already,
			IsShared:       isShared,
			SharedWith:     sharedWith,
			ConflictReason: conflict,
			Importable:     !already && conflict == "" && yamlText != "",
		})
	}

	return &NetworkCompanionDiscoveryResult{
		EnvironmentName: t.env.Name,
		Namespace:       t.binding.Namespace,
		WorkloadName:    workloadName,
		Items:           items,
	}, nil
}

// deploymentConfigFromSummary 由 krusty 渲染摘要派生结构化部署配置（副本数 + 容器成对 request/limit）。
func deploymentConfigFromSummary(sum *kustomize.ManifestSummary) *model.ApplicationDeploymentConfig {
	if sum == nil {
		return nil
	}
	cfg := &model.ApplicationDeploymentConfig{Replicas: int(sum.Replicas)}
	for _, c := range sum.Containers {
		cfg.Containers = append(cfg.Containers, model.ApplicationContainerLimit{
			Name: c.Name, CPURequest: c.CPURequest, MemoryRequest: c.MemoryRequest, CPULimit: c.CPULimit, MemoryLimit: c.MemoryLimit,
		})
	}
	return cfg
}

// GetValues 读取应用在指定环境的 Kustomize 目录（多文件 + 渲染摘要 + 审批提示）。
// 生产环境不再返回阻断编辑的 read_only_reason：编辑后自动生成配置变更审批单。
func (s *ApplicationService) GetValues(ctx context.Context, id, envID string) (*ApplicationValues, error) {
	t, err := s.resolveEnvAppTarget(ctx, id, envID)
	if err != nil {
		return nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	out := &ApplicationValues{
		RepoURL: t.repoURL, Branch: t.branch, KustomizePath: t.dir,
		FilePath: path.Join(t.dir, "kustomization.yaml"), Content: snap.files["kustomization.yaml"],
		Files: snap.files, LastCommitID: snap.token, EnvironmentID: t.env.ID,
		RequiresApproval: t.requiresApproval(), AutoSync: t.binding.AutoSync, SelfHeal: t.binding.SelfHeal,
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		out.DeploymentConfigError = "Kustomize 清单无法渲染，请检查 YAML: " + err.Error()
	} else {
		s.enrichManifestSummaryFromLiveK8s(ctx, t, sum)
		out.ManifestSummary = sum
		out.RenderedYAML = sum.RenderedYAML
		out.DeploymentConfig = deploymentConfigFromSummary(sum)
	}
	if _, err := t.client.GetBranch(ctx, t.project, t.branch); err != nil {
		out.ReadOnlyReason = "当前引用不是可读取的分支，不能直接提交"
	}
	if snap.token == "" {
		out.ReadOnlyReason = "GitLab 未返回文件版本，不能安全提交"
	}
	return out, nil
}

// SaveValues 在线编辑提交（单文件 content 或多文件 files），按环境审批策略直接提交或生成配置变更单。
func (s *ApplicationService) SaveValues(ctx context.Context, id string, in SaveApplicationValues, operator, envID string) (*ConfigChangeResult, error) {
	deadline := time.Now().Add(60 * time.Second)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if len(in.Message) > 500 {
		return nil, errx.Validation("提交说明超过 500 字")
	}
	t, err := s.resolveEnvAppTarget(ctx, id, envID)
	if err != nil {
		return nil, err
	}
	baseToken := effectiveBaseCommit(in.BaseCommitSHA, in.LastCommitID)
	if baseToken == "" {
		return nil, errx.Validation("缺少文件版本（last_commit_id）")
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	next := make(map[string]string, len(snap.files))
	if len(in.Files) > 0 {
		for k, v := range in.Files {
			next[k] = v
		}
	} else {
		if strings.TrimSpace(in.Content) == "" {
			return nil, errx.Validation("content 或 files 不能为空")
		}
		for k, v := range snap.files {
			next[k] = v
		}
		targetFile := "kustomization.yaml"
		if fp := strings.TrimSpace(in.FilePath); fp != "" {
			base := path.Base(fp)
			if isEnvAppYAMLName(base) {
				targetFile = base
			}
		}
		next[targetFile] = in.Content
	}
	next, err = normalizeEnvAppFiles(next)
	if err != nil {
		return nil, err
	}
	summary := strings.TrimSpace(in.Message)
	if summary == "" {
		summary = "update manifests"
	}
	return s.submitConfigChange(ctx, t, snap, next, baseToken, model.DeploymentChangeTypeConfig, summary, operator)
}

// submitConfigChange 配置变更统一入口：krusty 门禁 → 跨命名空间拦截 → 乐观锁 → 封网拦截 →
// 免审批直接提交（并登记 config 记录驱动同步）/ 生产审批环境生成 pending_approval 配置变更单（批准前绝不写 GitLab）。
func (s *ApplicationService) submitConfigChange(ctx context.Context, t *envAppTarget, snap *envAppSnapshot, next map[string]string, baseToken, changeType, summary, operator string) (*ConfigChangeResult, error) {
	rendered, err := renderGate(next)
	if err != nil {
		return nil, err
	}
	if expectedNS := strings.TrimSpace(t.binding.Namespace); expectedNS != "" && rendered != nil {
		for _, r := range rendered.Resources {
			if rNS := strings.TrimSpace(r.Namespace); rNS != "" && rNS != expectedNS {
				return nil, errx.Validation(fmt.Sprintf(
					"资源 %s/%s 的 metadata.namespace (%s) 与当前环境绑定命名空间 (%s) 不一致，禁止跨命名空间提交",
					r.Kind, r.Name, rNS, expectedNS,
				))
			}
		}
	}
	if baseToken != "" && snap.token != baseToken {
		return nil, errx.Conflict("GitOps 配置已被他人更新，请重新加载并合并修改")
	}
	if sameFileSet(snap.files, next) {
		return nil, errx.Validation("配置没有变化，无需提交")
	}
	if t.env.IsFrozen {
		reason := strings.TrimSpace(t.env.FreezeReason)
		if reason == "" {
			reason = "环境已封网"
		}
		return nil, errx.Conflict("环境 " + t.env.Name + " 已封网，暂停配置变更：" + reason).WithDetail(map[string]any{
			"is_frozen":     true,
			"freeze_reason": t.env.FreezeReason,
		})
	}
	if err := s.ensureNoActiveDeployment(ctx, t.app.ID, t.env.ID, "提交配置变更"); err != nil {
		return nil, err
	}
	diff := renderedDiff(t.dir+"/rendered.yaml", snap.files, next)
	if s.configChanges != nil {
		record, err := s.configChanges.SubmitConfigChange(ctx, ConfigChangeRequest{
			ApplicationID: t.app.ID, EnvironmentID: t.env.ID, ChangeType: changeType,
			PendingFiles: pendingFilesFor(t.dir, snap.files, next), BaseCommitSHA: snap.token,
			RenderedDiff: diff, Description: summary, Operator: operator,
		})
		if err != nil {
			return nil, err
		}
		res := &ConfigChangeResult{DeploymentID: record.ID, RenderedDiff: diff, Record: record}
		if record.Status == model.DeploymentStatusPendingApproval {
			res.PendingApproval = true
		} else {
			res.CommitID = record.GitCommitSHA
			res.CommitSHA = record.GitCommitSHA
		}
		return res, nil
	}
	if t.requiresApproval() {
		return nil, errx.Forbidden("该环境要求审批，配置变更审批服务未装配，不能直接提交")
	}
	msg := kustomize.FormatCommitMessage(changeType, t.env.Name, t.app.Name, summary, operator)
	sha, _, err := s.commitEnvAppFiles(ctx, t, next, snap.token, msg)
	if err != nil {
		return nil, err
	}
	s.afterEnvAppCommit(ctx, t, next)
	res := &ConfigChangeResult{CommitID: sha, CommitSHA: sha, RenderedDiff: diff}
	if s.deploys != nil {
		now := time.Now()
		zero := 0
		argoName := strings.TrimSpace(t.binding.ArgoCDApplication)
		if argoName == "" {
			argoName = kustomize.ArgoCDApplicationName(t.app.Name, t.env.Name)
		}
		imageTag := ""
		if sum, serr := kustomize.InspectManifests(next, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer); serr == nil {
			if idx := strings.LastIndex(sum.Image, ":"); idx > strings.LastIndex(sum.Image, "/") {
				imageTag = sum.Image[idx+1:]
			}
		}
		rev := t.branch
		dirPath := t.dir
		rec := &model.DeploymentRecord{
			ApplicationID:         t.app.ID,
			EnvironmentID:         t.env.ID,
			ImageTag:              imageTag,
			GitCommitSHA:          sha,
			ChangeType:            changeType,
			TriggerSource:         model.DeploymentTriggerManual,
			BaseCommitSHA:         snap.token,
			RenderedDiff:          diff,
			Status:                model.DeploymentStatusSuccess,
			Description:           summary,
			Operator:              operator,
			StartedAt:             &now,
			FinishedAt:            &now,
			AppliedAt:             &now,
			DurationSeconds:       &zero,
			ArgoCDApplicationName: argoName,
			Namespace:             t.binding.Namespace,
			TargetRevision:        &rev,
			Path:                  &dirPath,
		}
		if cerr := s.deploys.Create(ctx, rec); cerr == nil {
			res.DeploymentID = rec.ID
			if changeType == model.DeploymentChangeTypeRestart {
				res.Record = rec
			}
		}
	}
	return res, nil
}

// afterEnvAppCommit 提交成功后刷新部署配置快照并触发 ArgoCD 硬刷新 + 失效漂移缓存。
func (s *ApplicationService) afterEnvAppCommit(ctx context.Context, t *envAppTarget, files map[string]string) {
	if sum, err := kustomize.InspectManifests(files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer); err == nil {
		s.storeDeploymentConfigSnapshotCfg(ctx, t.app, deploymentConfigFromSummary(sum))
	}
	s.refreshArgoAppForGitOpsBinding(ctx, t.env, t.app, t.binding)
}

// CommitPendingFiles 审批通过后原子提交配置变更单的 PendingFiles（乐观锁校验 BaseCommitSHA）。
func (s *ApplicationService) CommitPendingFiles(ctx context.Context, appID, envID string, files []model.DeploymentPendingFile, baseToken, changeType, summary, operator string) (string, error) {
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return "", err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return "", valuesGitError(err)
	}
	next := make(map[string]string, len(snap.files))
	for k, v := range snap.files {
		next[k] = v
	}
	prefix := strings.TrimSuffix(t.dir, "/") + "/"
	for _, f := range files {
		cleanPath := strings.TrimLeft(path.Clean(strings.TrimSpace(f.Path)), "/")
		if !strings.HasPrefix(cleanPath, prefix) {
			return "", errx.Conflict("待提交文件 " + f.Path + " 不属于应用目录 " + t.dir)
		}
		rel := strings.TrimPrefix(cleanPath, prefix)
		if !isEnvAppYAMLName(rel) && !isManagedConfigFileRelPath(rel) {
			return "", errx.Conflict("待提交文件 " + f.Path + " 不符合受管目录文件契约")
		}
		if f.Delete {
			delete(next, rel)
			continue
		}
		next[rel] = f.Content
	}
	msg := kustomize.FormatCommitMessage(changeType, t.env.Name, t.app.Name, summary, operator)
	sha, _, err := s.commitEnvAppFiles(ctx, t, next, baseToken, msg)
	if err != nil {
		return "", err
	}
	s.afterEnvAppCommit(ctx, t, next)
	return sha, nil
}

// ValuesImageRepositoryForEnv 读取目标环境 Kustomize 渲染态主容器镜像仓库（不含 tag）。
func (s *ApplicationService) ValuesImageRepositoryForEnv(ctx context.Context, appID, envID string) (string, error) {
	image, err := s.currentEnvImage(ctx, appID, envID)
	if err != nil {
		return "", err
	}
	return imageRepository(image), nil
}

// ValuesImageRepository 兼容入口：应用仅绑定单一环境时读取该环境主容器镜像仓库。
func (s *ApplicationService) ValuesImageRepository(ctx context.Context, appID string) (string, error) {
	return s.ValuesImageRepositoryForEnv(ctx, appID, "")
}

func (s *ApplicationService) currentEnvImage(ctx context.Context, appID, envID string) (string, error) {
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return "", err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return "", valuesGitError(err)
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return "", errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}
	return sum.Image, nil
}

// targetEnvAppTarget 由部署目标解析目录读写目标（部署链路：目录从 target.Path 取，必须为 envs/<env>/<app>）。
func (s *ApplicationService) targetEnvAppTarget(ctx context.Context, appID string, target model.DeploymentTarget) (*envAppTarget, error) {
	envName, appName, ok := kustomize.ParseEnvAppDir(target.Path)
	if !ok {
		return nil, errx.Conflict("部署目标不是 Kustomize 环境目录: " + target.Path)
	}
	app, err := s.apps.FindByID(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app.Name != appName {
		return nil, errx.Conflict("部署目标目录与应用不一致")
	}
	c, project, err := s.gitopsClientForRepo(ctx, target.RepoURL)
	if err != nil {
		return nil, err
	}
	binding := &model.ApplicationGitOpsBinding{
		Namespace: target.Namespace, RepoURL: target.RepoURL, Revision: target.Revision, KustomizePath: target.Path,
		WorkloadKind: target.WorkloadKind, WorkloadName: target.WorkloadName, TargetContainer: target.TargetContainer,
		HPAManaged: target.HPAManaged, AutoSync: target.AutoSync, SelfHeal: target.SelfHeal,
		ArgoCDApplication: target.Name, Project: target.Project,
	}
	if s.gitopsBindings != nil {
		if rows, berr := s.gitopsBindings.ListByApp(ctx, appID); berr == nil {
			for i := range rows {
				if rows[i].KustomizePath == target.Path || rows[i].ChartPath == target.Path ||
					(rows[i].ArgoCDApplication != "" && rows[i].ArgoCDApplication == target.Name) {
					binding.ID = rows[i].ID
					binding.ApplicationID = rows[i].ApplicationID
					binding.EnvironmentID = rows[i].EnvironmentID
					break
				}
			}
		}
	}
	env := &model.Environment{Name: envName}
	if s.envs != nil {
		if binding.EnvironmentID != "" {
			if found, eerr := s.envs.FindByID(ctx, binding.EnvironmentID); eerr == nil && found != nil {
				env = found
			}
		} else if found, eerr := s.envs.FindByName(ctx, envName); eerr == nil && found != nil {
			env = found
		}
	}
	return &envAppTarget{app: app, env: env, binding: binding, client: c, project: project, repoURL: target.RepoURL, branch: target.Revision, dir: target.Path}, nil
}

// CommitImageTag 部署链路镜像写入（兼容签名）。
func (s *ApplicationService) CommitImageTag(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, beforeCommit func(context.Context) error) (bool, error) {
	changed, _, err := s.CommitImageTagWithSHA(ctx, appID, target, imageTag, operator, deploymentID, beforeCommit)
	return changed, err
}

// CommitImageTagWithSHA 把目标镜像以 Strategic Merge Patch 写入 kustomization.yaml（保留基线 deployment.yaml），
// 仓库锁 + 逐文件 last_commit_id 乐观锁，外部并发修改时最多重算 3 次；返回本次（或已一致时现有）的 Commit SHA。
// 刻意不做审批门禁：只被已通过授权/审批的部署链路调用。
func (s *ApplicationService) CommitImageTagWithSHA(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, beforeCommit func(context.Context) error) (bool, string, error) {
	return s.commitTargetImage(ctx, appID, target, imageTag, operator, deploymentID, "", false, beforeCommit)
}

// CommitImageTagWithRestart 同 CommitImageTagWithSHA，额外写入 restartedAt 时间戳强制滚动（浮动 tag 重发 / force）。
func (s *ApplicationService) CommitImageTagWithRestart(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, restartedAt string) (bool, string, error) {
	return s.commitTargetImage(ctx, appID, target, imageTag, operator, deploymentID, restartedAt, false, nil)
}

// CommitImageTagForDeploy 部署链路专用镜像写入：
//   - forceRestart == true 时始终写入新 restartedAt；
//   - restartOnSameTag == true（非生产环境）且目标镜像与现值完全相同时自动写入新 restartedAt 触发浮动 Tag 滚动重建。
func (s *ApplicationService) CommitImageTagForDeploy(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID string, restartOnSameTag, forceRestart bool) (bool, string, error) {
	restartedAt := ""
	if forceRestart {
		restartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return s.commitTargetImage(ctx, appID, target, imageTag, operator, deploymentID, restartedAt, restartOnSameTag, nil)
}

func (s *ApplicationService) commitTargetImage(ctx context.Context, appID string, target model.DeploymentTarget, imageTag, operator, deploymentID, restartedAt string, restartOnSameTag bool, beforeCommit func(context.Context) error) (bool, string, error) {
	if target.ValuesPath == "" {
		return false, "", nil
	}
	if !imageRefTagPattern(imageTag) {
		return false, "", errx.Validation("镜像版本不合法")
	}
	t, err := s.targetEnvAppTarget(ctx, appID, target)
	if err != nil {
		return false, "", err
	}
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, gitopsLockTarget(t.repoURL, t.branch))
	if err != nil {
		return false, "", err
	}
	defer release()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	const maxImageCommitRetries = 3
	var lastErr error
	for attempt := 0; attempt < maxImageCommitRetries; attempt++ {
		snap, err := readEnvAppDir(opCtx, t.client, t.project, t.dir, t.branch)
		if err != nil {
			return false, "", valuesGitError(err)
		}
		next, changed, err := patchEnvAppImageWithOpts(t, snap.files, target.ImageRepository, imageTag, restartedAt, restartOnSameTag)
		if err != nil {
			return false, "", err
		}
		if !changed {
			return false, realBranchHeadCommitSHA(opCtx, t.client, t.project, t.branch, snap.versions), nil
		}
		if beforeCommit != nil {
			if err := beforeCommit(opCtx); err != nil {
				return false, "", err
			}
		}
		msg := kustomize.FormatCommitMessage("deploy", t.env.Name, t.app.Name, "image -> "+imageTag+" (deployment "+deploymentID+")", operator)
		actions := envAppCommitActions(t.dir, snap, next)
		sha, err := t.client.CommitFiles(opCtx, t.project, t.branch, msg, actions)
		if err == nil {
			trimmedSHA := strings.TrimSpace(sha)
			if trimmedSHA != "" && t.binding != nil && t.binding.ID != "" && s.gitopsBindings != nil {
				_ = s.gitopsBindings.UpdateLastSyncedCommitSHA(opCtx, t.binding.ID, trimmedSHA)
				t.binding.LastSyncedCommitSHA = trimmedSHA
			}
			return true, trimmedSHA, nil
		}
		lastErr = err
		if !errors.Is(err, gitlab.ErrBadRequest) {
			return false, "", valuesGitError(err)
		}
	}
	return false, "", valuesGitError(lastErr)
}

func realBranchHeadCommitSHA(ctx context.Context, client *gitlab.Client, project, branch string, fallbackVersions map[string]string) string {
	if client != nil {
		if branchInfo, err := client.GetBranch(ctx, project, branch); err == nil && branchInfo != nil {
			if sha := strings.TrimSpace(branchInfo.Commit.ID); sha != "" {
				return sha
			}
		}
	}
	return singleRealVersionSHA(fallbackVersions)
}

func singleRealVersionSHA(versions map[string]string) string {
	unique := ""
	for _, v := range versions {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if unique == "" {
			unique = v
		} else if unique != v {
			return ""
		}
	}
	return unique
}

// patchEnvAppImage 计算主容器镜像更新后的目录文件集（kustomization.yaml Strategic Merge Patch + krusty 门禁）。
func patchEnvAppImage(t *envAppTarget, files map[string]string, imageTag, restartedAt string) (map[string]string, bool, error) {
	return patchEnvAppImageWithOpts(t, files, "", imageTag, restartedAt, false)
}

func patchEnvAppImageWithOpts(t *envAppTarget, files map[string]string, imageRepoOverride, imageTag, restartedAt string, restartOnSameTag bool) (map[string]string, bool, error) {
	sum, err := kustomize.InspectManifests(files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, false, errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}
	repo := imageRepository(imageRepoOverride)
	if repo == "" {
		repo = imageRepository(sum.Image)
	}
	if repo == "" {
		return nil, false, errx.Validation("Kustomize 主容器镜像地址无效")
	}
	image := repo + ":" + imageTag
	if image == sum.Image && restartedAt == "" {
		if !restartOnSameTag {
			return files, false, nil
		}
		restartedAt = time.Now().UTC().Format(time.RFC3339)
	}
	req := kustomize.PatchUpdateRequest{
		Header: t.header(), WorkloadKind: t.binding.EffectiveWorkloadKind(), WorkloadName: t.binding.EffectiveWorkloadName(t.app.Name),
		TargetContainer: sum.TargetContainer, HPAManaged: t.binding.HPAManaged, Image: &image,
	}
	if restartedAt != "" {
		req.RestartedAt = &restartedAt
	}
	kust, _, _, err := kustomize.ApplyPatchUpdate(files, req)
	if err != nil {
		return nil, false, errx.Validation("更新镜像失败: " + err.Error())
	}
	next := make(map[string]string, len(files))
	for k, v := range files {
		next[k] = v
	}
	next["kustomization.yaml"] = kust
	if _, err := renderGate(next); err != nil {
		return nil, false, err
	}
	return next, !sameFileSet(files, next), nil
}

// CommitValuesFromCommit 回滚：按历史部署 Commit 还原整份 envs/<env>/<app>/ 目录快照，并确保主容器镜像为目标 tag。
func (s *ApplicationService) CommitValuesFromCommit(ctx context.Context, appID string, target model.DeploymentTarget, sourceCommitSHA, imageTag, operator, deploymentID string) (bool, string, error) {
	if target.ValuesPath == "" || strings.TrimSpace(sourceCommitSHA) == "" {
		return s.CommitImageTagWithSHA(ctx, appID, target, imageTag, operator, deploymentID, nil)
	}
	t, err := s.targetEnvAppTarget(ctx, appID, target)
	if err != nil {
		return false, "", err
	}
	hist, err := readEnvAppDir(ctx, t.client, t.project, t.dir, strings.TrimSpace(sourceCommitSHA))
	if err != nil {
		return false, "", valuesGitError(err)
	}
	restored, _, err := patchEnvAppImage(t, hist.files, imageTag, "")
	if err != nil {
		return false, "", err
	}
	if _, err := renderGate(restored); err != nil {
		return false, "", err
	}
	lockCtx, release, err := lockGitOpsRepo(ctx, s.gitOpsLocker, gitopsLockTarget(t.repoURL, t.branch))
	if err != nil {
		return false, "", err
	}
	defer release()
	opCtx, cancel := context.WithTimeout(lockCtx, gitops.DefaultLockBudget)
	defer cancel()
	shortSHA := strings.TrimSpace(sourceCommitSHA)
	if len(shortSHA) > 8 {
		shortSHA = shortSHA[:8]
	}
	msg := kustomize.FormatCommitMessage("rollback", t.env.Name, t.app.Name, "restore manifests from "+shortSHA+" (tag "+imageTag+", deployment "+deploymentID+")", operator)
	const maxRestoreRetries = 3
	var lastErr error
	for attempt := 0; attempt < maxRestoreRetries; attempt++ {
		cur, err := readEnvAppDir(opCtx, t.client, t.project, t.dir, t.branch)
		if err != nil {
			return false, "", valuesGitError(err)
		}
		actions := envAppCommitActions(t.dir, cur, restored)
		if len(actions) == 0 {
			return false, realBranchHeadCommitSHA(opCtx, t.client, t.project, t.branch, cur.versions), nil
		}
		sha, err := t.client.CommitFiles(opCtx, t.project, t.branch, msg, actions)
		if err == nil {
			trimmedSHA := strings.TrimSpace(sha)
			if trimmedSHA != "" && t.binding != nil && t.binding.ID != "" && s.gitopsBindings != nil {
				_ = s.gitopsBindings.UpdateLastSyncedCommitSHA(opCtx, t.binding.ID, trimmedSHA)
				t.binding.LastSyncedCommitSHA = trimmedSHA
			}
			return true, trimmedSHA, nil
		}
		lastErr = err
		if !errors.Is(err, gitlab.ErrBadRequest) {
			return false, "", valuesGitError(err)
		}
	}
	return false, "", valuesGitError(lastErr)
}

// ensureNoActiveDeployment 校验目标应用（或应用×环境）无在途发布（pending/running/approved），
// 防止发版滚动窗口内在线改配置或漂移回填把尚未滚动完的旧镜像写回 Git 顶掉新发布。
func (s *ApplicationService) ensureNoActiveDeployment(ctx context.Context, appID, envID, actionLabel string) error {
	if s.deploys == nil || appID == "" {
		return nil
	}
	var active *model.DeploymentRecord
	var err error
	if strings.TrimSpace(envID) != "" {
		active, err = s.deploys.FindActiveByAppAndEnv(ctx, appID, strings.TrimSpace(envID))
	} else {
		active, err = s.deploys.FindActiveByApplication(ctx, appID)
	}
	if err != nil {
		return err
	}
	if active != nil {
		return errx.Conflict(fmt.Sprintf(
			"该应用当前有进行中的发布任务（状态：%s），为防止覆盖正在滚动的新版本配置，暂不允许%s；请等待发布收敛或先中止该发布",
			active.Status, actionLabel,
		))
	}
	return nil
}

// lockGitOpsRepo service 层仓库锁包装：锁超时映射为明确文案，其余失败保留
// errx 包装；locker 未装配（测试/单进程场景）时返回空释放函数。
// locker 实现 gitops.LeaseLocker（Redis 锁）时走自动续租租约，续租丢失立即取消
// 返回的 lockCtx，调用方据此派生锁内操作 ctx 以停止提交。
func lockGitOpsRepo(ctx context.Context, locker gitops.Locker, repoURL string) (context.Context, func(), error) {
	if locker == nil {
		return ctx, func() {}, nil
	}
	lockKey := gitops.LockKey(repoURL)
	if ll, ok := locker.(gitops.LeaseLocker); ok {
		lease, err := ll.Acquire(ctx, lockKey)
		if err != nil {
			if errors.Is(err, gitops.ErrLockTimeout) {
				return nil, nil, errx.ServiceUnavailable("等待配置仓库锁超时，请稍后重试")
			}
			return nil, nil, errx.ServiceUnavailable("等待配置仓库锁失败，请稍后重试")
		}
		lockCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			select {
			case <-lease.Lost():
				cancel()
			case <-done:
			}
		}()
		var once sync.Once
		release := func() {
			once.Do(func() {
				cancel()
				close(done)
				lease.Release()
			})
		}
		return lockCtx, release, nil
	}
	release, err := locker.Lock(ctx, lockKey)
	if err != nil {
		if errors.Is(err, gitops.ErrLockTimeout) {
			return nil, nil, errx.ServiceUnavailable("等待配置仓库锁超时，请稍后重试")
		}
		return nil, nil, errx.ServiceUnavailable("等待配置仓库锁失败，请稍后重试")
	}
	return ctx, release, nil
}
