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
	mu       sync.Mutex
	files    map[string]map[string]string // branch -> path -> content
	branches map[string]bool
	mrs      []string
	commits  []string
	fail502  int // commits API 前 N 次返回 502（重试测试）
}

func newFakeGitLab() *fakeGitLab {
	return &fakeGitLab{
		files:    map[string]map[string]string{"main": {}},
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
					Action   string `json:"action"`
					FilePath string `json:"file_path"`
					Content  string `json:"content"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if f.files[body.Branch] == nil {
				f.files[body.Branch] = map[string]string{}
			}
			for _, act := range body.Actions {
				switch act.Action {
				case "create", "update":
					decoded, err := base64.StdEncoding.DecodeString(act.Content)
					if err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					f.files[body.Branch][act.FilePath] = string(decoded)
				case "delete":
					delete(f.files[body.Branch], act.FilePath)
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
			_, _ = w.Write([]byte(`{"file_path":"` + path + `","encoding":"base64","content":"` + base64.StdEncoding.EncodeToString([]byte(content)) + `"}`))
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
