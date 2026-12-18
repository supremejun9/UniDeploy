package takeover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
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

// AppTemplateFiles 待写入的三件套
type AppTemplateFiles struct {
	AppName   string
	Namespace string
	// Files 相对仓库根的路径 → 内容
	Files map[string]string
}

// TemplateWriter 应用模板仓写入器：三件套单次 commits API 提交（GitLab 端原子，
// 无"提交 Chart.yaml 但 values.yaml 失败"的半成品状态）
type TemplateWriter struct {
	client    WriterClient
	projectID string
	branch    string
	// locker + lockKey 并发防线（可选装配）：锁内完成探测与提交，同仓库的
	// 接管写入与其他 GitOps 写入串行化。未装配时行为同旧版（仅乐观锁兜底），
	// 生产装配见 SetLocker；多副本部署必须装配 Redis 锁（gitops.NewLocker）
	locker  gitops.Locker
	lockKey string
}

func NewTemplateWriter(client WriterClient, projectID, branch string) *TemplateWriter {
	return &TemplateWriter{client: client, projectID: projectID, branch: branch}
}

// SetLocker 装配仓库级并发锁（可选）：repoURL 归一化为锁 key，与
// gitops.Writer 共享同一把锁（gitops:lock:<canonical repoURL>）。
func (w *TemplateWriter) SetLocker(locker gitops.Locker, repoURL string) {
	w.locker = locker
	w.lockKey = gitops.LockKey(repoURL)
}

// lock 锁内执行 fn；未装配锁时直接执行（单进程测试场景，生产必须装配）
func (w *TemplateWriter) lock(ctx context.Context, fn func() error) error {
	if w.locker == nil {
		return fn()
	}
	release, err := w.locker.Lock(ctx, w.lockKey)
	if err != nil {
		return fmt.Errorf("等待模板仓库锁失败: %w", err)
	}
	defer release()
	return fn()
}

// Write 把三件套写入模板仓（幂等：内容相同跳过；冲突默认报错）。
// 复用现有分支时直接提交；CreateMR 时从 default_branch 切分支提交并创建 MR。
// 探测与提交整体在仓库锁内执行（已装配锁时），消除读-提交间的并发窗口。
func (w *TemplateWriter) Write(ctx context.Context, files AppTemplateFiles, opts WriteOptions) (*WriteResult, error) {
	var result *WriteResult
	err := w.lock(ctx, func() error {
		var err error
		result, err = w.writeLocked(ctx, files, opts)
		return err
	})
	return result, err
}

func (w *TemplateWriter) writeLocked(ctx context.Context, files AppTemplateFiles, opts WriteOptions) (*WriteResult, error) {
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
				// 优先取 values.yaml 的提交 SHA，其余文件兜底
				if existingCommitSHA == "" || strings.HasSuffix(path, "/values.yaml") || path == "values.yaml" {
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
			// create 动作无法带锁（GitLab 限制），同名新建竞态由 GitLab 400 兜底
			if conflictPath == "" {
				conflictPath = path
				conflictPathCreated = true
			}
			actions = append(actions, gitlab.CommitAction{Action: "create", FilePath: path, Content: content})
		default:
			// 探测失败（认证/网络等）如实上抛，避免误判为新建
			return nil, fmt.Errorf("探测文件 %s 失败: %w", path, err)
		}
	}
	if len(actions) == 0 {
		return &WriteResult{Skipped: true, ExistingCommitSHA: existingCommitSHA, Branch: targetBranch}, nil
	}

	message := fmt.Sprintf("chore(takeover): add app template for %s in %s", files.AppName, files.Namespace)
	sha, err := w.client.CommitFiles(ctx, w.projectID, targetBranch, message, actions)
	if err != nil {
		// GitLab 400：LastCommitID 不匹配（update 并发修改）或同名新建竞态，转为可重试冲突
		if isOptimisticLockConflict(err) {
			if conflictPathCreated {
				return nil, fmt.Errorf("%w: %s 同名文件已被并发创建,请重试 (%w)", ErrFileConflict, conflictPath, err)
			}
			return nil, fmt.Errorf("%w: %s 并发修改冲突,请重试 (%w)", ErrFileConflict, conflictPath, err)
		}
		return nil, fmt.Errorf("提交模板文件失败: %w", err)
	}
	result := &WriteResult{CommitSHA: sha, Branch: targetBranch}
	if opts.CreateMR {
		title := fmt.Sprintf("takeover: %s (%s)", files.AppName, files.Namespace)
		mr, err := w.client.CreateMergeRequest(ctx, w.projectID, targetBranch, w.branch, title, message)
		if err != nil {
			return nil, fmt.Errorf("创建 MR 失败: %w", err)
		}
		result.MRURL = mr.WebURL
	}
	return result, nil
}

func filesEquivalentForTakeover(filePath, existingContent, newContent string) bool {
	if existingContent == newContent {
		return true
	}
	if filePath == "meta.yaml" || strings.HasSuffix(filePath, "/meta.yaml") {
		return MetaYAMLSemanticEqual(existingContent, newContent)
	}
	return false
}

func BoundAppFilePaths(envName, appName, valuesPath string) ([]string, error) {
	validSegment := func(v string) bool {
		return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, "/\\")
	}
	if !validSegment(envName) || !validSegment(appName) {
		return nil, fmt.Errorf("接管目录不合法: %w", ErrFileConflict)
	}
	paths := AppFilePaths(envName, appName)
	if valuesPath == paths[1] {
		return paths, nil
	}
	paths = LegacyAppFilePaths(appName)
	if valuesPath == paths[1] {
		return paths, nil
	}
	return nil, fmt.Errorf("未绑定明确的接管目录: %w", ErrFileConflict)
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

// DeleteAppFiles never adopts a file version that appeared after the cleanup was prepared.
func (w *TemplateWriter) DeleteAppFiles(ctx context.Context, envName, appName, valuesPath string, expected map[string]string) (bool, error) {
	var deleted bool
	err := w.lock(ctx, func() error {
		opCtx, cancel := context.WithTimeout(ctx, gitops.DefaultLockBudget)
		defer cancel()
		versions, err := w.AppFileVersions(opCtx, envName, appName, valuesPath)
		if err != nil {
			return err
		}
		actions := make([]gitlab.CommitAction, 0, len(versions))
		for _, path := range sortedStringKeys(versions) {
			if expected[path] != versions[path] {
				return fmt.Errorf("模板文件 %s 已变更，不能继续清理: %w", path, ErrFileConflict)
			}
			actions = append(actions, gitlab.CommitAction{Action: "delete", FilePath: path, LastCommitID: versions[path]})
		}
		if len(actions) == 0 {
			return nil
		}
		message := fmt.Sprintf("chore(takeover): remove app template for %s in %s", appName, envName)
		_, err = w.client.CommitFiles(opCtx, w.projectID, w.branch, message, actions)
		deleted = err == nil
		return err
	})
	return deleted, err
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

// FilesFromTakeoverFiles 把 GenerateFiles 产物转为路径映射
func FilesFromTakeoverFiles(f *TakeoverFiles) map[string]string {
	return map[string]string{
		f.ChartPath:  f.ChartYAML,
		f.ValuesPath: f.ValuesYAML,
		f.MetaPath:   f.MetaYAML,
	}
}

// AppFilePaths 返回应用三件套的仓库路径（回滚删除用）：apps/<env>/<appName>/
func AppFilePaths(envName, appName string) []string {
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
