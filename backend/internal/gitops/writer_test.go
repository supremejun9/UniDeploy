package gitops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/gitlab"
)

// fakeGitLab 内存 GitLab 仓库替身：按调用脚本注入提交错误，模拟乐观锁冲突与恢复
type fakeGitLab struct {
	mu      sync.Mutex
	files   map[string]*gitlab.File
	commits int
	// commitErrs 每次 CommitFiles 依次弹出（nil 表示成功），耗尽后恒成功
	commitErrs []error
}

func newFakeGitLab() *fakeGitLab {
	return &fakeGitLab{files: make(map[string]*gitlab.File)}
}

func (f *fakeGitLab) seed(path, content string) *fakeGitLab {
	f.files[path] = &gitlab.File{FilePath: path, Content: base64Of(content), LastCommitID: fmt.Sprintf("lc-%s", path)}
	return f
}

func (f *fakeGitLab) GetFile(_ context.Context, _, path, _ string) (*gitlab.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.files[path]
	if !ok {
		return nil, gitlab.ErrNotFound
	}
	cp := *fl
	return &cp, nil
}

func (f *fakeGitLab) CommitFiles(_ context.Context, _, _, _ string, actions []gitlab.CommitAction) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits++
	if len(f.commitErrs) > 0 {
		err := f.commitErrs[0]
		f.commitErrs = f.commitErrs[1:]
		if err != nil {
			return "", err
		}
	}
	for _, a := range actions {
		if a.Action == "delete" {
			delete(f.files, a.FilePath)
			continue
		}
		f.files[a.FilePath] = &gitlab.File{FilePath: a.FilePath, Content: base64.StdEncoding.EncodeToString([]byte(a.Content)), LastCommitID: fmt.Sprintf("lc-%d", f.commits)}
	}
	return fmt.Sprintf("sha-%d", f.commits), nil
}

func (f *fakeGitLab) commitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commits
}

// failingLocker 注入加锁失败
type failingLocker struct{}

func (failingLocker) Lock(context.Context, string) (func(), error) {
	return nil, errors.New("锁服务不可用")
}

// countingLocker 记录锁内最大并发持有数（恒为 1 即互斥成立）
type countingLocker struct {
	inner   Locker
	holders atomic.Int64
	maxSeen atomic.Int64
}

func (c *countingLocker) Lock(ctx context.Context, key string) (func(), error) {
	release, err := c.inner.Lock(ctx, key)
	if err != nil {
		return nil, err
	}
	cur := c.holders.Add(1)
	for {
		max := c.maxSeen.Load()
		if cur <= max || c.maxSeen.CompareAndSwap(max, cur) {
			break
		}
	}
	return func() {
		c.holders.Add(-1)
		release()
	}, nil
}

func TestWriteFileCreatesNewFile(t *testing.T) {
	repo := newFakeGitLab()
	w := NewGitLabWriter(repo, "team/repo", newMutexLocker(0))
	sha, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "image:\n  tag: v1", "deploy a")
	if err != nil {
		t.Fatal(err)
	}
	if sha == "" {
		t.Fatal("create 应返回 commit SHA")
	}
	got, err := repo.GetFile(context.Background(), "p", "apps/a/values.yaml", "main")
	if err != nil {
		t.Fatal(err)
	}
	if content, _ := got.DecodedContent(); content != "image:\n  tag: v1" {
		t.Fatalf("文件未落盘: %q", content)
	}
}

func TestWriteFileUpdatesWithOptimisticLock(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old")
	w := NewGitLabWriter(repo, "team/repo", newMutexLocker(0))
	sha, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if err != nil {
		t.Fatal(err)
	}
	if sha == "" {
		t.Fatal("update 应返回 commit SHA")
	}
	got, _ := repo.GetFile(context.Background(), "p", "apps/a/values.yaml", "main")
	if content, _ := got.DecodedContent(); content != "new" {
		t.Fatalf("文件未更新: %q", content)
	}
}

func TestWriteFilesSingleCommit(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old-a").seed("apps/a/Chart.yaml", "old-c")
	w := NewGitLabWriter(repo, "team/repo", newMutexLocker(0))
	sha, err := w.WriteFiles(context.Background(), "https://git.example/team/repo.git", "main", map[string]string{
		"apps/a/values.yaml": "new-a",
		"apps/a/Chart.yaml":  "new-c",
	}, "multi")
	if err != nil {
		t.Fatal(err)
	}
	if repo.commitCount() != 1 {
		t.Fatalf("多文件应单次原子提交，实际 %d 次", repo.commitCount())
	}
	if sha == "" {
		t.Fatal("应返回 commit SHA")
	}
}

func TestWriteSkipsWhenContentUnchanged(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "same")
	w := NewGitLabWriter(repo, "team/repo", newMutexLocker(0))
	sha, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "same", "noop")
	if err != nil {
		t.Fatal(err)
	}
	if sha != "" {
		t.Fatalf("内容一致应跳过提交返回空 SHA，实际 %q", sha)
	}
	if repo.commitCount() != 0 {
		t.Fatal("内容一致不应产生提交")
	}
}

func TestConflictRetriesAndSucceeds(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old")
	// 首次提交撞乐观锁冲突（模拟他人并发改过），重读后第二次成功
	repo.commitErrs = []error{fmt.Errorf("%w: last_commit_id 不匹配", gitlab.ErrBadRequest)}
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	sha, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if err != nil {
		t.Fatal(err)
	}
	if sha == "" {
		t.Fatal("重试成功应返回 SHA")
	}
	if repo.commitCount() != 2 {
		t.Fatalf("应提交 2 次（1 次冲突 + 1 次成功），实际 %d", repo.commitCount())
	}
}

func TestConflictRetryExhaustedFails(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old")
	conflict := fmt.Errorf("%w: last_commit_id 不匹配", gitlab.ErrBadRequest)
	repo.commitErrs = []error{conflict, conflict, conflict, conflict, conflict, conflict}
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	_, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if !errors.Is(err, ErrRetryExhausted) {
		t.Fatalf("重试耗尽应返回 ErrRetryExhausted，实际 %v", err)
	}
	if repo.commitCount() != 5 {
		t.Fatalf("最多尝试 5 次，实际 %d", repo.commitCount())
	}
}

// probeOnceClient 首次 GetFile 返回 404（模拟文件尚未创建），此后透传：
// 覆盖 create 同名新建竞态 → 400 → 重读转 update 的恢复路径
type probeOnceClient struct {
	inner WriterClient
	path  string
	after atomic.Bool
}

func (p *probeOnceClient) GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error) {
	if path == p.path && !p.after.Swap(true) {
		return nil, gitlab.ErrNotFound
	}
	return p.inner.GetFile(ctx, projectID, path, ref)
}

func (p *probeOnceClient) CommitFiles(ctx context.Context, projectID, branch, message string, actions []gitlab.CommitAction) (string, error) {
	return p.inner.CommitFiles(ctx, projectID, branch, message, actions)
}

func TestCreateRaceRetriesToUpdate(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "by-other")
	repo.commitErrs = []error{fmt.Errorf("%w: 文件已存在", gitlab.ErrBadRequest)}
	client := &probeOnceClient{inner: repo, path: "apps/a/values.yaml"}
	w := &gitLabWriter{client: client, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	sha, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "merged", "deploy a")
	if err != nil {
		t.Fatal(err)
	}
	if sha == "" {
		t.Fatal("竞态转 update 成功应返回 SHA")
	}
	got, _ := repo.GetFile(context.Background(), "p", "apps/a/values.yaml", "main")
	if content, _ := got.DecodedContent(); content != "merged" {
		t.Fatalf("文件未更新: %q", content)
	}
}

func TestNonConflictErrorFailsFast(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old")
	// 401 认证失败不重试
	repo.commitErrs = []error{fmt.Errorf("%w: bad token", gitlab.ErrUnauthorized)}
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	_, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if !errors.Is(err, gitlab.ErrUnauthorized) {
		t.Fatalf("非冲突错误应原样上抛，实际 %v", err)
	}
	if repo.commitCount() != 1 {
		t.Fatalf("非冲突错误不应重试，实际提交 %d 次", repo.commitCount())
	}
}

// 锁内操作预算耗尽：冲突持续时重试在预算内停止（不再空转消耗已过期的锁）
func TestRetryStopsWithinLockBudget(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old")
	conflict := fmt.Errorf("%w: last_commit_id 不匹配", gitlab.ErrBadRequest)
	repo.commitErrs = make([]error, 100)
	for i := range repo.commitErrs {
		repo.commitErrs[i] = conflict
	}
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 50, backoff: 20 * time.Millisecond, lockBudget: 80 * time.Millisecond}
	_, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if err == nil {
		t.Fatal("冲突持续时应报错")
	}
	if errors.Is(err, ErrRetryExhausted) {
		t.Fatal("锁内预算耗尽不应以重试耗尽收敛（预算应先到期）")
	}
	if n := repo.commitCount(); n > 10 {
		t.Fatalf("预算耗尽后应停止重试，实际提交尝试 %d 次", n)
	}
}

func TestLockFailureAbortsBeforeProbe(t *testing.T) {
	repo := newFakeGitLab()
	w := NewGitLabWriter(repo, "team/repo", failingLocker{})
	_, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml", "new", "deploy a")
	if err == nil {
		t.Fatal("加锁失败应报错")
	}
	if repo.commitCount() != 0 {
		t.Fatal("加锁失败不应触碰仓库")
	}
}

func TestNilLockerRejected(t *testing.T) {
	w := NewGitLabWriter(newFakeGitLab(), "team/repo", nil)
	if _, err := w.WriteFile(context.Background(), "u", "main", "p", "c", "m"); err == nil {
		t.Fatal("未装配锁的写入器应拒绝写入")
	}
}

func TestPatchFileAppliesToLatestContent(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "app:\n  name: a\nreplicas: 2\n")
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	// transform 只改 image.tag 行，保留其余内容
	sha, changed, err := w.PatchFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml",
		func(current string) (string, error) { return current + "image:\n  tag: v2\n", nil }, "patch")
	if err != nil {
		t.Fatal(err)
	}
	if !changed || sha == "" {
		t.Fatalf("patch 应产生提交: sha=%q changed=%v", sha, changed)
	}
	got, _ := repo.GetFile(context.Background(), "p", "apps/a/values.yaml", "main")
	content, _ := got.DecodedContent()
	if content != "app:\n  name: a\nreplicas: 2\nimage:\n  tag: v2\n" {
		t.Fatalf("patch 结果不符: %q", content)
	}
}

func TestPatchFileConflictRetriesOnFreshContent(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "base\n")
	// 首次提交撞冲突，模拟 transform 读取后被他人修改
	repo.commitErrs = []error{fmt.Errorf("%w: last_commit_id 不匹配", gitlab.ErrBadRequest)}
	// 第二次重读时文件已被他人追加字段——transform 基于新内容 patch，不得覆盖他人改动
	var reads atomic.Int64
	client := &countGetClient{inner: repo, path: "apps/a/values.yaml", onRead: func(n int64) {
		if n == 2 {
			repo.mu.Lock()
			repo.files["apps/a/values.yaml"] = &gitlab.File{FilePath: "apps/a/values.yaml", Content: base64Of("base\nowner: b\n"), LastCommitID: "lc-other"}
			repo.mu.Unlock()
		}
	}, reads: &reads}
	w := &gitLabWriter{client: client, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	sha, changed, err := w.PatchFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml",
		func(current string) (string, error) { return current + "image:\n  tag: v2\n", nil }, "patch")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("patch 应产生提交")
	}
	got, _ := repo.GetFile(context.Background(), "p", "apps/a/values.yaml", "main")
	content, _ := got.DecodedContent()
	if content != "base\nowner: b\nimage:\n  tag: v2\n" {
		t.Fatalf("冲突重试必须保留他人改动，实际: %q", content)
	}
	_ = sha
}

// countGetClient 统计 GetFile 次数并在指定次序回调
type countGetClient struct {
	inner  WriterClient
	path   string
	onRead func(n int64)
	reads  *atomic.Int64
}

func (c *countGetClient) GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error) {
	n := c.reads.Add(1)
	if path == c.path && c.onRead != nil {
		c.onRead(n)
	}
	return c.inner.GetFile(ctx, projectID, path, ref)
}

func (c *countGetClient) CommitFiles(ctx context.Context, projectID, branch, message string, actions []gitlab.CommitAction) (string, error) {
	return c.inner.CommitFiles(ctx, projectID, branch, message, actions)
}

func TestPatchFileNoChangeSkipsCommit(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "same\n")
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	_, changed, err := w.PatchFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml",
		func(current string) (string, error) { return current, nil }, "noop")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("无变化不应产生提交")
	}
	if repo.commitCount() != 0 {
		t.Fatal("无变化不应产生提交")
	}
}

func TestPatchFileTransformErrorAborts(t *testing.T) {
	repo := newFakeGitLab().seed("apps/a/values.yaml", "old\n")
	repo.commitErrs = []error{fmt.Errorf("%w: 冲突", gitlab.ErrBadRequest)}
	w := &gitLabWriter{client: repo, projectID: "team/repo", locker: newMutexLocker(0), maxAttempts: 5, backoff: time.Millisecond}
	_, _, err := w.PatchFile(context.Background(), "https://git.example/team/repo.git", "main", "apps/a/values.yaml",
		func(string) (string, error) { return "", errors.New("image tag 非法") }, "patch")
	if err == nil || err.Error() != "image tag 非法" {
		t.Fatalf("transform 错误应直接上抛，实际 %v", err)
	}
}

func base64Of(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestConcurrentWritersAllSucceed(t *testing.T) {
	repo := newFakeGitLab()
	locker := &countingLocker{inner: newMutexLocker(0)}
	w := NewGitLabWriter(repo, "team/repo", locker)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			content := fmt.Sprintf("app: a\ntag: v%d\n", i)
			if _, err := w.WriteFile(context.Background(), "https://git.example/team/repo.git", "main", fmt.Sprintf("apps/app-%d/values.yaml", i), content, "deploy"); err != nil {
				t.Errorf("并发写入 %d 失败: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if locker.maxSeen.Load() != 1 {
		t.Fatalf("锁内出现并发持有: max=%d", locker.maxSeen.Load())
	}
	if repo.commitCount() != 10 {
		t.Fatalf("10 个并发写入应全部提交，实际 %d", repo.commitCount())
	}
}

// 19b：锁续租丢失后 Writer 立即取消锁内操作并返回 ErrLockLost，
// 不把「无互斥保护下的写入」当成功（旧持有者不得在新持有者之后提交）
type lostLease struct{ lost chan struct{} }

func (l *lostLease) Release()              {}
func (l *lostLease) Lost() <-chan struct{} { return l.lost }

type lostLeaseLocker struct{ lost chan struct{} }

func (l *lostLeaseLocker) Lock(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (l *lostLeaseLocker) Acquire(context.Context, string) (Lease, error) {
	return &lostLease{lost: l.lost}, nil
}

// ctxAwareGitLab GetFile 阻塞到 ctx 取消或 gate 放开：模拟网络请求按 ctx 中止
type ctxAwareGitLab struct {
	started chan struct{}
	fake    *fakeGitLab
}

func (c *ctxAwareGitLab) GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error) {
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c *ctxAwareGitLab) CommitFiles(ctx context.Context, projectID, branch, message string, actions []gitlab.CommitAction) (string, error) {
	return c.fake.CommitFiles(ctx, projectID, branch, message, actions)
}

func TestWriterStopsWhenLeaseLost(t *testing.T) {
	lost := make(chan struct{})
	fake := newFakeGitLab()
	client := &ctxAwareGitLab{started: make(chan struct{}), fake: fake}
	w := NewGitLabWriter(client, "42", &lostLeaseLocker{lost: lost})
	go func() {
		<-client.started
		close(lost)
	}()
	_, err := w.WriteFiles(context.Background(), "https://git.example.com/t/r", "main",
		map[string]string{"a.yaml": "v1"}, "msg")
	if !errors.Is(err, ErrLockLost) {
		t.Fatalf("锁丢失应返回 ErrLockLost，实际: %v", err)
	}
	if fake.commitCount() != 0 {
		t.Fatalf("锁失效后不得提交，实际提交 %d 次", fake.commitCount())
	}
}
