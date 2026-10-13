// GitOps 并发防线集成测试：httptest 模拟 GitLab 乐观锁语义（update 必须携带
// 文件当前 last_commit_id，否则 400），验证多应用并发写同一仓库互不丢失。
// 不依赖数据库：锁用进程内 Mutex 与 miniredis 双路径验证。
package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/unideploy/unideploy/internal/gitlab"
	"github.com/unideploy/unideploy/internal/gitops"
)

// gitopsMockRepo 内存 GitLab 仓库：文件内容 + 按文件维度的 last_commit_id，
// update/delete 动作校验 last_commit_id 不匹配时返回 400（真实 GitLab 乐观锁语义）
type gitopsMockRepo struct {
	mu       sync.Mutex
	files    map[string]string
	commits  map[string]string // path → last commit id
	seq      int
	conflict int // >0 时接下来的 N 次 commits 直接 400（模拟持续性冲突）
	accepted int // 成功提交计数
	rejected int // 400 计数
}

func newGitopsMockRepo() *gitopsMockRepo {
	return &gitopsMockRepo{files: map[string]string{}, commits: map[string]string{}}
}

func (r *gitopsMockRepo) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/projects/", func(w http.ResponseWriter, req *http.Request) {
		// commits 提交：/projects/{id}/repository/commits
		if strings.HasSuffix(req.URL.Path, "/repository/commits") && req.Method == http.MethodPost {
			r.handleCommit(w, req)
			return
		}
		if !strings.Contains(req.URL.Path, "/repository/files/") {
			// GetBranch 等非文件请求：返回空成功
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{})
			return
		}
		if req.Method == http.MethodGet {
			parts := strings.SplitN(strings.TrimPrefix(req.URL.Path, "/api/v4/projects/"), "/repository/files/", 2)
			filePath, err := urlPathUnescape(parts[1])
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			content, ok := r.files[filePath]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(gitlab.File{
				FilePath:     filePath,
				Content:      base64.StdEncoding.EncodeToString([]byte(content)),
				LastCommitID: r.commits[filePath],
				CommitID:     r.commits[filePath],
			})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	return mux
}

// handleCommit 处理多文件单次提交：乐观锁校验（last_commit_id 过期即 400）、
// 冲突注入、文件落盘与 commit id 推进
func (r *gitopsMockRepo) handleCommit(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Branch  string `json:"branch"`
		Actions []struct {
			Action       string `json:"action"`
			FilePath     string `json:"file_path"`
			Content      string `json:"content"`
			LastCommitID string `json:"last_commit_id"`
		} `json:"actions"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conflict > 0 {
		r.conflict--
		r.rejected++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"last_commit_id 不匹配"}`))
		return
	}
	for _, a := range body.Actions {
		if a.Action == "create" {
			continue
		}
		// 乐观锁：文件自读取后被并发修改（last_commit_id 过期）即拒绝
		if r.commits[a.FilePath] != a.LastCommitID {
			r.rejected++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"a file has changed since the commit started being processed"}`))
			return
		}
	}
	r.seq++
	sha := fmt.Sprintf("sha-%d", r.seq)
	for _, a := range body.Actions {
		if a.Action == "delete" {
			delete(r.files, a.FilePath)
			delete(r.commits, a.FilePath)
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(a.Content)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.files[a.FilePath] = string(decoded)
		r.commits[a.FilePath] = sha
	}
	r.accepted++
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": sha})
}

func urlPathUnescape(s string) (string, error) {
	return url.PathUnescape(s)
}

// newGitopsWriter 装配指向 mock 仓库的写入器
func newGitopsWriter(t *testing.T, server *httptest.Server, locker gitops.Locker) gitops.Writer {
	t.Helper()
	return gitops.NewGitLabWriter(gitlab.NewClient(server.URL, "token", gitlab.WithRetries(1)), "team/config", locker)
}

// 场景 1：10 个应用并发写同一仓库的不同 values.yaml，全部成功无丢失
func TestGitOpsConcurrentDistinctFilesAllSucceed(t *testing.T) {
	repo := newGitopsMockRepo()
	server := httptest.NewServer(repo.handler())
	defer server.Close()
	w := newGitopsWriter(t, server, gitops.NewLocker(nil, 0, 0))

	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			content := fmt.Sprintf("app:\n  name: app-%d\n", i)
			_, err := w.WriteFile(context.Background(), "https://git.example/team/config.git", "master", fmt.Sprintf("apps/app-%d/values.yaml", i), content, "deploy")
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("应用 %d 并发写入失败: %v", i, err)
		}
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.accepted != 10 {
		t.Fatalf("应产生 10 次提交，实际 %d", repo.accepted)
	}
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("apps/app-%d/values.yaml", i)
		if got, ok := repo.files[p]; !ok || got != fmt.Sprintf("app:\n  name: app-%d\n", i) {
			t.Fatalf("文件 %s 内容丢失或不符: %q", p, got)
		}
	}
}

// 场景 2：2 个应用并发 patch 同一个 values.yaml，锁串行化 + 冲突重试保证双方改动都保留
func TestGitOpsConcurrentSameFilePatchKeepsBothChanges(t *testing.T) {
	repo := newGitopsMockRepo()
	repo.files["apps/shared/values.yaml"] = "base: true\n"
	repo.commits["apps/shared/values.yaml"] = "sha-0"
	server := httptest.NewServer(repo.handler())
	defer server.Close()
	w := newGitopsWriter(t, server, gitops.NewLocker(nil, 0, 0))

	var wg sync.WaitGroup
	for _, field := range []string{"appA", "appB"} {
		wg.Add(1)
		go func(field string) {
			defer wg.Done()
			_, _, err := w.PatchFile(context.Background(), "https://git.example/team/config.git", "master", "apps/shared/values.yaml",
				func(current string) (string, error) { return current + field + ": deployed\n", nil }, "deploy "+field)
			if err != nil {
				t.Errorf("patch %s 失败: %v", field, err)
			}
		}(field)
	}
	wg.Wait()

	repo.mu.Lock()
	defer repo.mu.Unlock()
	content := repo.files["apps/shared/values.yaml"]
	if !strings.Contains(content, "appA: deployed") || !strings.Contains(content, "appB: deployed") {
		t.Fatalf("并发 patch 丢失改动，最终内容: %q", content)
	}
}

// 场景 3：强制乐观锁冲突一次，自动重读重试后成功
func TestGitOpsConflictAutoRetrySucceeds(t *testing.T) {
	repo := newGitopsMockRepo()
	repo.conflict = 1
	server := httptest.NewServer(repo.handler())
	defer server.Close()
	w := newGitopsWriter(t, server, gitops.NewLocker(nil, 0, 0))

	sha, err := w.WriteFile(context.Background(), "https://git.example/team/config.git", "master", "apps/a/values.yaml", "tag: v1", "deploy")
	if err != nil {
		t.Fatalf("冲突重试后应成功: %v", err)
	}
	if sha == "" {
		t.Fatal("应返回 commit SHA")
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.rejected != 1 || repo.accepted != 1 {
		t.Fatalf("应 1 次 400 + 1 次成功，实际 rejected=%d accepted=%d", repo.rejected, repo.accepted)
	}
}

// 场景 4：冲突持续存在，重试耗尽后明确报错（不静默、不强制覆盖）
func TestGitOpsConflictExhaustedFailsExplicitly(t *testing.T) {
	repo := newGitopsMockRepo()
	repo.conflict = 100 // 持续冲突
	server := httptest.NewServer(repo.handler())
	defer server.Close()
	w := gitops.NewGitLabWriter(gitlab.NewClient(server.URL, "token", gitlab.WithRetries(1)), "team/config", gitops.NewLocker(nil, 0, 0), gitops.WithPolicy(gitops.WriterPolicy{MaxAttempts: 5}))

	_, err := w.WriteFile(context.Background(), "https://git.example/team/config.git", "master", "apps/a/values.yaml", "tag: v1", "deploy")
	if !errors.Is(err, gitops.ErrRetryExhausted) {
		t.Fatalf("重试耗尽应返回 ErrRetryExhausted，实际 %v", err)
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.accepted != 0 {
		t.Fatal("冲突未收敛不得产生提交")
	}
	if _, ok := repo.files["apps/a/values.yaml"]; ok {
		t.Fatal("冲突未收敛不得落盘任何内容")
	}
}

// 场景 5：Redis 分布式锁路径（miniredis）下 10 并发全部成功
func TestGitOpsConcurrentWithRedisLock(t *testing.T) {
	mr := miniredis.RunT(t)
	repo := newGitopsMockRepo()
	server := httptest.NewServer(repo.handler())
	defer server.Close()
	locker := gitops.NewLocker(redis.NewClient(&redis.Options{Addr: mr.Addr()}), 30*time.Second, 10*time.Second)
	w := newGitopsWriter(t, server, locker)

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := w.WriteFile(context.Background(), "https://git.example/team/config.git", "master", fmt.Sprintf("apps/svc-%d/values.yaml", i), fmt.Sprintf("tag: v%d\n", i), "deploy")
			if err != nil {
				t.Errorf("Redis 锁下并发写入 %d 失败: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	if repo.accepted != 10 {
		t.Fatalf("Redis 锁下应 10 次提交全部成功，实际 %d", repo.accepted)
	}
}
