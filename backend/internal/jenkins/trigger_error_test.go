package jenkins

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newErrorServer 启动一个按用例返回固定状态码与正文的 mock Jenkins
func newErrorServer(t *testing.T, status int, contentType string, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func newNetworkErrorClient() *Client {
	client := NewClient("http://127.0.0.1:1", "user", "token")
	return client
}

func TestBuildJobKeepsJSONErrorBody(t *testing.T) {
	server := newErrorServer(t, http.StatusBadRequest, "application/json",
		`{"message": "This job requires a parameterized build"}`)
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "office-bpm-test", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.StatusCode != http.StatusBadRequest {
		t.Fatalf("StatusCode = %d，期望 400", terr.StatusCode)
	}
	if terr.Category != CategoryParams {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryParams)
	}
	if terr.Source != SourceJenkins {
		t.Fatalf("原因应来自 Jenkins 原文，实际 source=%q", terr.Source)
	}
	if !strings.Contains(terr.Summary, "This job requires a parameterized build") {
		t.Fatalf("Summary 应保留 Jenkins 错误正文，实际 %q", terr.Summary)
	}
	if terr.Method != http.MethodPost {
		t.Fatalf("Method = %q，期望 POST", terr.Method)
	}
	if !strings.HasPrefix(terr.Path, "/job/office-bpm-test/") {
		t.Fatalf("Path 应保留请求路径，实际 %q", terr.Path)
	}
	if !strings.Contains(terr.Error(), "This job requires a parameterized build") {
		t.Fatalf("Error() 应包含原文摘要，实际 %q", terr.Error())
	}
}

func TestBuildJobKeepsHTMLErrorBody(t *testing.T) {
	html := `<html><head><title>Error 400</title></head><body><h1>HTTP ERROR 400</h1>` +
		`<p>Problem accessing /job/demo/build. Reason:</p><pre>    Invalid parameter</pre>` +
		`<script>var evil = "should-not-appear";</script></body></html>`
	server := newErrorServer(t, http.StatusBadRequest, "text/html", html)
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Source != SourceJenkins {
		t.Fatalf("HTML 正文也是 Jenkins 原文，实际 source=%q", terr.Source)
	}
	if strings.Contains(terr.Summary, "<") {
		t.Fatalf("HTML 摘要不应保留标签，实际 %q", terr.Summary)
	}
	if strings.Contains(terr.Summary, "should-not-appear") {
		t.Fatalf("script 内容不应进入摘要，实际 %q", terr.Summary)
	}
	if !strings.Contains(terr.Summary, "Invalid parameter") {
		t.Fatalf("摘要应保留错误文字，实际 %q", terr.Summary)
	}
}

func TestBuildJobEmptyErrorBody(t *testing.T) {
	server := newErrorServer(t, http.StatusBadRequest, "text/plain", "   ")
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Source != SourcePlatform {
		t.Fatalf("无正文时原因应为平台推断，实际 source=%q", terr.Source)
	}
	if terr.Summary == "" {
		t.Fatal("空正文时仍应给出平台推断的摘要")
	}
}

func TestBuildJobErrorBodyTruncated(t *testing.T) {
	big := strings.Repeat("x", 200<<10) // 200KB，超过 64KB 读取上限
	server := newErrorServer(t, http.StatusBadRequest, "text/plain", big)
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if !terr.Truncated {
		t.Fatal("正文超过读取上限时应标记 Truncated")
	}
	if len(terr.Summary) > 8<<10 {
		t.Fatalf("摘要应不超过 8KB，实际 %d 字节", len(terr.Summary))
	}
}

func TestBuildJobErrorBodyRedactsSecrets(t *testing.T) {
	body := `{"message": "reject password=hunter2 and token=abc123xyz, Authorization: Basic dXNlcjpwYXNz, api_key=sk-123"}`
	server := newErrorServer(t, http.StatusBadRequest, "application/json", body)
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	for _, secret := range []string{"hunter2", "abc123xyz", "dXNlcjpwYXNz", "sk-123"} {
		if strings.Contains(terr.Summary, secret) {
			t.Fatalf("摘要泄露敏感值 %q：%q", secret, terr.Summary)
		}
	}
}

func TestBuildJobUnauthorizedKeepsDetail(t *testing.T) {
	server := newErrorServer(t, http.StatusUnauthorized, "text/plain", "bad credentials")
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("应保持 ErrUnauthorized 语义，实际 %v", err)
	}
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Category != CategoryAuth {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryAuth)
	}
}

func TestBuildJobForbiddenCategory(t *testing.T) {
	server := newErrorServer(t, http.StatusForbidden, "text/plain", "no permission")
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("403 应保持 ErrUnauthorized 语义（认证不足），实际 %v", err)
	}
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Category != CategoryForbidden {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryForbidden)
	}
}

func TestBuildJobNotFoundKeepsDetail(t *testing.T) {
	server := newErrorServer(t, http.StatusNotFound, "application/json", `{"message": "No such job: demo"}`)
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	if !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("应保持 ErrJobNotFound 语义，实际 %v", err)
	}
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Category != CategoryNotFound {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryNotFound)
	}
	if !strings.Contains(terr.Summary, "No such job: demo") {
		t.Fatalf("Summary 应保留 Jenkins 错误正文，实际 %q", terr.Summary)
	}
}

func TestBuildJobServerErrorCode(t *testing.T) {
	server := newErrorServer(t, http.StatusServiceUnavailable, "text/plain", "jenkins is waking up")
	client := NewClient(server.URL, "user", "token")

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Category != CategoryServer {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryServer)
	}
	if terr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("StatusCode = %d，期望 503", terr.StatusCode)
	}
}

func TestBuildJobNetworkError(t *testing.T) {
	client := newNetworkErrorClient()

	_, err := client.BuildJob(context.Background(), "demo", nil)
	var terr *TriggerError
	if !errors.As(err, &terr) {
		t.Fatalf("应返回 *TriggerError，实际 %T: %v", err, err)
	}
	if terr.Category != CategoryNetwork {
		t.Fatalf("Category = %q，期望 %q", terr.Category, CategoryNetwork)
	}
	if terr.Source != SourcePlatform {
		t.Fatalf("网络错误原因为平台推断，实际 source=%q", terr.Source)
	}
	if terr.StatusCode != 0 {
		t.Fatalf("网络错误 StatusCode 应为 0，实际 %d", terr.StatusCode)
	}
}

func TestTriggerErrorRedactSensitive(t *testing.T) {
	cases := []struct{ in, want string }{
		{"password=hunter2", "password=[REDACTED]"},
		{"TOKEN: abc", "TOKEN: [REDACTED]"},
		{"Authorization: Bearer eyJhbGciOi", "Authorization: [REDACTED]"},
		{"api_key=sk-123&x=1", "api_key=[REDACTED]&x=1"},
		{"safe text stays", "safe text stays"},
	}
	for _, c := range cases {
		if got := RedactSensitive(c.in); got != c.want {
			t.Fatalf("RedactSensitive(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
