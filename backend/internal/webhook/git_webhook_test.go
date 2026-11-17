package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
)

func gitHubSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestParseGitHubPush(t *testing.T) {
	body := []byte(`{
		"ref": "refs/heads/release/1.2",
		"after": "abc123",
		"repository": {
			"clone_url": "https://git.example.com/a/b.git",
			"ssh_url": "git@git.example.com:a/b.git",
			"html_url": "https://git.example.com/a/b"
		}
	}`)
	ev, err := ParseGitPushPayload(body)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ev.Branch != "release/1.2" || ev.Commit != "abc123" {
		t.Fatalf("branch/commit 不符: %+v", ev)
	}
	if len(ev.RepoURLs) != 3 {
		t.Fatalf("应收集 3 个非空 URL: %+v", ev.RepoURLs)
	}
}

func TestParseGitHubIgnorableEvents(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"ping（无 ref）", `{"zen":"pong","repository":{"clone_url":"https://x"}}`},
		{"tag 推送", `{"ref":"refs/tags/v1","after":"abc","repository":{"clone_url":"https://x"}}`},
		{"分支删除", `{"ref":"refs/heads/main","after":"abc","deleted":true,"repository":{"clone_url":"https://x"}}`},
	}
	for _, tc := range cases {
		ev, err := ParseGitPushPayload([]byte(tc.body))
		if err != nil {
			t.Fatalf("%s: 不应报错: %v", tc.name, err)
		}
		if ev != nil {
			t.Fatalf("%s: 应忽略并返回 nil，实际 %+v", tc.name, ev)
		}
	}
}

func TestParseGitLabPush(t *testing.T) {
	body := []byte(`{
		"object_kind": "push",
		"ref": "refs/heads/main",
		"after": "def456",
		"project": {"git_http_url": "https://gitlab.example.com/g/p.git", "ssh_url": "git@gitlab.example.com:g/p.git"}
	}`)
	ev, err := ParseGitPushPayload(body)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ev.Branch != "main" || ev.Commit != "def456" || len(ev.RepoURLs) != 2 {
		t.Fatalf("解析结果不符: %+v", ev)
	}
}

func TestParseGitLabIgnorableEvents(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"非 push 事件", `{"object_kind":"issue","ref":"refs/heads/main","after":"abc","project":{"git_http_url":"https://x"}}`},
		{"tag 推送", `{"object_kind":"push","ref":"refs/tags/v1","after":"abc","project":{"git_http_url":"https://x"}}`},
		{"分支删除（全零 SHA）", `{"object_kind":"push","ref":"refs/heads/main","after":"0000000000000000000000000000000000000000","project":{"git_http_url":"https://x"}}`},
		{"仅 repository 形态", `{"object_kind":"push","ref":"refs/tags/v2","after":"abc","repository":{"url":"https://x"}}`},
	}
	for _, tc := range cases {
		ev, err := ParseGitPushPayload([]byte(tc.body))
		if err != nil {
			t.Fatalf("%s: 不应报错: %v", tc.name, err)
		}
		if ev != nil {
			t.Fatalf("%s: 应忽略并返回 nil，实际 %+v", tc.name, ev)
		}
	}
}

func TestParseGitLabRealPayload(t *testing.T) {
	// GitLab push 事件实际形态：project 与 repository 键同时存在。
	// 回归锚点：修复前 GitHub 分支因 repository 非空先行截胡，RepoURLs 恒为空，
	// GitLab push 自动触发构建从未生效
	body := []byte(`{
		"object_kind": "push",
		"ref": "refs/heads/main",
		"after": "def456",
		"project": {
			"git_http_url": "https://gitlab.example.com/g/p.git",
			"ssh_url": "git@gitlab.example.com:g/p.git",
			"web_url": "https://gitlab.example.com/g/p"
		},
		"repository": {
			"url": "git@gitlab.example.com:g/p.git",
			"homepage": "https://gitlab.example.com/g/p"
		}
	}`)
	ev, err := ParseGitPushPayload(body)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if ev == nil {
		t.Fatal("GitLab push 不应被忽略")
	}
	if ev.Branch != "main" || ev.Commit != "def456" {
		t.Fatalf("branch/commit 不符: %+v", ev)
	}
	if len(ev.RepoURLs) == 0 {
		t.Fatal("GitLab payload 的仓库 URL 不得为空（回归：repository 键截胡）")
	}
}

func TestParseInvalidPayload(t *testing.T) {
	if _, err := ParseGitPushPayload([]byte("not json")); err == nil {
		t.Fatal("非法 payload 应报错")
	}
	if _, err := ParseGitPushPayload([]byte(`{"ref":"refs/heads/main"}`)); err == nil {
		t.Fatal("GitHub/GitLab 形态都不满足时应报错")
	}
}

func TestValidateGitWebhookGitHub(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	header := http.Header{}
	header.Set("X-Hub-Signature-256", gitHubSignature("s3cret", body))
	if err := ValidateGitWebhook("s3cret", body, header); err != nil {
		t.Fatalf("正确签名应通过: %v", err)
	}

	bad := http.Header{}
	bad.Set("X-Hub-Signature-256", gitHubSignature("wrong", body))
	if err := ValidateGitWebhook("s3cret", body, bad); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("错误签名应拒绝，实际 %v", err)
	}

	// GitHub 实际发送大写十六进制：实现统一转小写后比较，不得因大小写误拒
	upper := http.Header{}
	upper.Set("X-Hub-Signature-256", "SHA256="+hex.EncodeToString(githubMac("s3cret", body)))
	if err := ValidateGitWebhook("s3cret", body, upper); err != nil {
		t.Fatalf("大写十六进制签名应通过: %v", err)
	}

	// 签名对 body 敏感：换 payload 即失效
	if err := ValidateGitWebhook("s3cret", []byte(`{"ref":"refs/heads/other"}`), header); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("body 不符应拒绝，实际 %v", err)
	}
}

func githubMac(secret string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}

func TestValidateGitWebhookGitLab(t *testing.T) {
	body := []byte(`{"object_kind":"push"}`)
	header := http.Header{}
	header.Set("X-Gitlab-Token", "gl-token")
	if err := ValidateGitWebhook("gl-token", body, header); err != nil {
		t.Fatalf("正确 token 应通过: %v", err)
	}
	bad := http.Header{}
	bad.Set("X-Gitlab-Token", "wrong")
	if err := ValidateGitWebhook("gl-token", body, bad); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("错误 token 应拒绝，实际 %v", err)
	}
}

func TestValidateGitWebhookMissingHeaders(t *testing.T) {
	if err := ValidateGitWebhook("s3cret", []byte("{}"), http.Header{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("无任何签名头应拒绝，实际 %v", err)
	}
}
