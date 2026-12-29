// Package webhook 提供 Git 提供方（GitHub / GitLab）Webhook 的解析与签名校验。
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

var ErrInvalidSignature = errors.New("git webhook 签名校验失败")

// GitPushEvent 是从 GitHub / GitLab push 与 tag_push 事件中提取的关键信息
type GitPushEvent struct {
	RepoURLs     []string // 仓库地址（https / ssh 等原始形态，由调用方做归一化匹配）
	Branch       string   // 推送的分支名（main / feature/x；标签事件为空）
	Tag          string   // 推送的标签名（v1.2.0；分支事件为空）
	IsTag        bool     // 是否为标签推送事件（refs/tags/* 或 GitLab tag_push / GitHub create tag）
	Commit       string   // 最新提交 SHA
	ChangedFiles []string // 本次推送各 commit 新增/修改/删除的文件路径去重集合
}

type webhookCommitFiles struct {
	ID       string   `json:"id"`
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

type gitHubPayload struct {
	Ref        string               `json:"ref"`
	RefType    string               `json:"ref_type"`
	After      string               `json:"after"`
	Deleted    bool                 `json:"deleted"`
	Commits    []webhookCommitFiles `json:"commits"`
	HeadCommit *webhookCommitFiles  `json:"head_commit"`
	Repository *struct {
		CloneURL string `json:"clone_url"`
		SSHURL   string `json:"ssh_url"`
		GitURL   string `json:"git_url"`
		HTMLURL  string `json:"html_url"`
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type gitLabPayload struct {
	ObjectKind  string               `json:"object_kind"`
	Ref         string               `json:"ref"`
	After       string               `json:"after"`
	CheckoutSHA string               `json:"checkout_sha"`
	Commits     []webhookCommitFiles `json:"commits"`
	Project     *struct {
		GitHTTPURL        string `json:"git_http_url"`
		SSHURL            string `json:"ssh_url"`
		WebURL            string `json:"web_url"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"project"`
	Repository *struct {
		URL      string `json:"url"`
		Homepage string `json:"homepage"`
	} `json:"repository"`
}

// ParseGitPushPayload 解析 push 事件 Payload。
// GitHub ping 事件（无 ref）返回 nil, nil，表示事件合法但无需处理。
func ParseGitPushPayload(body []byte) (*GitPushEvent, error) {
	// 提供方判定用 object_kind（GitLab 专有，GitHub payload 恒无该字段）：
	// 不能以 repository 键存在与否区分——GitLab push payload 同样带 repository
	// 对象，若先走 GitHub 解析会得到空 RepoURLs，GitLab 自动触发永远匹配不上
	var probe struct {
		ObjectKind string `json:"object_kind"`
	}
	_ = json.Unmarshal(body, &probe)
	if probe.ObjectKind != "" {
		return parseGitLabPayload(body)
	}
	return parseGitHubPayload(body)
}

const zeroGitSHA = "0000000000000000000000000000000000000000"

func collectChangedFiles(commits []webhookCommitFiles, head *webhookCommitFiles) []string {
	seen := make(map[string]struct{})
	var out []string
	addList := func(paths []string) {
		for _, p := range paths {
			clean := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
			if clean == "" {
				continue
			}
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
	}
	for i := range commits {
		addList(commits[i].Added)
		addList(commits[i].Modified)
		addList(commits[i].Removed)
	}
	if head != nil {
		addList(head.Added)
		addList(head.Modified)
		addList(head.Removed)
	}
	return out
}

func parseGitHubPayload(body []byte) (*GitPushEvent, error) {
	var gh gitHubPayload
	if err := json.Unmarshal(body, &gh); err != nil || gh.Repository == nil {
		return nil, fmt.Errorf("无法解析 Git Webhook Payload")
	}
	if gh.Ref == "" {
		return nil, nil // ping 事件
	}
	if gh.Deleted || gh.After == zeroGitSHA {
		return nil, nil // 分支或 Tag 删除，忽略
	}
	commit := strings.TrimSpace(gh.After)
	if commit == "" && gh.HeadCommit != nil {
		commit = strings.TrimSpace(gh.HeadCommit.ID)
	}
	event := &GitPushEvent{
		Commit:       commit,
		ChangedFiles: collectChangedFiles(gh.Commits, gh.HeadCommit),
	}
	if gh.RefType != "" {
		// GitHub create event: {"ref": "v1.2.0", "ref_type": "tag", ...}
		if !strings.EqualFold(strings.TrimSpace(gh.RefType), "tag") {
			return nil, nil
		}
		tag := strings.TrimSpace(strings.TrimPrefix(gh.Ref, "refs/tags/"))
		if tag == "" {
			return nil, nil
		}
		event.Tag = tag
		event.IsTag = true
	} else if branch, ok := branchFromRef(gh.Ref); ok {
		event.Branch = branch
	} else if tag, ok := tagFromRef(gh.Ref); ok {
		event.Tag = tag
		event.IsTag = true
	} else {
		return nil, nil
	}
	for _, u := range []string{gh.Repository.CloneURL, gh.Repository.SSHURL, gh.Repository.GitURL, gh.Repository.HTMLURL} {
		if u != "" {
			event.RepoURLs = append(event.RepoURLs, u)
		}
	}
	return event, nil
}

func parseGitLabPayload(body []byte) (*GitPushEvent, error) {
	var gl gitLabPayload
	if err := json.Unmarshal(body, &gl); err != nil || (gl.Project == nil && gl.Repository == nil) {
		return nil, fmt.Errorf("无法解析 Git Webhook Payload")
	}
	if gl.ObjectKind != "" && gl.ObjectKind != "push" && gl.ObjectKind != "tag_push" {
		return nil, nil
	}
	if gl.After == zeroGitSHA {
		return nil, nil // 分支或 Tag 删除
	}
	commit := strings.TrimSpace(gl.CheckoutSHA)
	if commit == "" || commit == zeroGitSHA {
		commit = strings.TrimSpace(gl.After)
	}
	event := &GitPushEvent{
		Commit:       commit,
		ChangedFiles: collectChangedFiles(gl.Commits, nil),
	}
	switch {
	case gl.ObjectKind == "tag_push":
		tag, ok := tagFromRef(gl.Ref)
		if !ok {
			tag = strings.TrimSpace(gl.Ref)
		}
		if tag == "" {
			return nil, nil
		}
		event.Tag = tag
		event.IsTag = true
	case strings.HasPrefix(gl.Ref, "refs/tags/"):
		tag, ok := tagFromRef(gl.Ref)
		if !ok || tag == "" {
			return nil, nil
		}
		event.Tag = tag
		event.IsTag = true
	default:
		branch, ok := branchFromRef(gl.Ref)
		if !ok {
			return nil, nil
		}
		event.Branch = branch
	}
	if gl.Project != nil {
		for _, u := range []string{gl.Project.GitHTTPURL, gl.Project.SSHURL, gl.Project.WebURL} {
			if u != "" {
				event.RepoURLs = append(event.RepoURLs, u)
			}
		}
	}
	if gl.Repository != nil {
		if gl.Repository.URL != "" {
			event.RepoURLs = append(event.RepoURLs, gl.Repository.URL)
		}
		if gl.Repository.Homepage != "" {
			event.RepoURLs = append(event.RepoURLs, gl.Repository.Homepage)
		}
	}
	return event, nil
}

func branchFromRef(ref string) (string, bool) {
	switch {
	case strings.HasPrefix(ref, "refs/heads/"):
		b := strings.TrimSpace(strings.TrimPrefix(ref, "refs/heads/"))
		return b, b != ""
	default:
		return "", false
	}
}

func tagFromRef(ref string) (string, bool) {
	if strings.HasPrefix(ref, "refs/tags/") {
		t := strings.TrimSpace(strings.TrimPrefix(ref, "refs/tags/"))
		return t, t != ""
	}
	return "", false
}

// ValidateGitWebhook 校验请求合法性：
// GitHub 校验 X-Hub-Signature-256（HMAC-SHA256），GitLab 校验 X-Gitlab-Token。
func ValidateGitWebhook(secret string, body []byte, header http.Header) error {
	if sig := header.Get("X-Hub-Signature-256"); sig != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if hmac.Equal([]byte(strings.ToLower(sig)), []byte(expected)) {
			return nil
		}
		return ErrInvalidSignature
	}
	if token := header.Get("X-Gitlab-Token"); token != "" {
		// 恒时比较，避免逐字节短路比较造成的时序侧信道，风格与上方 GitHub 分支一致
		if hmac.Equal([]byte(token), []byte(secret)) {
			return nil
		}
		return ErrInvalidSignature
	}
	return ErrInvalidSignature
}
