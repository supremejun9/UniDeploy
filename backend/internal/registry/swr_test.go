package registry

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSignSWRRequestSDKHMACSHA256(t *testing.T) {
	fixedTime := time.Date(2026, 12, 25, 4, 8, 0, 0, time.UTC)
	req, err := http.NewRequest(
		http.MethodGet,
		"https://swr.cn-north-4.myhuaweicloud.com/v2/manage/namespaces/team/repos/group%24order-service/tags?order_type=desc&limit=10",
		nil,
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	canonicalReq, err := SignSWRRequest(req, "TESTAK123", "TESTSK456", fixedTime)
	if err != nil {
		t.Fatalf("SignSWRRequest: %v", err)
	}

	// 验证 CanonicalRequest 结构：CanonicalURI 末尾必须带 /，Query 按字典序排列，空 body SHA256
	emptyHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	wantCanonical := "GET\n" +
		"/v2/manage/namespaces/team/repos/group%24order-service/tags/\n" +
		"limit=10&order_type=desc\n" +
		"host:swr.cn-north-4.myhuaweicloud.com\n" +
		"x-sdk-date:20261225T040800Z\n\n" +
		"host;x-sdk-date\n" +
		emptyHash
	if canonicalReq != wantCanonical {
		t.Fatalf("CanonicalRequest 不匹配:\n期望:\n%q\n实际:\n%q", wantCanonical, canonicalReq)
	}

	if gotDate := req.Header.Get("X-Sdk-Date"); gotDate != "20261225T040800Z" {
		t.Fatalf("X-Sdk-Date = %q, want 20261225T040800Z", gotDate)
	}

	crHash := sha256.Sum256([]byte(wantCanonical))
	stringToSign := "SDK-HMAC-SHA256\n20261225T040800Z\n" + hex.EncodeToString(crHash[:])
	mac := hmac.New(sha256.New, []byte("TESTSK456"))
	mac.Write([]byte(stringToSign))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	wantAuth := "SDK-HMAC-SHA256 Access=TESTAK123, SignedHeaders=host;x-sdk-date, Signature=" + wantSig

	if gotAuth := req.Header.Get("Authorization"); gotAuth != wantAuth {
		t.Fatalf("Authorization 头不匹配:\n期望: %s\n实际: %s", wantAuth, gotAuth)
	}
}

func TestSWRClientListTagsAPIGW(t *testing.T) {
	var gotAuth, gotSDKDate, gotEscapedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotSDKDate = r.Header.Get("X-Sdk-Date")
		gotEscapedPath = r.URL.EscapedPath()
		if !strings.HasPrefix(gotAuth, "SDK-HMAC-SHA256 Access=AK-DEMO, SignedHeaders=host;x-sdk-date, Signature=") || gotSDKDate == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[
			{"Tag":"v0.9.0","digest":"sha256:0900","size":1024,"created":"2026-08-25T10:00:00Z","updated":"2026-08-25T10:00:00Z"},
			{"Tag":"v1.0.0","digest":"sha256:1000","size":2048,"created":"2026-08-30T09:00:00Z","updated":"2026-08-30T10:00:00Z"}
		]`))
	}))
	defer srv.Close()

	// 免填 ProjectID 即可通过 SDK-HMAC-SHA256 拉取多级路径仓库（group/app -> group$app）
	client := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK-DEMO", SecretKey: "SK-DEMO"})
	client.endpointOverride = srv.URL

	tags, err := client.ListTags(context.Background(), "team/group/app", 10)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if gotEscapedPath != "/v2/manage/namespaces/team/repos/group%24app/tags" {
		t.Fatalf("多级仓库名应将 / 替换为 $ 并按 RFC3986 编码，实际路径: %s", gotEscapedPath)
	}
	if len(tags) != 2 || tags[0].Tag != "v1.0.0" || tags[0].Digest != "sha256:1000" || tags[0].Size != 2048 {
		t.Fatalf("tag 列表解析或排序不符: %+v", tags)
	}
	if tags[0].CreatedAt.IsZero() {
		t.Fatal("更新时间未解析为 CreatedAt")
	}
}

func TestSWRClientListTagsFallbackDockerV2(t *testing.T) {
	wantUser, wantPass := SWRDockerLoginCredential("cn-north-4", "AK-SUB", "SK-SUB")
	var authHit, tagsHit, headHit bool

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/manage/namespaces/team/repos/order/tags", func(w http.ResponseWriter, r *http.Request) {
		// 模拟子账号无 SWR 管理面 IAM API 权限
		w.WriteHeader(http.StatusForbidden)
	})
	mux.HandleFunc("/swr/auth/v2/registry/auth", func(w http.ResponseWriter, r *http.Request) {
		authHit = true
		u, p, ok := r.BasicAuth()
		if !ok || u != wantUser || p != wantPass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("scope") != "repository:team/order:pull" {
			t.Errorf("unexpected scope: %s", r.URL.Query().Get("scope"))
		}
		_, _ = w.Write([]byte(`{"token":"v2-bearer-token-xyz"}`))
	})
	mux.HandleFunc("/v2/team/order/tags/list", func(w http.ResponseWriter, r *http.Request) {
		tagsHit = true
		if r.Header.Get("Authorization") != "Bearer v2-bearer-token-xyz" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name":"team/order","tags":["v1.2.0","v1.1.0"]}`))
	})
	mux.HandleFunc("/v2/team/order/manifests/v1.2.0", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && r.Header.Get("Authorization") == "Bearer v2-bearer-token-xyz" {
			headHit = true
			w.Header().Set("Docker-Content-Digest", "sha256:abcdef123456")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK-SUB", SecretKey: "SK-SUB"})
	client.endpointOverride = srv.URL

	tags, err := client.ListTags(context.Background(), "team/order", 10)
	if err != nil {
		t.Fatalf("fallback V2 ListTags failed: %v", err)
	}
	if !authHit || !tagsHit || !headHit {
		t.Fatalf("V2 降级链路未完整触发: auth=%v tags=%v head=%v", authHit, tagsHit, headHit)
	}
	if len(tags) != 2 || tags[0].Tag != "v1.2.0" || tags[0].Digest != "sha256:abcdef123456" {
		t.Fatalf("V2 降级返回 Tag/Digest 不符: %+v", tags)
	}
}

func TestSWRClientTestConnectionAndFallback(t *testing.T) {
	t.Run("APIGW成功", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/manage/namespaces" && strings.HasPrefix(r.Header.Get("Authorization"), "SDK-HMAC-SHA256 ") {
				_, _ = w.Write([]byte(`{"namespaces":[{"name":"team"}]}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		c := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK", SecretKey: "SK"})
		c.endpointOverride = srv.URL
		if err := c.TestConnection(context.Background()); err != nil {
			t.Fatalf("TestConnection 应成功: %v", err)
		}
		ns, err := c.ListNamespaces(context.Background())
		if err != nil || len(ns) != 1 || ns[0] != "team" {
			t.Fatalf("ListNamespaces = %v, err=%v", ns, err)
		}
	})

	t.Run("APIGW无权限自动降级DockerV2验活", func(t *testing.T) {
		wantU, wantP := SWRDockerLoginCredential("cn-east-3", "AK2", "SK2")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v2/manage/namespaces":
				w.WriteHeader(http.StatusForbidden)
			case "/swr/auth/v2/registry/auth":
				u, p, ok := r.BasicAuth()
				if ok && u == wantU && p == wantP {
					_, _ = w.Write([]byte(`{"token":"ok-tok"}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewSWRClient(SWRConfig{Region: "cn-east-3", AccessKey: "AK2", SecretKey: "SK2"})
		c.endpointOverride = srv.URL
		if err := c.Ping(context.Background()); err != nil {
			t.Fatalf("无 APIGW 权限时 Ping 应通过 Docker V2 降级成功: %v", err)
		}

		bad := NewSWRClient(SWRConfig{Region: "cn-east-3", AccessKey: "AK2", SecretKey: "WRONG-SK"})
		bad.endpointOverride = srv.URL
		if err := bad.Ping(context.Background()); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("错误 SK 应返回 ErrUnauthorized，实际: %v", err)
		}
	})
}

func TestSWRConfigValidate(t *testing.T) {
	client := NewSWRClient(SWRConfig{})
	if _, err := client.ListTags(context.Background(), "team/app", 10); err == nil || !strings.Contains(err.Error(), "SWR 配置缺少必填项") {
		t.Fatalf("配置缺失应报错: %v", err)
	}
}

func TestSWRRepoPathInjection(t *testing.T) {
	var gotEscapedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscapedPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`[{"Tag":"v1?0","created":"2026-08-30T10:00:00Z","size":1}]`))
	}))
	defer srv.Close()

	client := NewSWRClient(SWRConfig{Region: "cn-north-4", AccessKey: "AK", SecretKey: "SK"})
	client.endpointOverride = srv.URL
	if _, err := client.ListTags(context.Background(), "team?x&y/app#1", 10); err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if gotEscapedPath != "/v2/manage/namespaces/team%3Fx%26y/repos/app%231/tags" {
		t.Fatalf("危险字符应保持转义，实际 %q", gotEscapedPath)
	}
	if _, err := client.ListTags(context.Background(), "a/../b", 10); err == nil {
		t.Fatal("含 .. 段的 repo 应被拒绝")
	}
}
