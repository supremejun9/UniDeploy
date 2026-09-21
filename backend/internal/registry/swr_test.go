package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSWRClientListTags(t *testing.T) {
	// mock IAM（返回 X-Subject-Token）与 SWR（tags/list + tag 详情）
	mux := http.NewServeMux()
	iamCalled := false
	// 劫持 IAM 域名：通过改写 SWRClient 的 http transport 不现实，
	// 因此这里直接把 SWRClient 的 region 用测试值，并在 IAM/SWR host 上做 DNS 覆盖不可行；
	// 改为验证 SWRConfig.validate + 未配置时的行为，接口层测试用 httptest 覆盖 host 由 client 内部拼接，
	// 单测重点：token 缓存与列表解析（通过替换 http.Client 的 Transport 实现路由劫持）
	mux.HandleFunc("/v3/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		iamCalled = true
		w.Header().Set("X-Subject-Token", "test-token-123")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/v2/project-x/team/app/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "test-token-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"tags":[{"name":"v1.0.0"},{"name":"v0.9.0"}]}`))
	})
	mux.HandleFunc("/v2/project-x/team/app/tags/v1.0.0", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"v1.0.0","created":"2026-08-30T10:00:00Z","size":2048}`))
	})
	mux.HandleFunc("/v2/project-x/team/app/tags/v0.9.0", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"v0.9.0","created":"2026-08-25T10:00:00Z","size":1024}`))
	})

	// 通过自定义 RoundTripper 把 iam/swr 华为云域名重定向到 mock server
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK", SecretKey: "SK", ProjectID: "project-x"})
	client.http = &http.Client{
		Transport: rewriteTransport{base: server.Client().Transport, target: server.URL},
	}

	tags, err := client.ListTags(context.Background(), "team/app", 10)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if !iamCalled {
		t.Fatal("应先调用 IAM 换取 token")
	}
	if len(tags) != 2 || tags[0].Tag != "v1.0.0" {
		t.Fatalf("tag 列表不正确: %+v", tags)
	}
	if tags[0].Size != 2048 {
		t.Fatalf("manifest size 未解析: %+v", tags[0])
	}
	if tags[0].CreatedAt.IsZero() {
		t.Fatal("创建时间未从 manifest 解析")
	}
	// token 缓存生效：第二次调用不再触发 IAM
	iamCalled = false
	if _, err := client.ListTags(context.Background(), "team/app", 10); err != nil || iamCalled {
		t.Fatal("token 应命中缓存")
	}
}

// TestSWRConfigValidate 校验配置缺失报错
func TestSWRConfigValidate(t *testing.T) {
	client := NewSWRClient(SWRConfig{})
	if _, err := client.ListTags(context.Background(), "team/app", 10); err == nil || !strings.Contains(err.Error(), "SWR 配置缺少必填项") {
		t.Fatalf("配置缺失应报错: %v", err)
	}
}

// TestSWRRepoPathInjection project_id/repo/tag 拼接端点时危险字符必须保持转义：
// ?、# 不得提前截断路径，. 段 repo 直接拒绝
func TestSWRRepoPathInjection(t *testing.T) {
	var gotListURI, gotDetailURI string
	mux := http.NewServeMux()
	mux.HandleFunc("/v3/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Subject-Token", "test-token")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/v2/project%3Fx%26y/team%23app/tags/list", func(w http.ResponseWriter, r *http.Request) {
		gotListURI = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"tags":[{"name":"v1?0"}]}`))
	})
	mux.HandleFunc("/v2/project%3Fx%26y/team%23app/tags/v1%3F0", func(w http.ResponseWriter, r *http.Request) {
		gotDetailURI = r.URL.RequestURI()
		_, _ = w.Write([]byte(`{"name":"v1?0","created":"2026-08-30T10:00:00Z","size":1}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK", SecretKey: "SK", ProjectID: "project?x&y"})
	client.endpointOverride = server.URL
	if _, err := client.ListTags(context.Background(), "team#app", 10); err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if !strings.HasPrefix(gotListURI, "/v2/project%3Fx%26y/team%23app/tags/list") {
		t.Fatalf("列表路径危险字符应转义，实际 %q", gotListURI)
	}
	if !strings.HasPrefix(gotDetailURI, "/v2/project%3Fx%26y/team%23app/tags/v1%3F0") {
		t.Fatalf("tag 详情路径危险字符应转义，实际 %q", gotDetailURI)
	}

	client = NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK", SecretKey: "SK", ProjectID: "project-x"})
	client.endpointOverride = server.URL
	if _, err := client.ListTags(context.Background(), "a/../b", 10); err == nil {
		t.Fatal("含 .. 段的 repo 应被拒绝")
	}
}

// rewriteTransport 将所有请求重定向到 mock server
type rewriteTransport struct {
	base   http.RoundTripper
	target string
}

func (t rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(t.target, "http://")
	return t.base.RoundTrip(req)
}
