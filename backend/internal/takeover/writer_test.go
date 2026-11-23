package takeover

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

	"github.com/unideploy/unideploy/internal/gitlab"
)

// fakeGitLab 模板仓 mock：内存文件系统 + commits API + 分支 + MR
type fakeGitLab struct {
	mu         sync.Mutex
	files      map[string]map[string]string // branch -> path -> content
	versions   map[string]map[string]string // branch -> path -> last_commit_id（每次提交递增）
	versionSeq int
	updates    map[string]string // path -> commits 请求 update/delete 动作携带的 last_commit_id
	branches   map[string]bool
	mrs        []string
	commits    []string
	fail502    int // commits API 前 N 次返回 502（重试测试）
}

func newFakeGitLab() *fakeGitLab {
	return &fakeGitLab{
		files:    map[string]map[string]string{"main": {}},
		versions: map[string]map[string]string{"main": {}},
		updates:  map[string]string{},
		branches: map[string]bool{"main": true},
	}
}

func (f *fakeGitLab) fileRef(path, ref string) string {
	content, ok := f.files[ref][path]
	if !ok {
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(content))
}

func (f *fakeGitLab) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/repository/commits") && r.Method == http.MethodPost:
			if f.fail502 > 0 {
				f.fail502--
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			var body struct {
				Branch        string `json:"branch"`
				CommitMessage string `json:"commit_message"`
				Actions       []struct {
					Action       string `json:"action"`
					FilePath     string `json:"file_path"`
					Content      string `json:"content"`
					LastCommitID string `json:"last_commit_id"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if f.files[body.Branch] == nil {
				f.files[body.Branch] = map[string]string{}
			}
			if f.versions[body.Branch] == nil {
				f.versions[body.Branch] = map[string]string{}
			}
			// 模拟 GitLab 乐观锁：update/delete 携带的 last_commit_id 与当前版本不符时整批 400；
			// create 撞已存在文件（并发新建竞态）同样整批 400
			for _, act := range body.Actions {
				if act.Action == "create" {
					if _, exists := f.files[body.Branch][act.FilePath]; exists {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"message":"` + act.FilePath + ` already exists"}`))
						return
					}
					continue
				}
				if act.Action != "update" && act.Action != "delete" {
					continue
				}
				if act.LastCommitID != "" {
					f.updates[act.FilePath] = act.LastCommitID
					if cur := f.versions[body.Branch][act.FilePath]; cur != act.LastCommitID {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"message":"` + act.FilePath + ` last_commit_id does not match (expected ` + cur + `)"}`))
						return
					}
				}
			}
			f.versionSeq++
			for _, act := range body.Actions {
				switch act.Action {
				case "create", "update":
					decoded, err := base64.StdEncoding.DecodeString(act.Content)
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					f.files[body.Branch][act.FilePath] = string(decoded)
					f.versions[body.Branch][act.FilePath] = fmt.Sprintf("c%d", f.versionSeq)
				case "delete":
					delete(f.files[body.Branch], act.FilePath)
					delete(f.versions[body.Branch], act.FilePath)
				}
			}
			sha := fmt.Sprintf("sha-%d", len(f.commits)+1)
			f.commits = append(f.commits, body.Branch+"|"+body.CommitMessage)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"` + sha + `"}`))
		case strings.Contains(r.URL.Path, "/repository/files/") && r.Method == http.MethodGet:
			// /projects/x/repository/files/<encoded path>?ref=branch
			parts := strings.Split(r.URL.Path, "/repository/files/")
			encoded := parts[len(parts)-1]
			path, err := urlUnescape(encoded)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			ref := r.URL.Query().Get("ref")
			content, ok := f.files[ref][path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"file_path":"` + path + `","last_commit_id":"` + f.versions[ref][path] + `","encoding":"base64","content":"` + base64.StdEncoding.EncodeToString([]byte(content)) + `"}`))
		case strings.HasSuffix(r.URL.Path, "/repository/branches") && r.Method == http.MethodPost:
			branch := r.URL.Query().Get("branch")
			ref := r.URL.Query().Get("ref")
			if f.branches[branch] {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.branches[branch] = true
			src := f.files[ref]
			copied := map[string]string{}
			for k, v := range src {
				copied[k] = v
			}
			f.files[branch] = copied
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"` + branch + `"}`))
		case strings.HasSuffix(r.URL.Path, "/repository/branches") && r.Method == http.MethodGet:
			names := make([]string, 0, len(f.branches))
			for b := range f.branches {
				names = append(names, `{"name":"`+b+`"}`)
			}
			_, _ = w.Write([]byte("[" + strings.Join(names, ",") + "]"))
		case strings.HasSuffix(r.URL.Path, "/merge_requests") && r.Method == http.MethodPost:
			f.mrs = append(f.mrs, r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"iid":1,"web_url":"https://gitlab.example.com/team/repo/-/merge_requests/1"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}
}

func urlUnescape(s string) (string, error) {
	return url.PathUnescape(s)
}

func sampleFiles() AppTemplateFiles {
	return AppTemplateFiles{
		AppName:   "office-bpm",
		Namespace: "kr-local",
		Files: map[string]string{
			"apps/office-bpm/Chart.yaml":  "chart-content\n",
			"apps/office-bpm/values.yaml": "values-content\n",
			"apps/office-bpm/meta.yaml":   "meta-content\n",
		},
	}
}

func TestWriteNormal(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	client := gitlab.NewClient(srv.URL, "tok")
	writer := NewTemplateWriter(client, "team/repo", "main")

	result, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{})
	if err != nil {
		t.Fatalf("写入应成功: %v", err)
	}
	if result.Skipped {
		t.Fatalf("首次写入不应 skipped")
	}
	if result.CommitSHA == "" || !strings.HasPrefix(result.CommitSHA, "sha-") {
		t.Fatalf("应返回 commit SHA: %q", result.CommitSHA)
	}
	if result.Branch != "main" {
		t.Fatalf("默认写入 main 分支: %s", result.Branch)
	}
	// 三件套落在 apps/<name>/ 下
	for _, path := range []string{"apps/office-bpm/Chart.yaml", "apps/office-bpm/values.yaml", "apps/office-bpm/meta.yaml"} {
		if _, ok := fake.files["main"][path]; !ok {
			t.Errorf("缺少文件 %s", path)
		}
	}
	// commit message 格式
	if !strings.Contains(fake.commits[0], "chore(takeover): add app template for office-bpm in kr-local") {
		t.Errorf("commit message 格式错误: %s", fake.commits[0])
	}
}

func TestWriteIdempotent(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	if _, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{}); err != nil {
		t.Fatalf("首次写入应成功: %v", err)
	}
	firstCommits := len(fake.commits)
	result, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{})
	if err != nil {
		t.Fatalf("重复写入应成功: %v", err)
	}
	if !result.Skipped || result.CommitSHA != "" {
		t.Fatalf("内容完全相同应 skipped 且无新提交: %+v", result)
	}
	if len(fake.commits) != firstCommits {
		t.Fatalf("不应产生新提交")
	}
}

func TestWriteConflictWithoutOverwrite(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	if _, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{}); err != nil {
		t.Fatalf("首次写入应成功: %v", err)
	}
	// 内容不同的三件套
	changed := sampleFiles()
	for k, v := range changed.Files {
		changed.Files[k] = v + "\n# changed\n"
	}
	_, err := writer.Write(context.Background(), changed, WriteOptions{})
	if !errors.Is(err, ErrFileConflict) {
		t.Fatalf("内容不同且未 overwrite 应报 ErrFileConflict: %v", err)
	}
}

func TestWriteOverwrite(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	if _, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{}); err != nil {
		t.Fatalf("首次写入应成功: %v", err)
	}
	changed := sampleFiles()
	for k, v := range changed.Files {
		changed.Files[k] = v + "\n# changed\n"
	}
	result, err := writer.Write(context.Background(), changed, WriteOptions{Overwrite: true})
	if err != nil {
		t.Fatalf("overwrite 写入应成功: %v", err)
	}
	if result.Skipped || result.CommitSHA == "" {
		t.Fatalf("overwrite 应产生新提交: %+v", result)
	}
}

func TestWriteCreateMR(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	result, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{CreateMR: true})
	if err != nil {
		t.Fatalf("MR 写入应成功: %v", err)
	}
	if result.Branch == "main" || !strings.HasPrefix(result.Branch, "takeover/office-bpm-") {
		t.Fatalf("MR 模式应写入 takeover/ 分支: %s", result.Branch)
	}
	if result.MRURL == "" {
		t.Fatalf("应返回 MR URL")
	}
	if _, ok := fake.files["main"]["apps/office-bpm/values.yaml"]; ok {
		t.Fatalf("main 分支不应被写入（MR 模式）")
	}
}

func TestWriteCommitRetry(t *testing.T) {
	fake := newFakeGitLab()
	fake.fail502 = 2 // 前两次 502，第三次成功
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	result, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{})
	if err != nil {
		t.Fatalf("502 重试后应成功: %v", err)
	}
	if result.CommitSHA == "" {
		t.Fatalf("应返回 commit SHA")
	}
}

func TestWriteUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "bad"), "team/repo", "main")
	_, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{})
	if !errors.Is(err, gitlab.ErrUnauthorized) {
		t.Fatalf("应透传 ErrUnauthorized: %v", err)
	}
}

func TestDeleteAppFilesOnlyDeletesBoundDirectory(t *testing.T) {
	envPaths, legacyPaths := AppFilePaths("dev", "office-bpm"), LegacyAppFilePaths("office-bpm")
	for _, tc := range []struct {
		name               string
		selected, retained []string
	}{
		{"environment", envPaths, legacyPaths},
		{"legacy", legacyPaths, envPaths},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeGitLab()
			for _, path := range append(append([]string{}, tc.selected...), tc.retained...) {
				fake.files["main"][path] = "content\n"
				fake.versions["main"][path] = "c0"
			}
			srv := httptest.NewServer(fake.handler())
			defer srv.Close()
			writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")
			ctx := context.Background()
			before, err := writer.AppFileVersions(ctx, "dev", "office-bpm", tc.selected[1])
			if err != nil || len(before) != 3 {
				t.Fatalf("读取绑定目录版本失败: %v %v", before, err)
			}
			deleted, err := writer.DeleteAppFiles(ctx, "dev", "office-bpm", tc.selected[1], before)
			if err != nil || !deleted {
				t.Fatalf("删除应成功: deleted=%v err=%v", deleted, err)
			}
			for _, path := range tc.selected {
				if _, ok := fake.files["main"][path]; ok || fake.updates[path] != "c0" {
					t.Errorf("文件应带版本删除: %s", path)
				}
			}
			for _, path := range tc.retained {
				if _, ok := fake.files["main"][path]; !ok {
					t.Errorf("未绑定文件应保留: %s", path)
				}
			}
			deleted, err = writer.DeleteAppFiles(ctx, "dev", "office-bpm", tc.selected[1], before)
			if err != nil || deleted || len(fake.commits) != 1 {
				t.Fatalf("重复删除应幂等: deleted=%v err=%v commits=%d", deleted, err, len(fake.commits))
			}
		})
	}
}

func TestDeleteAppFilesRejectsChangedOrUnversionedFiles(t *testing.T) {
	for _, version := range []string{"changed", ""} {
		t.Run(version, func(t *testing.T) {
			fake := newFakeGitLab()
			paths := AppFilePaths("dev", "office-bpm")
			fake.files["main"][paths[1]] = "new content"
			fake.versions["main"][paths[1]] = version
			srv := httptest.NewServer(fake.handler())
			defer srv.Close()
			writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")
			_, err := writer.DeleteAppFiles(context.Background(), "dev", "office-bpm", paths[1], map[string]string{paths[1]: "old"})
			if !errors.Is(err, ErrFileConflict) || len(fake.commits) != 0 {
				t.Fatalf("版本缺失或变化时不得删除: %v, commits=%v", err, fake.commits)
			}
		})
	}
}

// racingClient 在 GetFile 返回后触发一次回调，模拟 GetFile 与 CommitFiles 之间的并发提交
type racingClient struct {
	WriterClient
	onGetFile        func()
	onGetFileMissing func() // GetFile 返回 NotFound 后触发一次，模拟探测与提交之间的并发创建
}

func (c *racingClient) GetFile(ctx context.Context, projectID, path, ref string) (*gitlab.File, error) {
	f, err := c.WriterClient.GetFile(ctx, projectID, path, ref)
	if err == nil && c.onGetFile != nil {
		c.onGetFile()
		c.onGetFile = nil
	}
	if err != nil && c.onGetFileMissing != nil {
		c.onGetFileMissing()
		c.onGetFileMissing = nil
	}
	return f, err
}

func TestWrite_UpdateCarriesLastCommitID(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	writer := NewTemplateWriter(gitlab.NewClient(srv.URL, "tok"), "team/repo", "main")

	if _, err := writer.Write(context.Background(), sampleFiles(), WriteOptions{}); err != nil {
		t.Fatalf("首次写入应成功: %v", err)
	}
	before := make(map[string]string, 3)
	for _, path := range []string{"apps/office-bpm/Chart.yaml", "apps/office-bpm/values.yaml", "apps/office-bpm/meta.yaml"} {
		if before[path] = fake.versions["main"][path]; before[path] == "" {
			t.Fatalf("GetFile 应返回 last_commit_id: %s", path)
		}
	}
	changed := sampleFiles()
	for k, v := range changed.Files {
		changed.Files[k] = v + "\n# changed\n"
	}
	if _, err := writer.Write(context.Background(), changed, WriteOptions{Overwrite: true}); err != nil {
		t.Fatalf("overwrite 写入应成功: %v", err)
	}
	for path, ver := range before {
		if fake.updates[path] != ver {
			t.Errorf("update action 应携带 last_commit_id=%s: %s=%q", ver, path, fake.updates[path])
		}
	}
}

func TestWrite_ConcurrentUpdateRejected(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	base := gitlab.NewClient(srv.URL, "tok")
	conflictPath := "apps/office-bpm/Chart.yaml"
	racing := &racingClient{WriterClient: base, onGetFile: func() {
		// 模拟并发接管抢先提交：内容与版本同时前移
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.files["main"][conflictPath] += "# concurrent commit\n"
		fake.versionSeq++
		fake.versions["main"][conflictPath] = fmt.Sprintf("c%d", fake.versionSeq)
	}}

	if _, err := NewTemplateWriter(base, "team/repo", "main").Write(context.Background(), sampleFiles(), WriteOptions{}); err != nil {
		t.Fatalf("首次写入应成功: %v", err)
	}
	changed := sampleFiles()
	for k, v := range changed.Files {
		changed.Files[k] = v + "\n# changed\n"
	}
	_, err := NewTemplateWriter(racing, "team/repo", "main").Write(context.Background(), changed, WriteOptions{Overwrite: true})
	if !errors.Is(err, ErrFileConflict) {
		t.Fatalf("并发冲突应报 ErrFileConflict: %v", err)
	}
	if !strings.Contains(err.Error(), "并发") {
		t.Errorf("错误信息应含并发冲突提示: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !strings.HasSuffix(fake.files["main"][conflictPath], "# concurrent commit\n") {
		t.Errorf("并发版本内容不应被静默覆盖: %q", fake.files["main"][conflictPath])
	}
}

func TestWrite_ConcurrentCreateRejected(t *testing.T) {
	fake := newFakeGitLab()
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	base := gitlab.NewClient(srv.URL, "tok")
	conflictPath := "apps/office-bpm/Chart.yaml"
	racing := &racingClient{WriterClient: base, onGetFileMissing: func() {
		// 模拟 GetFile(NotFound) 与 commits 之间并发方抢先 create 同名文件
		fake.mu.Lock()
		defer fake.mu.Unlock()
		fake.files["main"][conflictPath] = "raced-in\n"
		fake.versionSeq++
		fake.versions["main"][conflictPath] = fmt.Sprintf("c%d", fake.versionSeq)
	}}

	// 全新建三件套：探测时均不存在，提交时 create 撞并发创建的文件应 400 转可重试冲突
	_, err := NewTemplateWriter(racing, "team/repo", "main").Write(context.Background(), sampleFiles(), WriteOptions{})
	if !errors.Is(err, ErrFileConflict) {
		t.Fatalf("create 竞态应报 ErrFileConflict: %v", err)
	}
	if !strings.Contains(err.Error(), "并发创建") {
		t.Errorf("错误信息应含并发创建提示: %v", err)
	}
	if !strings.Contains(err.Error(), conflictPath) {
		t.Errorf("错误信息应含冲突路径 %s: %v", conflictPath, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.files["main"][conflictPath]; got != "raced-in\n" {
		t.Errorf("并发创建的内容不应被静默覆盖: %q", got)
	}
}
