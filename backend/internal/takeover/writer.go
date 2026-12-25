package takeover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
	"github.com/unideploy/unideploy/internal/kustomize"
)

// ErrFileConflict 模板文件已存在且内容不同（需显式 overwrite）
var ErrFileConflict = errors.New("模板文件已存在且内容不同")

// WriterClient 模板仓写入所需的最小 GitLab 能力（便于测试替身）
type WriterClient interface {
	GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error)
	CommitFiles(ctx context.Context, projectID, branch, message string, actions []gitlab.CommitAction) (string, error)
	ListBranches(ctx context.Context, projectID string) ([]gitlab.Branch, error)
	CreateBranch(ctx context.Context, projectID, branch, ref string) error
	CreateMergeRequest(ctx context.Context, projectID, source, target, title, description string) (*gitlab.MergeRequest, error)
}

// WriteOptions 写入选项
type WriteOptions struct {
	// Overwrite 已存在且内容不同时允许覆盖（默认 false：报 ErrFileConflict）
	Overwrite bool
	// CreateMR 提交到独立分支并创建 MR（默认直接提交 default_branch）
	CreateMR bool
}

// WriteResult 写入结果
type WriteResult struct {
	// CommitSHA 本次新产生的提交 SHA（全部文件内容已相同时为空）
	CommitSHA string
	// ExistingCommitSHA 内容一致跳过提交时，已有文件的 LastCommitID（便于重试回填 GitCommitSHA）
	ExistingCommitSHA string
	// Skipped true 表示三件套内容与仓库完全一致，未产生提交
	Skipped bool
	// Branch 实际写入分支（default_branch 或 MR 分支）
	Branch string
	// MRURL 创建 MR 时的 MR 地址（未创建为空）
	MRURL string
}

// AppTemplateFiles 待写入 GitOps 仓的 Kustomize 清单文件集
type AppTemplateFiles struct {
	AppName      string
	EnvName      string
	WorkloadName string
	Namespace    string
	Operator     string
	// Files 相对仓库根的路径 ("envs/<env>/<app>/...") → 内容
	Files map[string]string
	// LocalFiles 目录内相对文件名 ("deployment.yaml", "kustomization.yaml", ...) → 内容（若提供则提交前执行 krusty 门禁校验）
	LocalFiles map[string]string
}

// TemplateWriter 应用 GitOps 仓写入器：多文件单次 commits API 原子提交
type TemplateWriter struct {
	client    WriterClient
	projectID string
	branch    string
	locker    gitops.Locker
	lockKey   string
}

func NewTemplateWriter(client WriterClient, projectID, branch string) *TemplateWriter {
	return &TemplateWriter{client: client, projectID: projectID, branch: branch}
}

func repoBranchLockTarget(repoURL, branch string) string {
	u := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(repoURL), "/"), ".git")
	b := strings.TrimSpace(branch)
	if u != "" && b != "" {
		return u + "#" + b
	}
	return u
}

// SetLocker 装配仓库+分支粒度并发锁（gitops:lock:<canonical repoURL>#<branch>）。
func (w *TemplateWriter) SetLocker(locker gitops.Locker, repoURL string) {
	w.locker = locker
	w.lockKey = gitops.LockKey(repoBranchLockTarget(repoURL, w.branch))
}

// lock 锁内执行 fn；若 locker 实现 gitops.LeaseLocker（Redis 锁），走带自动续租的
// 租约并在续租丢失时立即取消锁内 context；未装配锁时直接执行（单进程测试场景）。
func (w *TemplateWriter) lock(ctx context.Context, fn func(lockCtx context.Context) error) error {
	if w.locker == nil {
		return fn(ctx)
	}
	if ll, ok := w.locker.(gitops.LeaseLocker); ok {
		lease, err := ll.Acquire(ctx, w.lockKey)
		if err != nil {
			return fmt.Errorf("等待模板仓库锁失败: %w", err)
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
		defer func() {
			cancel()
			close(done)
			lease.Release()
		}()
		return fn(lockCtx)
	}
	release, err := w.locker.Lock(ctx, w.lockKey)
	if err != nil {
		return fmt.Errorf("等待模板仓库锁失败: %w", err)
	}
	defer release()
	return fn(ctx)
}

// Write 把三件套写入模板仓（幂等：内容相同跳过；冲突默认报错）。
// 复用现有分支时直接提交；CreateMR 时从 default_branch 切分支提交并创建 MR。
// 探测与提交整体在仓库锁内执行（已装配锁时），消除读-提交间的并发窗口。
func (w *TemplateWriter) Write(ctx context.Context, files AppTemplateFiles, opts WriteOptions) (*WriteResult, error) {
	var result *WriteResult
	err := w.lock(ctx, func(lockCtx context.Context) error {
		var err error
		result, err = w.writeLocked(lockCtx, files, opts)
		return err
	})
	return result, err
}

func (w *TemplateWriter) writeLocked(ctx context.Context, files AppTemplateFiles, opts WriteOptions) (*WriteResult, error) {
	if local := extractKustomizeLocalFiles(files); len(local) > 0 {
		if _, err := kustomize.RenderInMemory(local, true); err != nil {
			return nil, fmt.Errorf("Kustomize 渲染门禁校验失败: %w", err)
		}
	}

	targetBranch := w.branch
	// MR 模式：分支名带时间戳避免冲突，创建失败（已存在等）如实报错
	if opts.CreateMR {
		mrBranch := fmt.Sprintf("takeover/%s-%d", files.AppName, time.Now().Unix())
		if err := w.client.CreateBranch(ctx, w.projectID, mrBranch, w.branch); err != nil {
			return nil, fmt.Errorf("创建接管分支失败: %w", err)
		}
		targetBranch = mrBranch
	}

	// 基于目标分支探测现状，生成最小动作集
	actions := make([]gitlab.CommitAction, 0, len(files.Files))
	conflictPath := ""
	conflictPathCreated := false // conflictPath 探测时是否不存在（create 动作）
	existingCommitSHA := ""
	for _, path := range sortedStringKeys(files.Files) {
		content := files.Files[path]
		existing, err := w.client.GetFile(ctx, w.projectID, path, targetBranch)
		switch {
		case err == nil:
			if existing.LastCommitID != "" {
				// 优先取 kustomization.yaml 的提交 SHA，其余文件兜底
				if existingCommitSHA == "" || strings.HasSuffix(path, "/kustomization.yaml") || path == "kustomization.yaml" {
					existingCommitSHA = existing.LastCommitID
				}
			}
			existingContent, decErr := existing.DecodedContent()
			if decErr != nil {
				return nil, fmt.Errorf("读取已有文件 %s 失败: %w", path, decErr)
			}
			if filesEquivalentForTakeover(path, existingContent, content) {
				continue // 内容一致，跳过（幂等）
			}
			if !opts.Overwrite && !opts.CreateMR {
				return nil, fmt.Errorf("%w: %s", ErrFileConflict, path)
			}
			// LastCommitID 乐观锁：GetFile 与提交之间文件被并发修改时 GitLab 返回 400
			actions = append(actions, gitlab.CommitAction{Action: "update", FilePath: path, Content: content, LastCommitID: existing.LastCommitID})
			if conflictPath == "" {
				conflictPath = path
			}
		case errors.Is(err, gitlab.ErrNotFound):
			if conflictPath == "" {
				conflictPath = path
				conflictPathCreated = true
			}
			actions = append(actions, gitlab.CommitAction{Action: "create", FilePath: path, Content: content})
		default:
			return nil, fmt.Errorf("探测文件 %s 失败: %w", path, err)
		}
	}
	if len(actions) == 0 {
		return &WriteResult{Skipped: true, ExistingCommitSHA: existingCommitSHA, Branch: targetBranch}, nil
	}

	envName := strings.TrimSpace(files.EnvName)
	if envName == "" {
		envName = inferEnvFromFiles(files.Files)
	}
	workloadName := strings.TrimSpace(files.WorkloadName)
	if workloadName == "" {
		workloadName = files.AppName
	}
	var message string
	if envName != "" {
		message = kustomize.FormatCommitMessage(
			"import",
			envName,
			files.AppName,
			fmt.Sprintf("import workload %s in namespace %s", workloadName, files.Namespace),
			files.Operator,
		)
	} else {
		message = fmt.Sprintf("import(%s): import workload %s in namespace %s", files.AppName, workloadName, files.Namespace)
	}
	sha, err := w.client.CommitFiles(ctx, w.projectID, targetBranch, message, actions)
	if err != nil {
		if isOptimisticLockConflict(err) {
			if conflictPathCreated {
				return nil, fmt.Errorf("%w: %s 同名文件已被并发创建,请重试 (%w)", ErrFileConflict, conflictPath, err)
			}
			return nil, fmt.Errorf("%w: %s 并发修改冲突,请重试 (%w)", ErrFileConflict, conflictPath, err)
		}
		return nil, fmt.Errorf("提交 Kustomize 清单失败: %w", err)
	}
	result := &WriteResult{CommitSHA: sha, Branch: targetBranch}
	if opts.CreateMR {
		title := fmt.Sprintf("import(%s): %s (%s)", envName, files.AppName, files.Namespace)
		mr, err := w.client.CreateMergeRequest(ctx, w.projectID, targetBranch, w.branch, title, message)
		if err != nil {
			return nil, fmt.Errorf("创建 MR 失败: %w", err)
		}
		result.MRURL = mr.WebURL
	}
	return result, nil
}

func extractKustomizeLocalFiles(files AppTemplateFiles) map[string]string {
	if len(files.LocalFiles) > 0 {
		return files.LocalFiles
	}
	prefix := ""
	for p := range files.Files {
		if strings.HasSuffix(p, "/kustomization.yaml") {
			dir := strings.TrimSuffix(p, "/kustomization.yaml")
			if _, _, ok := kustomize.ParseEnvAppDir(dir); ok {
				prefix = dir + "/"
				break
			}
		}
	}
	if prefix == "" {
		return nil
	}
	local := make(map[string]string, len(files.Files))
	for p, content := range files.Files {
		if rel, ok := strings.CutPrefix(p, prefix); ok && rel != "" {
			local[rel] = content
		}
	}
	return local
}

func inferEnvFromFiles(m map[string]string) string {
	for p := range m {
		if idx := strings.LastIndex(p, "/"); idx > 0 {
			if env, _, ok := kustomize.ParseEnvAppDir(p[:idx]); ok {
				return env
			}
		}
	}
	return ""
}

func filesEquivalentForTakeover(_, existingContent, newContent string) bool {
	if existingContent == newContent {
		return true
	}
	return StripGeneratedAtHeader(existingContent) == StripGeneratedAtHeader(newContent)
}

func BoundAppFilePaths(envName, appName, boundPath string) ([]string, error) {
	validSegment := func(v string) bool {
		return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\")
	}
	if !validSegment(envName) || !validSegment(appName) {
		return nil, fmt.Errorf("接管目录不合法: %w", ErrFileConflict)
	}
	kustDir := kustomize.EnvAppDir(envName, appName)
	kustFile := kustomize.EnvAppFilePath(envName, appName, "kustomization.yaml")
	cleaned := strings.Trim(strings.TrimSpace(boundPath), "/")
	if cleaned == kustDir || cleaned == kustFile {
		return AppFilePaths(envName, appName), nil
	}
	legacy := LegacyEnvAppFilePaths(envName, appName)
	if cleaned == legacy[1] {
		return legacy, nil
	}
	rootLegacy := LegacyAppFilePaths(appName)
	if cleaned == rootLegacy[1] {
		return rootLegacy, nil
	}
	return nil, fmt.Errorf("未绑定明确的 GitOps 目录: %w", ErrFileConflict)
}

// RequiredBoundAppFilePaths 返回手动同步前必须在 GitOps 仓中存在的必选清单文件列表：
//   - v2.0 Kustomize 目录（envs/<env>/<app>）：仅 deployment.yaml 与 kustomization.yaml 为必选（service.yaml/ingress.yaml 为可选伴生资源）；
//   - 存量 v1 Helm 目录（apps/.../values.yaml）：三件套（Chart.yaml/values.yaml/meta.yaml）均为必选。
func RequiredBoundAppFilePaths(envName, appName, boundPath string) ([]string, error) {
	paths, err := BoundAppFilePaths(envName, appName, boundPath)
	if err != nil {
		return nil, err
	}
	kustDir := kustomize.EnvAppDir(envName, appName)
	kustFile := kustomize.EnvAppFilePath(envName, appName, "kustomization.yaml")
	cleaned := strings.Trim(strings.TrimSpace(boundPath), "/")
	if (cleaned == kustDir || cleaned == kustFile) && len(paths) >= 2 {
		return paths[:2], nil
	}
	return paths, nil
}

func (w *TemplateWriter) AppFileVersions(ctx context.Context, envName, appName, valuesPath string) (map[string]string, error) {
	paths, err := BoundAppFilePaths(envName, appName, valuesPath)
	if err != nil {
		return nil, err
	}
	versions := make(map[string]string, len(paths))
	for _, path := range paths {
		f, err := w.client.GetFile(ctx, w.projectID, path, w.branch)
		if errors.Is(err, gitlab.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取模板文件 %s 失败: %w", path, err)
		}
		if f.LastCommitID == "" {
			return nil, fmt.Errorf("模板文件 %s 缺少版本，不能安全清理: %w", path, ErrFileConflict)
		}
		versions[path] = f.LastCommitID
	}
	return versions, nil
}

// isOptimisticLockConflict 识别 GitLab 提交冲突的 HTTP 400（last_commit_id 不匹配、
// create 撞并发新建的同名文件等），由 gitlab.ErrBadRequest 哨兵结构化判定，不耦合错误文案；
// 其余错误（401/403/404/409/5xx 等）不在此列
func isOptimisticLockConflict(err error) bool {
	return errors.Is(err, gitlab.ErrBadRequest)
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// FilesFromTakeoverFiles 把 GenerateFiles 产物转为仓库路径映射
func FilesFromTakeoverFiles(f *TakeoverFiles) map[string]string {
	out := make(map[string]string, len(f.Files))
	for k, v := range f.Files {
		out[k] = v
	}
	return out
}

// AppFilePaths 返回 v2.0 Kustomize 标准目录候选文件路径（回滚删除用）：envs/<env>/<appName>/
func AppFilePaths(envName, appName string) []string {
	return []string{
		kustomize.EnvAppFilePath(envName, appName, "deployment.yaml"),
		kustomize.EnvAppFilePath(envName, appName, "kustomization.yaml"),
		kustomize.EnvAppFilePath(envName, appName, "service.yaml"),
		kustomize.EnvAppFilePath(envName, appName, "ingress.yaml"),
	}
}

// LegacyEnvAppFilePaths 返回 v1 环境目录三件套路径（仅历史清理兼容）：apps/<env>/<appName>/
func LegacyEnvAppFilePaths(envName, appName string) []string {
	return []string{
		fmt.Sprintf("apps/%s/%s/Chart.yaml", envName, appName),
		fmt.Sprintf("apps/%s/%s/values.yaml", envName, appName),
		fmt.Sprintf("apps/%s/%s/meta.yaml", envName, appName),
	}
}

// LegacyAppFilePaths 返回环境目录升级前的存量三件套路径：apps/<appName>/
func LegacyAppFilePaths(appName string) []string {
	return []string{
		fmt.Sprintf("apps/%s/Chart.yaml", appName),
		fmt.Sprintf("apps/%s/values.yaml", appName),
		fmt.Sprintf("apps/%s/meta.yaml", appName),
	}
}
