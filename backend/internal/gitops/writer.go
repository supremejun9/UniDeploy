package gitops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/pkg/logger"
)

// DefaultMaxAttempts 单次写入的最大提交尝试次数（含首次）：
// 检测到 last_commit_id 乐观锁冲突（GitLab 400）时重读重试，超过即报错
const DefaultMaxAttempts = 5

// defaultBackoff 重试退避基数：实际延迟按 100ms、200ms、400ms、800ms 指数递增
const defaultBackoff = 100 * time.Millisecond

// LockBudgetMargin 锁内操作预算相对锁 TTL 预留的释放余量：
// 预算耗尽即停止重试并释放，避免锁被 TTL 回收后继续在无互斥状态下写入
const LockBudgetMargin = 5 * time.Second

// DefaultLockBudget 默认锁内操作预算（默认 TTL 30s 预留 5s）
const DefaultLockBudget = DefaultTTL - LockBudgetMargin

// WriterPolicy 写入器运行策略（main 装配点传入）：重试上限与锁内操作预算。
// LockBudget 必须小于锁 TTL（推荐 TTL - LockBudgetMargin）。
type WriterPolicy struct {
	MaxAttempts int
	LockBudget  time.Duration
}

// ErrRetryExhausted 乐观锁冲突重试耗尽：并发修改未收敛，需人工介入。
// 与强制覆盖（--force 类语义）相对——宁可失败也绝不静默覆盖他人改动。
var ErrRetryExhausted = errors.New("GitOps 写入冲突重试耗尽")

// WriterClient GitOps 写入所需的最小 GitLab 能力（复用 gitlab.Client，便于测试替身）
type WriterClient interface {
	GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error)
	CommitFiles(ctx context.Context, projectID, branch, message string, actions []gitlab.CommitAction) (string, error)
}

// Writer GitOps 原子写入接口。内部完成 加锁 → 读取最新版本 → 单次原子提交 →
// 冲突重读重试。repoURL 仅用于锁 key（同仓库的所有写入互斥）；projectID 在
// 构造时绑定（调用方已完成仓库到凭据的解析）。
type Writer interface {
	// WriteFile 原子写入单个文件，返回 commit SHA；内容与仓库一致时跳过提交返回空 SHA
	WriteFile(ctx context.Context, repoURL, branch, path, content, message string) (string, error)
	// WriteFiles 原子写入多个文件（同一次 commit），返回 commit SHA
	WriteFiles(ctx context.Context, repoURL, branch string, files map[string]string, message string) (string, error)
	// PatchFile 读-改-写单文件：transform 应用到最新内容，乐观锁冲突时基于
	// 最新内容重新应用 transform 重试（只保留 transform 声明的改动，不覆盖
	// 他人对其他字段的修改）。changed=false 表示 patch 后内容无变化。
	PatchFile(ctx context.Context, repoURL, branch, path string, transform func(current string) (string, error), message string) (sha string, changed bool, err error)
}

// WriterOption 写入器可选配置
type WriterOption func(*gitLabWriter)

// WithPolicy 装配运行策略（重试上限 + 锁内操作预算，main 装配点传入）
func WithPolicy(p WriterPolicy) WriterOption {
	return func(w *gitLabWriter) {
		if p.MaxAttempts > 0 {
			w.maxAttempts = p.MaxAttempts
		}
		if p.LockBudget > 0 {
			w.lockBudget = p.LockBudget
		}
	}
}

// NewGitLabWriter 装配基于 GitLab commits API 的写入器。
// locker 为 nil 视为配置错误（并发防线缺失），不提供无锁降级：
// 多副本部署必须装配 Redis 锁（NewLocker），单副本可装配进程内 Mutex。
func NewGitLabWriter(client WriterClient, projectID string, locker Locker, opts ...WriterOption) Writer {
	w := &gitLabWriter{client: client, projectID: projectID, locker: locker, maxAttempts: DefaultMaxAttempts, backoff: defaultBackoff, lockBudget: DefaultLockBudget}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

type gitLabWriter struct {
	client      WriterClient
	projectID   string
	locker      Locker
	maxAttempts int
	backoff     time.Duration
	// lockBudget 锁内操作预算：获取锁后派生子 ctx 限时，预算耗尽停止重试
	// 并释放锁，防止锁被 TTL 回收后仍在无互斥状态下继续写入
	lockBudget time.Duration
}

func (w *gitLabWriter) WriteFile(ctx context.Context, repoURL, branch, path, content, message string) (string, error) {
	return w.WriteFiles(ctx, repoURL, branch, map[string]string{path: content}, message)
}

func (w *gitLabWriter) WriteFiles(ctx context.Context, repoURL, branch string, files map[string]string, message string) (string, error) {
	if len(files) == 0 {
		return "", errors.New("GitOps 写入文件列表为空")
	}
	sha, _, err := w.withLockRetry(ctx, repoURL, "写入", func(opCtx context.Context, attempt int) (string, bool, error) {
		sha, err := w.commitOnce(opCtx, branch, files, message)
		return sha, false, err
	})
	return sha, err
}

// unchanged 信号由 attempt 返回值表达（WriteFiles 恒 false，PatchFile 无变化时 true）

// ErrLockBudgetExhausted 锁内操作预算耗尽：锁即将/已被 TTL 回收，继续写失去
// 互斥保护而停止重试。与 ErrRetryExhausted（冲突未收敛）区分：前者提示
// 操作过慢/预算过小，后者提示并发冲突需人工核对
var ErrLockBudgetExhausted = errors.New("GitOps 锁内操作预算耗尽")

// withLockRetry 锁 + 预算 + 冲突重试骨架（WriteFiles/PatchFile 共用，单点演进）。
// attempt 返回非 gitlab.ErrBadRequest 错误立即上抛；400 冲突按指数退避重读重试；
// unchanged=true 表示内容无变化无需提交（透传给调用方，不产生重试）；
// 预算耗尽以 ErrLockBudgetExhausted 收敛（容忍 lastErr 为 nil 的首试竞态窗口）。
func (w *gitLabWriter) withLockRetry(ctx context.Context, repoURL, op string, attempt func(opCtx context.Context, attempt int) (sha string, unchanged bool, err error)) (string, bool, error) {
	if w.locker == nil {
		return "", false, errors.New("GitOps 写入器未装配锁（多副本部署必须启用 Redis 锁，单副本可用进程内 Mutex）")
	}
	lockKey := LockKey(repoURL)
	// 优先使用可续租租约：续租失败（Redis 故障/锁过期被抢占）立即取消锁内
	// 操作，旧持有者停止一切读取与提交（19b：旧持有者不得在新持有者之后写入）
	var lost <-chan struct{}
	var lockLost atomic.Bool
	if ll, ok := w.locker.(LeaseLocker); ok {
		lease, err := ll.Acquire(ctx, lockKey)
		if err != nil {
			return "", false, fmt.Errorf("等待仓库锁失败: %w", err)
		}
		defer lease.Release()
		lost = lease.Lost()
	} else {
		release, err := w.locker.Lock(ctx, lockKey)
		if err != nil {
			return "", false, fmt.Errorf("等待仓库锁失败: %w", err)
		}
		defer release()
	}
	logger.L.Info("GitOps "+op+"加锁", zap.String("lock", lockKey))

	// 锁内操作限时：预算耗尽即停止（锁即将/已被 TTL 回收，继续写失去互斥保护）
	opCtx, cancelBudget := w.withinLockBudget(ctx)
	defer cancelBudget()
	if lost != nil {
		watchDone := make(chan struct{})
		defer close(watchDone)
		go func() {
			select {
			case <-lost:
				lockLost.Store(true)
				cancelBudget()
			case <-watchDone:
			}
		}()
	}
	// lockStopErr 锁失效优先于预算/冲突错误：调用方应把它当「不可重试，需重排队」
	lockStopErr := func(lastErr error) error {
		if lockLost.Load() {
			if lastErr != nil {
				return fmt.Errorf("%w: 已取消锁内操作 (%w)", ErrLockLost, lastErr)
			}
			return ErrLockLost
		}
		return w.budgetExhausted(lastErr)
	}

	var lastErr error
	for n := 1; n <= w.maxAttempts; n++ {
		sha, unchanged, err := attempt(opCtx, n)
		if err == nil {
			if n > 1 && !unchanged {
				logger.L.Info("GitOps 冲突重试成功", zap.String("lock", lockKey), zap.String("op", op), zap.Int("attempt", n))
			}
			return sha, unchanged, nil
		}
		// 仅乐观锁冲突（GitLab 400：last_commit_id 过期 / create 撞同名新建）可重试；
		// 认证、权限、网络等错误如实上抛
		if !errors.Is(err, gitlab.ErrBadRequest) {
			if opCtx.Err() != nil && lockLost.Load() {
				return "", false, lockStopErr(err)
			}
			return "", false, err
		}
		if opCtx.Err() != nil {
			return "", false, lockStopErr(lastErr)
		}
		lastErr = err
		if n < w.maxAttempts {
			delay := w.backoff << (n - 1)
			logger.L.Warn("GitOps 并发修改冲突，退避后重读重试",
				zap.String("lock", lockKey), zap.String("op", op), zap.Int("attempt", n), zap.Duration("delay", delay), zap.Error(err))
			select {
			case <-time.After(delay):
			case <-opCtx.Done():
				return "", false, lockStopErr(lastErr)
			}
		}
	}
	return "", false, fmt.Errorf("%w: 连续 %d 次检测到并发修改冲突，请人工核对仓库状态 (%w)", ErrRetryExhausted, w.maxAttempts, lastErr)
}

// budgetExhausted 预算耗尽错误构造；首次尝试即遇预算到期的竞态窗口时 lastErr 为 nil
func (w *gitLabWriter) budgetExhausted(lastErr error) error {
	if lastErr == nil {
		return fmt.Errorf("%w: 锁内操作未能在预算内完成，请检查 GitLab 响应或调大 GITOPS_LOCK_TIMEOUT", ErrLockBudgetExhausted)
	}
	return fmt.Errorf("%w: 已停止重试 (%w)", ErrLockBudgetExhausted, lastErr)
}

// withinLockBudget 派生锁内操作子 ctx；预算未配置时沿用原 ctx
func (w *gitLabWriter) withinLockBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	if w.lockBudget <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, w.lockBudget)
}

// commitOnce 锁内单次尝试：逐文件读取最新版本构建动作集，一次 commits API 原子提交。
// 冲突（文件在读取与提交之间被并发修改）以 gitlab.ErrBadRequest 返回，由上层重试。
func (w *gitLabWriter) commitOnce(ctx context.Context, branch string, files map[string]string, message string) (string, error) {
	actions := make([]gitlab.CommitAction, 0, len(files))
	for _, path := range sortedPaths(files) {
		existing, err := w.client.GetFile(ctx, w.projectID, path, branch)
		switch {
		case err == nil:
			current, err := existing.DecodedContent()
			if err != nil {
				return "", fmt.Errorf("读取已有文件 %s 失败: %w", path, err)
			}
			if current == files[path] {
				continue // 内容一致，跳过（幂等）
			}
			// last_commit_id 乐观锁：GitLab 端校验文件自读取后未被并发修改
			actions = append(actions, gitlab.CommitAction{Action: "update", FilePath: path, Content: files[path], LastCommitID: existing.LastCommitID})
		case errors.Is(err, gitlab.ErrNotFound):
			// create 不支持乐观锁，同名新建竞态由 GitLab 400 兜底后重读转 update
			actions = append(actions, gitlab.CommitAction{Action: "create", FilePath: path, Content: files[path]})
		default:
			return "", fmt.Errorf("探测文件 %s 失败: %w", path, err)
		}
	}
	if len(actions) == 0 {
		logger.L.Info("GitOps 写入内容无变化，跳过提交", zap.String("branch", branch))
		return "", nil
	}
	sha, err := w.client.CommitFiles(ctx, w.projectID, branch, message, actions)
	if err != nil {
		return "", err
	}
	logger.L.Info("GitOps 提交成功", zap.String("branch", branch), zap.String("commit", sha), zap.Int("files", len(actions)))
	return sha, nil
}

// PatchFile 读-改-写：锁内循环「读最新内容 → transform → 提交」，400 冲突重读重试。
// transform 返回错误立即中止（不重试）——业务校验错误重试无意义；
// 冲突重试时 transform 基于最新内容重新应用，其他应用对文件其余部分的
// 并发修改得以保留（这是与整文件覆盖式写入的本质区别）。
func (w *gitLabWriter) PatchFile(ctx context.Context, repoURL, branch, path string, transform func(current string) (string, error), message string) (string, bool, error) {
	if transform == nil {
		return "", false, errors.New("GitOps patch transform 为空")
	}
	sha, unchanged, err := w.withLockRetry(ctx, repoURL, "patch", func(opCtx context.Context, attempt int) (string, bool, error) {
		existing, err := w.client.GetFile(opCtx, w.projectID, path, branch)
		if err != nil && !errors.Is(err, gitlab.ErrNotFound) {
			return "", false, fmt.Errorf("读取文件 %s 失败: %w", path, err)
		}
		current := ""
		var lastCommitID string
		if existing != nil {
			if current, err = existing.DecodedContent(); err != nil {
				return "", false, fmt.Errorf("解码文件 %s 失败: %w", path, err)
			}
			lastCommitID = existing.LastCommitID
		}
		updated, err := transform(current)
		if err != nil {
			return "", false, err
		}
		if updated == current {
			logger.L.Info("GitOps patch 无变化，跳过提交", zap.String("branch", branch), zap.String("path", path))
			return "", true, nil
		}
		action := "update"
		if existing == nil {
			action = "create"
		}
		sha, err := w.client.CommitFiles(opCtx, w.projectID, branch, message, []gitlab.CommitAction{{Action: action, FilePath: path, Content: updated, LastCommitID: lastCommitID}})
		return sha, false, err
	})
	// withLockRetry 第二返回值为 unchanged（true=无变化），对外 changed 语义相反
	return sha, !unchanged, err
}

func sortedPaths(files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}
