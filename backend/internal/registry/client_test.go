package registry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestEscapeRepoPath repo 名分段转义：?、#、%2F、& 被中性化，. 与 .. 段直接拒绝
func TestEscapeRepoPath(t *testing.T) {
	escaped, err := escapeRepoPath("team/app?cmd=1&x=2#y")
	if err != nil {
		t.Fatalf("正常含危险字符的 repo 不应报错: %v", err)
	}
	// = 在路径段/query 值中不产生分隔歧义，PathEscape 不转义属预期；
	// & 虽在路径段合法，但输出会进入 query 值（DockerHub scope），必须转义防截断
	if escaped != "team/app%3Fcmd=1%26x=2%23y" {
		t.Fatalf("repo 名危险字符应被转义，实际 %q", escaped)
	}
	if escaped, _ = escapeRepoPath("a%2Fb"); escaped != "a%252Fb" {
		t.Fatalf("已编码的 %%2F 应二次转义防止还原，实际 %q", escaped)
	}
	for _, bad := range []string{"..", "a/../b", "a/./b", "."} {
		if _, err := escapeRepoPath(bad); err == nil {
			t.Fatalf("纯点路径段 repo %q 应被拒绝", bad)
		}
	}
}

// TestDockerHubRepoNameInjection 注入型 repo 名不得改写 DockerHub 请求的
// scope 查询参数与 tags 路径（?、#、& 在 RawQuery/路径中必须保持转义形态）
func TestDockerHubRepoNameInjection(t *testing.T) {
	var gotScopeQuery, gotTagsURI string
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		gotScopeQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"token": "t"}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		gotTagsURI = r.URL.RequestURI()
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	_, err := dh.ListTags(context.Background(), "team/app?x=1&y=2#f", 5)
	if err == nil {
		t.Fatal("注入型 repo 最终 404 应返回错误")
	}
	if !strings.Contains(gotScopeQuery, "scope=repository:team/app%3Fx=1%26y=2%23f:pull") {
		t.Fatalf("scope 中危险字符应被转义，实际 RawQuery %q", gotScopeQuery)
	}
	if !strings.HasPrefix(gotTagsURI, "/v2/team/app%3Fx=1%26y=2%23f/tags/list") {
		t.Fatalf("tags 路径中危险字符应被转义，实际 RequestURI %q", gotTagsURI)
	}
}

// TestDockerHubDotDotRepoRejected 纯点段 repo 在拼 URL 前即被拒绝，不发出任何请求
func TestDockerHubDotDotRepoRejected(t *testing.T) {
	mux := http.NewServeMux()
	requests := 0
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	if _, err := dh.ListTags(context.Background(), "a/../b", 5); err == nil {
		t.Fatal("含 .. 段的 repo 应被拒绝")
	}
	if requests != 0 {
		t.Fatalf("拒绝的 repo 不应发出请求，实际发出 %d 个", requests)
	}
}

// TestRegistryRedirectBlocksInternalTarget release 模式下重定向到内网 IP 即拒绝
func TestRegistryRedirectBlocksInternalTarget(t *testing.T) {
	blockPrivateGuard(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	_, err := client.ListTags(context.Background(), "team/app", 5)
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("302 跳内网应拒绝并包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// TestRegistryRedirectBlocksInternalDNSTarget release 模式下重定向到
// "公网域名但解析到内网 IP"同样拒绝（每跳重新走含 DNS 复查的 guard）
func TestRegistryRedirectBlocksInternalDNSTarget(t *testing.T) {
	blockPrivateGuard(t)
	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}})
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://harbor.example.com/evil", http.StatusFound)
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	if _, err := client.ListTags(context.Background(), "team/app", 5); err == nil {
		t.Fatal("302 跳解析到内网 IP 的域名应拒绝")
	}
}

// TestRegistryRedirectHopLimit 重定向超过 3 跳上限即中止
func TestRegistryRedirectHopLimit(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2.0/users/current", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop", http.StatusFound)
	})
	mux.HandleFunc("/hop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop", http.StatusFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	err := client.Ping(context.Background())
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("重定向超上限应拒绝并包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// TestRegistryHTTPClientTimeout 统一构造的 client 保留超时配置
func TestRegistryHTTPClientTimeout(t *testing.T) {
	c := newRegistryHTTPClient(7 * time.Second)
	if c.Timeout != 7*time.Second {
		t.Fatalf("超时应可配置，实际 %v", c.Timeout)
	}
	if c.CheckRedirect == nil {
		t.Fatal("必须配置 CheckRedirect 重定向校验")
	}
}

func TestSplitBaseAndPrefix(t *testing.T) {
	cases := []struct {
		in     string
		base   string
		prefix string
	}{
		{"", "", ""},
		{"https://harbor.example.com", "https://harbor.example.com", ""},
		{"https://harbor.example.com/team", "https://harbor.example.com", "team"},
		{"https://hub.docker.com/myuser/", "https://hub.docker.com", "myuser"},
	}
	for _, c := range cases {
		base, prefix := SplitBaseAndPrefix(c.in)
		if base != c.base || prefix != c.prefix {
			t.Fatalf("SplitBaseAndPrefix(%q) = (%q, %q)，期望 (%q, %q)", c.in, base, prefix, c.base, c.prefix)
		}
	}
}

func TestHarborClientListTags(t *testing.T) {
	pushTime := time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC)
	var gotAuth, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		switch {
		case r.Header.Get("Authorization") == "Basic dXNlcjpwYXNz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"size": 100, "tags": [{"name": "v1.2.3", "push_time": "` + pushTime.Format(time.RFC3339) + `"}]},
				{"size": 90, "tags": [{"name": "v1.2.2", "push_time": "` + pushTime.Add(-24*time.Hour).Format(time.RFC3339) + `"}]}
			]`))
		case r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	tags, err := client.ListTags(context.Background(), "team/user-service", 50)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if gotAuth != "Basic dXNlcjpwYXNz" {
		t.Fatalf("应携带 Basic 认证，实际 %q", gotAuth)
	}
	if !strings.HasSuffix(gotPath, "/api/v2.0/projects/team/repositories/user-service/artifacts") {
		t.Fatalf("harbor 路径不正确: %s", gotPath)
	}
	if len(tags) != 2 || tags[0].Tag != "v1.2.3" || tags[1].Tag != "v1.2.2" {
		t.Fatalf("tags 不符合预期: %+v", tags)
	}
	if tags[0].Size != 100 {
		t.Fatalf("size 不符合预期: %d", tags[0].Size)
	}
	if !tags[0].CreatedAt.Equal(pushTime) {
		t.Fatalf("时间不符合预期: %v", tags[0].CreatedAt)
	}

	// 嵌套仓库路径（如 dist/custody/app）：repository_name 中的 / 必须双重编码 %252F，
	// 单层 %2F 会被 Harbor 服务端解成路径分隔符导致 404
	if _, err := client.ListTags(context.Background(), "dist/custody/capol-external-db-server", 50); err != nil {
		t.Fatalf("nested repo list tags: %v", err)
	}
	if !strings.HasSuffix(gotPath, "/api/v2.0/projects/dist/repositories/custody%2Fcapol-external-db-server/artifacts") {
		t.Fatalf("嵌套仓库路径未双重编码，服务端收到: %s", gotPath)
	}

	noAuth := NewHarborClient(server.URL, "", "")
	if _, err := noAuth.ListTags(context.Background(), "team/user-service", 50); err != ErrUnauthorized {
		t.Fatalf("期望 ErrUnauthorized，实际 %v", err)
	}
}

func TestHarborClientRepositoryNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("with_tag") != "true" {
			t.Fatalf("应携带 with_tag=true")
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	if _, err := client.ListTags(context.Background(), "team/missing", 50); err != ErrRepositoryNotFound {
		t.Fatalf("期望 ErrRepositoryNotFound，实际 %v", err)
	}
}

func TestDockerHubClientListTags(t *testing.T) {
	created := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	configDigest := "sha256:config"
	mux := http.NewServeMux()

	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "repository:library/nginx:pull" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"token": "dh-token"}`))
	})
	mux.HandleFunc("/v2/library/nginx/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name": "library/nginx", "tags": ["latest", "v1.2.3", "v1.2.2"]}`))
	})
	mux.HandleFunc("/v2/library/nginx/manifests/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
		_, _ = w.Write([]byte(`{
			"config": {"digest": "` + configDigest + `", "size": 100},
			"layers": [{"size": 50}, {"size": 60}]
		}`))
	})
	mux.HandleFunc("/v2/library/nginx/blobs/"+configDigest, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"created": "` + created.Format(time.RFC3339) + `"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	client.username = ""
	client.token = ""
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	tags, err := dh.ListTags(context.Background(), "library/nginx", 2)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if len(tags) != 2 {
		t.Fatalf("应受 limit 限制为 2，实际 %d", len(tags))
	}
	for _, tag := range tags {
		if tag.Size != 210 {
			t.Fatalf("size 应为 100+50+60=210，实际 %d", tag.Size)
		}
		if !tag.CreatedAt.Equal(created) {
			t.Fatalf("created 不符合预期: %v", tag.CreatedAt)
		}
	}
}

func TestDockerHubClientNotFound(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token": "t"}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/missing/repo/tags/list" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	if _, err := dh.ListTags(context.Background(), "missing/repo", 10); err != ErrRepositoryNotFound {
		t.Fatalf("期望 ErrRepositoryNotFound，实际 %v", err)
	}
}
