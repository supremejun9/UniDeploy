package gitlab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func newTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(handler)
}

func TestTestConnection(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/user" {
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
		}
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			t.Errorf("PRIVATE-TOKEN header missing")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":1,"username":"u"}`))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	if err := c.TestConnection(context.Background()); err != nil {
		t.Fatalf("TestConnection 应成功: %v", err)
	}
}

func TestTestConnectionUnauthorized(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "bad")
	err := c.TestConnection(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("应返回 ErrUnauthorized, got: %v", err)
	}
}

func TestTestCloneAccess(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/devops/gitops-configs/info/refs" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("service") != "git-upload-pack" {
			t.Errorf("service 参数应为 git-upload-pack: %s", r.URL.RawQuery)
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "oauth2" || pass != "tok" {
			t.Errorf("应使用 Basic 认证 oauth2:tok，实际 ok=%v user=%s", ok, user)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("# service=git-upload-pack\n"))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	if err := c.TestCloneAccess(context.Background(), srv.URL+"/devops/gitops-configs.git"); err != nil {
		t.Fatalf("TestCloneAccess 应成功: %v", err)
	}
}

func TestTestCloneAccessReadonlyTokenForbiddenOnUser(t *testing.T) {
	// 只读克隆 Token 场景：GET /user 403 但 info/refs 200——TestConnection 失败、TestCloneAccess 成功
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/user" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	if err := c.TestConnection(context.Background()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("只读 Token 查 /user 应 403: %v", err)
	}
	if err := c.TestCloneAccess(context.Background(), srv.URL+"/team/repo.git"); err != nil {
		t.Fatalf("只读 Token 克隆协商应成功: %v", err)
	}
}

func TestTestCloneAccessErrors(t *testing.T) {
	cases := []struct {
		name string
		code int
		want error
	}{
		{"401 认证失败", http.StatusUnauthorized, ErrUnauthorized},
		{"403 无克隆权限", http.StatusForbidden, ErrForbidden},
		{"404 仓库不可见", http.StatusNotFound, ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
			})
			defer srv.Close()
			c := NewClient(srv.URL, "tok")
			if err := c.TestCloneAccess(context.Background(), srv.URL+"/team/repo.git"); !errors.Is(err, tc.want) {
				t.Fatalf("应返回 %v, got: %v", tc.want, err)
			}
		})
	}
}

func TestGetProject(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo" {
			t.Errorf("project path 应 URL 编码: %s", r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{"id":42,"path_with_namespace":"team/repo","default_branch":"main"}`))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	p, err := c.GetProject(context.Background(), "team/repo")
	if err != nil {
		t.Fatalf("GetProject 应成功: %v", err)
	}
	if p.ID != 42 || p.DefaultBranch != "main" {
		t.Fatalf("项目字段解析错误: %+v", p)
	}
}

func TestGetFile(t *testing.T) {
	content := base64.StdEncoding.EncodeToString([]byte("app:\n  name: office-bpm\n"))
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/repository/files/apps%2Fa%2Fvalues.yaml" {
			t.Errorf("文件路径应 URL 编码: %s", r.URL.EscapedPath())
		}
		if r.URL.Query().Get("ref") != "main" {
			t.Errorf("ref 参数缺失: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"file_name":"values.yaml","file_path":"apps/a/values.yaml","encoding":"base64","content":"` + content + `"}`))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	f, err := c.GetFile(context.Background(), "team/repo", "apps/a/values.yaml", "main")
	if err != nil {
		t.Fatalf("GetFile 应成功: %v", err)
	}
	got, err := f.DecodedContent()
	if err != nil {
		t.Fatalf("DecodedContent 应成功: %v", err)
	}
	if got != "app:\n  name: office-bpm\n" {
		t.Fatalf("内容解码错误: %q", got)
	}
}

func TestGetFileNotFound(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	_, err := c.GetFile(context.Background(), "team/repo", "apps/a/values.yaml", "main")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("应返回 ErrNotFound, got: %v", err)
	}
}

func TestCreateOrUpdateFile(t *testing.T) {
	var calls int32
	var created, updated bool
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		switch {
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v4/projects/team%2Frepo/repository/files/apps%2Fa%2Fvalues.yaml":
			if atomic.LoadInt32(&calls) == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"file_path":"apps/a/values.yaml","encoding":"base64","content":""}`))
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/api/v4/projects/team%2Frepo/repository/commits":
			var body struct {
				Branch        string `json:"branch"`
				CommitMessage string `json:"commit_message"`
				Actions       []struct {
					Action   string `json:"action"`
					FilePath string `json:"file_path"`
					Encoding string `json:"encoding"`
					Content  string `json:"content"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Actions) != 1 {
				t.Errorf("应恰好 1 个 action")
				return
			}
			act := body.Actions[0]
			content, _ := base64.StdEncoding.DecodeString(act.Content)
			if string(content) != "replicas: 1\n" {
				t.Errorf("content 应为 base64 编码原文: %q", string(content))
			}
			switch act.Action {
			case "create":
				created = true
			case "update":
				updated = true
			default:
				t.Errorf("意外 action: %s", act.Action)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("意外请求: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	if err := c.CreateOrUpdateFile(context.Background(), "team/repo", "apps/a/values.yaml", "replicas: 1\n", "main", "msg"); err != nil {
		t.Fatalf("首次写入应 create: %v", err)
	}
	if !created {
		t.Fatalf("文件不存在时应走 create")
	}
	if err := c.CreateOrUpdateFile(context.Background(), "team/repo", "apps/a/values.yaml", "replicas: 1\n", "main", "msg"); err != nil {
		t.Fatalf("二次写入应 update: %v", err)
	}
	if !updated {
		t.Fatalf("文件已存在时应走 update")
	}
}

func TestDeleteFile(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/repository/commits" {
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
		}
		var body struct {
			Actions []struct {
				Action string `json:"action"`
			} `json:"actions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Actions[0].Action != "delete" {
			t.Errorf("action 应为 delete: %s", body.Actions[0].Action)
		}
		w.WriteHeader(http.StatusOK)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	if err := c.DeleteFile(context.Background(), "team/repo", "apps/a/values.yaml", "main", "rm"); err != nil {
		t.Fatalf("DeleteFile 应成功: %v", err)
	}
}

func TestCreateBranchConflict(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/repository/branches" {
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
		}
		if r.URL.Query().Get("branch") != "takeover/a-1" || r.URL.Query().Get("ref") != "main" {
			t.Errorf("branch/ref query 错误: %s", r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusBadRequest)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	err := c.CreateBranch(context.Background(), "team/repo", "takeover/a-1", "main")
	if err == nil || errors.Is(err, ErrConflict) {
		// GitLab 对分支已存在返回 400，此处只验证非 4xx 映射不误判为可重试
		t.Fatalf("400 非冲突分支错误应原样返回, got: %v", err)
	}
}

func TestCreateMergeRequest(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/merge_requests" {
			t.Errorf("unexpected path: %s", r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{"iid":7,"title":"t","state":"opened","source_branch":"s","target_branch":"main","web_url":"http://mr/7"}`))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	mr, err := c.CreateMergeRequest(context.Background(), "team/repo", "s", "main", "t", "d")
	if err != nil {
		t.Fatalf("CreateMergeRequest 应成功: %v", err)
	}
	if mr.IID != 7 || mr.WebURL != "http://mr/7" {
		t.Fatalf("MR 字段解析错误: %+v", mr)
	}
}

func TestGetTree(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("recursive") != "true" || r.URL.Query().Get("path") != "apps" {
			t.Errorf("tree query 错误: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`[{"id":"1","name":"office-bpm","type":"tree","path":"apps/office-bpm"}]`))
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	nodes, err := c.GetTree(context.Background(), "team/repo", "apps", "main", true)
	if err != nil {
		t.Fatalf("GetTree 应成功: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Path != "apps/office-bpm" {
		t.Fatalf("tree 节点解析错误: %+v", nodes)
	}
}

func TestServerErrorRetries(t *testing.T) {
	var calls int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok", WithRetries(3))
	// 502 两次后第三次成功：重试生效
	if err := c.TestConnection(context.Background()); err != nil {
		t.Fatalf("502 后重试应成功: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("应请求 3 次, got: %d", got)
	}
}

func TestServerErrorExhausted(t *testing.T) {
	var calls int32
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok", WithRetries(2))
	err := c.TestConnection(context.Background())
	if !errors.Is(err, ErrServer) {
		t.Fatalf("503 重试耗尽应返回 ErrServer, got: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("应请求 2 次, got: %d", got)
	}
}

func TestParseProjectID(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"https://gitlab.example.com/team/gitops-configs.git", "team/gitops-configs", false},
		{"http://gitlab.example.com/team/gitops-configs", "team/gitops-configs", false},
		{"https://gitlab.example.com/gitlab/team/repo.git", "gitlab/team/repo", false},
		{"https://gitlab.example.com:8443/team/repo.git/", "team/repo", false},
		{"team/repo", "team/repo", false},
		{"team/repo.git", "team/repo", false},
		{"", "", true},
		{"https://", "", true},
	}
	for _, tc := range cases {
		got, err := ParseProjectID(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseProjectID(%q) 应报错", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseProjectID(%q) 报错: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseProjectID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestForbidden(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	err := c.TestConnection(context.Background())
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("应返回 ErrForbidden, got: %v", err)
	}
}
