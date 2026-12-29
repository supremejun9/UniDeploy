// Package gitlab 封装 GitLab REST API（v4），供存量应用接管流程读写应用模板仓。
// 认证使用 PRIVATE-TOKEN（Personal/Project Access Token 均适用）；
// 重试复用 pkg/rt：仅传输错误与 429/502/503/504 重试，4xx 语义错误立即返回。
package gitlab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/unideploy/unideploy/internal/netguard"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/rt"
)

var (
	// ErrUnauthorized Token 无效或过期（HTTP 401）
	ErrUnauthorized = errors.New("gitlab 认证失败")
	// ErrForbidden Token 无对应权限（HTTP 403）
	ErrForbidden = errors.New("gitlab 权限不足")
	// ErrNotFound 项目/文件/分支等资源不存在（HTTP 404）
	ErrNotFound = errors.New("gitlab 资源不存在")
	// ErrConflict 资源冲突（HTTP 409，如分支/MR 已存在）
	ErrConflict = errors.New("gitlab 资源冲突")
	// ErrBadRequest 请求语义错误（HTTP 400，如 last_commit_id 不匹配、create 撞已存在文件、参数非法）
	ErrBadRequest = errors.New("gitlab bad request")
	// ErrServer GitLab 服务端错误（5xx，重试耗尽后返回）
	ErrServer = errors.New("gitlab 服务错误")
)

const (
	defaultTimeout = 15 * time.Second
	defaultRetries = 3
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
	retries int
}

// Option 客户端可选配置
type Option func(*Client)

// WithTimeout 覆盖默认 15s 超时
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.http.Timeout = d }
}

// WithRetries 覆盖默认 3 次重试
func WithRetries(n int) Option {
	return func(c *Client) { c.retries = n }
}

func NewClient(baseURL string, token string, opts ...Option) *Client {
	c := &Client{
		baseURL: normalizeBaseURL(baseURL),
		token:   token,
		http:    netguard.NewInfraClient(defaultTimeout),
		retries: defaultRetries,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// normalizeBaseURL 归一化 API 根地址为 scheme://host：
// 仓库配置里的 URL 通常含项目路径（gitlab.example.com/team/repo.git），
// 而 API 请求 = baseURL + /api/v4 + path + projectID，路径必须剥离。
func normalizeBaseURL(raw string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	return u.Scheme + "://" + u.Host
}

// ParseProjectID 从仓库地址解析 GitLab project path（API 中 URL 编码后作为 :id 使用）。
// 支持 https://gitlab.example.com/team/repo.git、带子路径实例、以及直接传 "team/repo"。
func ParseProjectID(repoURL string) (string, error) {
	s := strings.TrimSpace(repoURL)
	if s == "" {
		return "", fmt.Errorf("仓库地址为空")
	}
	// 纯 project path 形态（无 scheme）直接使用
	if !strings.Contains(s, "://") {
		return normalizeProjectPath(s), nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("解析仓库地址失败: %w", err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("仓库地址缺少 host: %s", repoURL)
	}
	return normalizeProjectPath(u.Path), nil
}

func normalizeProjectPath(path string) string {
	path = strings.Trim(strings.TrimSpace(path), "/")
	path = strings.TrimSuffix(path, ".git")
	return strings.Trim(path, "/")
}

// ProjectIDPath 将 project path URL 编码为 API path 段（team/repo → team%2Frepo）
func ProjectIDPath(projectID string) string {
	return url.PathEscape(projectID)
}

type Project struct {
	ID                int    `json:"id"`
	Name              string `json:"name"`
	PathWithNamespace string `json:"path_with_namespace"`
	DefaultBranch     string `json:"default_branch"`
	WebURL            string `json:"web_url"`
	HTTPURLToRepo     string `json:"http_url_to_repo"`
}

type File struct {
	LastCommitID string `json:"last_commit_id"`
	FileName     string `json:"file_name"`
	FilePath     string `json:"file_path"`
	Size         int    `json:"size"`
	Encoding     string `json:"encoding"`
	Content      string `json:"content"`
	Ref          string `json:"ref"`
	BlobID       string `json:"blob_id"`
	CommitID     string `json:"commit_id"`
}

// DecodedContent 返回解码后的文件内容（GitLab 返回 base64）
func (f *File) DecodedContent() (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil {
		return "", fmt.Errorf("解码文件内容失败: %w", err)
	}
	return string(decoded), nil
}

type Branch struct {
	Name      string `json:"name"`
	Merged    bool   `json:"merged"`
	Protected bool   `json:"protected"`
	CanPush   bool   `json:"can_push"`
	Commit    struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	} `json:"commit"`
}

type MergeRequest struct {
	IID          int    `json:"iid"`
	Title        string `json:"title"`
	State        string `json:"state"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	WebURL       string `json:"web_url"`
}

type TreeNode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // blob / tree
	Path string `json:"path"`
	Mode string `json:"mode"`
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var payload []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("编码请求体失败: %w", err)
		}
		payload = buf
	}
	if query != nil && len(query) > 0 {
		path = path + "?" + query.Encode()
	}
	start := time.Now()
	err := rt.Do(ctx, c.retries, 200*time.Millisecond, func() error {
		return c.doOnce(ctx, method, path, payload, out)
	})
	metrics.ObserveExternalCall("gitlab", time.Since(start).Seconds(), err != nil)
	return err
}

func (c *Client) doOnce(ctx context.Context, method, path string, payload []byte, out any) error {
	var reader io.Reader
	if payload != nil {
		reader = strings.NewReader(string(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/api/v4"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if rt.RetryableTransport(err) {
			return rt.Mark(err)
		}
		return err
	}
	defer resp.Body.Close()
	// 429/502/503/504 与其余 5xx 均视为临时性错误：标记可重试并以 ErrServer 语义返回
	if rt.RetryableStatus(resp.StatusCode) || resp.StatusCode >= 500 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return rt.Mark(fmt.Errorf("%w: %s %s: HTTP %d", ErrServer, method, path, resp.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if out != nil && len(data) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("解析 GitLab 响应失败: %w", err)
			}
		}
		return nil
	case resp.StatusCode == http.StatusUnauthorized:
		if detail := strings.TrimSpace(truncate(string(data), 160)); detail != "" {
			return fmt.Errorf("%w: %s %s（HTTP 401，Token 可能已过期或被吊销: %s）", ErrUnauthorized, method, path, detail)
		}
		return fmt.Errorf("%w: %s %s（HTTP 401，Token 可能已过期或被吊销）", ErrUnauthorized, method, path)
	case resp.StatusCode == http.StatusForbidden:
		if detail := strings.TrimSpace(truncate(string(data), 160)); detail != "" {
			return fmt.Errorf("%w: %s %s（HTTP 403: %s）", ErrForbidden, method, path, detail)
		}
		return fmt.Errorf("%w: %s %s（HTTP 403）", ErrForbidden, method, path)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s %s（HTTP 404）", ErrNotFound, method, path)
	case resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("%w: %s %s（HTTP 409）: %s", ErrConflict, method, path, truncate(string(data), 256))
	case resp.StatusCode == http.StatusBadRequest:
		return fmt.Errorf("%w: %s %s（HTTP 400）: %s", ErrBadRequest, method, path, truncate(string(data), 512))
	case resp.StatusCode >= 500:
		return fmt.Errorf("%w: %s %s: HTTP %d: %s", ErrServer, method, path, resp.StatusCode, truncate(string(data), 512))
	default:
		return fmt.Errorf("gitlab api %s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(string(data), 512))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// TestConnection 测试连接与 Token 有效性（GET /user）
func (c *Client) TestConnection(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/user", nil, nil, nil)
}

// TestCloneAccess 以 git 协议验证 Token 对指定仓库的可克隆性：
// GET {repo}/info/refs?service=git-upload-pack + Basic 认证（oauth2:token），
// 与构建容器内 git clone 的鉴权路径完全一致。
// 只读克隆 Token（read_repository scope 的 PAT、项目/群组访问令牌）访问 GET /user 会 403，
// 因此 purpose=clone 的连通测试必须用本方法而非 TestConnection。
func (c *Client) TestCloneAccess(ctx context.Context, repoURL string) error {
	projectID, err := ParseProjectID(repoURL)
	if err != nil {
		return err
	}
	if projectID == "" {
		return fmt.Errorf("仓库地址缺少项目路径，无法验证克隆权限")
	}
	target := c.baseURL + "/" + projectID + "/info/refs?service=git-upload-pack"
	start := time.Now()
	err = rt.Do(ctx, c.retries, 200*time.Millisecond, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth("oauth2", c.token)
		resp, err := c.http.Do(req)
		if err != nil {
			if rt.RetryableTransport(err) {
				return rt.Mark(err)
			}
			return err
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		if rt.RetryableStatus(resp.StatusCode) || resp.StatusCode >= 500 {
			return rt.Mark(fmt.Errorf("%w: git 克隆协商 info/refs: HTTP %d", ErrServer, resp.StatusCode))
		}
		switch resp.StatusCode {
		case http.StatusOK:
			return nil
		case http.StatusUnauthorized:
			return fmt.Errorf("%w: Token 无效或已过期（git 认证 HTTP 401）", ErrUnauthorized)
		case http.StatusForbidden:
			return fmt.Errorf("%w: Token 无该仓库克隆权限（git 认证 HTTP 403）", ErrForbidden)
		case http.StatusNotFound:
			return fmt.Errorf("%w: 仓库不存在或 Token 不可见（HTTP 404），请填写该 Token 实际可访问的仓库地址", ErrNotFound)
		default:
			return fmt.Errorf("git 克隆协商 %s: HTTP %d: %s", projectID, resp.StatusCode, truncate(string(data), 256))
		}
	})
	metrics.ObserveExternalCall("gitlab", time.Since(start).Seconds(), err != nil)
	return err
}

// ListRefs 以 git 协议列举仓库分支与 Tag：
// GET {project}/info/refs?service=git-upload-pack（与克隆协商同一路径同鉴权，Basic oauth2:token），
// 解析 pkt-line ref advertisement 提取 refs/heads/* 与 refs/tags/*。
// 只读克隆 Token（read_repository）调 REST branches/tags 会 403，本方法不依赖 API 权限。
func (c *Client) ListRefs(ctx context.Context, projectID string) (branches, tags []string, err error) {
	if projectID == "" {
		return nil, nil, fmt.Errorf("项目路径为空，无法拉取分支/Tag 列表")
	}
	target := c.baseURL + "/" + projectID + "/info/refs?service=git-upload-pack"
	start := time.Now()
	err = rt.Do(ctx, c.retries, 200*time.Millisecond, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth("oauth2", c.token)
		resp, err := c.http.Do(req)
		if err != nil {
			if rt.RetryableTransport(err) {
				return rt.Mark(err)
			}
			return err
		}
		defer resp.Body.Close()
		if rt.RetryableStatus(resp.StatusCode) || resp.StatusCode >= 500 {
			return rt.Mark(fmt.Errorf("%w: git refs 协商 info/refs: HTTP %d", ErrServer, resp.StatusCode))
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusUnauthorized:
			return fmt.Errorf("%w: Token 无效或已过期（git 认证 HTTP 401）", ErrUnauthorized)
		case http.StatusForbidden:
			return fmt.Errorf("%w: Token 无该仓库克隆权限（git 认证 HTTP 403）", ErrForbidden)
		case http.StatusNotFound:
			return fmt.Errorf("%w: 仓库不存在或 Token 不可见（HTTP 404）", ErrNotFound)
		default:
			return fmt.Errorf("git refs 协商 %s: HTTP %d", projectID, resp.StatusCode)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<23))
		if readErr != nil {
			if rt.RetryableTransport(readErr) {
				return rt.Mark(readErr)
			}
			return readErr
		}
		branches, tags, err = parseInfoRefsPacket(data)
		return err
	})
	metrics.ObserveExternalCall("gitlab", time.Since(start).Seconds(), err != nil)
	if err != nil {
		return nil, nil, err
	}
	return branches, tags, nil
}

// parseInfoRefsPacket 解析 smart HTTP ref advertisement（pkt-line 编码）。
// 报文首包为 4 位十六进制长度（含头部），0000 flush / 0001 delim 仅 4 字节；
// ref 行为 "<sha> <refname>"，首条 ref 后可能带 \0 能力列表，Tag 的 ^{} 为剥离重复项。
func parseInfoRefsPacket(data []byte) (branches, tags []string, err error) {
	if len(data) < 4 {
		return nil, nil, fmt.Errorf("info/refs 响应为空或过短，无法解析分支/Tag")
	}
	if _, convErr := strconv.ParseInt(string(data[:4]), 16, 32); convErr != nil {
		return nil, nil, fmt.Errorf("info/refs 响应不是 pkt-line 格式（可能被代理或重定向改写）")
	}
	for len(data) >= 4 {
		n, convErr := strconv.ParseInt(string(data[:4]), 16, 32)
		if convErr != nil {
			break
		}
		if n < 4 {
			data = data[4:]
			continue
		}
		if int(n) > len(data) {
			break
		}
		payload := string(data[4:n])
		data = data[n:]
		if i := strings.IndexByte(payload, 0); i >= 0 {
			payload = payload[:i]
		}
		fields := strings.Fields(payload)
		if len(fields) < 2 {
			continue
		}
		ref := fields[1]
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			name := strings.TrimPrefix(ref, "refs/heads/")
			if name != "" && !strings.HasSuffix(name, "/") {
				branches = append(branches, name)
			}
		case strings.HasPrefix(ref, "refs/tags/"):
			name := strings.TrimPrefix(ref, "refs/tags/")
			if name != "" && !strings.HasSuffix(name, "^{}") {
				tags = append(tags, name)
			}
		}
	}
	if branches == nil {
		branches = []string{}
	}
	if tags == nil {
		tags = []string{}
	}
	return branches, tags, nil
}

// GetProject 获取项目信息
func (c *Client) GetProject(ctx context.Context, projectID string) (*Project, error) {
	var project Project
	if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID), nil, nil, &project); err != nil {
		return nil, err
	}
	return &project, nil
}

// GetFile 读取文件（ref 为分支名、tag 或 commit SHA）
func (c *Client) GetFile(ctx context.Context, projectID, path, ref string) (*File, error) {
	q := url.Values{"ref": []string{ref}}
	var file File
	if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/files/"+url.PathEscape(path), q, nil, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

// fileCommitAction 文件写操作 action（create / delete）
type fileCommitAction string

const (
	actionCreate fileCommitAction = "create"
	actionUpdate fileCommitAction = "update"
	actionDelete fileCommitAction = "delete"
)

// CommitAction 多文件单次提交的单个动作
type CommitAction struct {
	LastCommitID string // optimistic concurrency for update/delete
	Action       string // "create" / "update" / "delete"
	FilePath     string
	Content      string // 文本内容（delete 时忽略）
}

// commitResponse commits API 响应（取 commit SHA 用于审计）
type commitResponse struct {
	ID string `json:"id"`
}

// CommitFiles 用一次 commits API 提交多个文件（事务性：全成功或全失败）。
// content 统一 base64 编码，避免 YAML 特殊字符问题。返回 commit SHA。
func (c *Client) CommitFiles(ctx context.Context, projectID, branch, message string, actions []CommitAction) (string, error) {
	if len(actions) == 0 {
		return "", fmt.Errorf("提交动作为空")
	}
	encoded := make([]map[string]any, 0, len(actions))
	for _, a := range actions {
		if a.Action != "delete" && a.Action != "create" && a.Action != "update" {
			return "", fmt.Errorf("非法提交动作: %s", a.Action)
		}
		action := map[string]any{
			"action":    a.Action,
			"file_path": a.FilePath,
		}
		if a.Action != "delete" {
			action["encoding"] = "base64"
			action["content"] = base64.StdEncoding.EncodeToString([]byte(a.Content))
		}
		if a.LastCommitID != "" {
			action["last_commit_id"] = a.LastCommitID
		}
		encoded = append(encoded, action)
	}
	body := map[string]any{
		"branch":         branch,
		"commit_message": message,
		"actions":        encoded,
	}
	var resp commitResponse
	if err := c.do(ctx, http.MethodPost, "/projects/"+ProjectIDPath(projectID)+"/repository/commits", nil, body, &resp); err != nil {
		return "", err
	}
	return resp.ID, nil
}

// writeViaCommit 用单文件 commits API 写入（content 走 base64，避免 YAML 特殊字符问题）
func (c *Client) writeViaCommit(ctx context.Context, projectID, path, branch, message, content string, action fileCommitAction) error {
	body := map[string]any{
		"branch":         branch,
		"commit_message": message,
		"actions": []map[string]any{
			{
				"action":    string(action),
				"file_path": path,
				"encoding":  "base64",
				"content":   base64.StdEncoding.EncodeToString([]byte(content)),
			},
		},
	}
	return c.do(ctx, http.MethodPost, "/projects/"+ProjectIDPath(projectID)+"/repository/commits", nil, body, nil)
}

// CreateOrUpdateFile 在指定分支创建或更新文件（upsert：先探测存在性，404 则 create，否则 update）。
// 首次接管场景文件多为新建；更新路径覆盖重跑与失败重试。
func (c *Client) CreateOrUpdateFile(ctx context.Context, projectID, path, content, branch, message string) error {
	_, err := c.GetFile(ctx, projectID, path, branch)
	action := actionCreate
	if err == nil {
		action = actionUpdate
	} else if !errors.Is(err, ErrNotFound) {
		// 探测失败（认证/网络/服务错误）时如实上抛，避免误判为新建导致 create 撞已存在文件
		return fmt.Errorf("探测文件是否存在失败: %w", err)
	}
	if writeErr := c.writeViaCommit(ctx, projectID, path, branch, message, content, action); writeErr != nil {
		return writeErr
	}
	return nil
}

// DeleteFile 删除文件
func (c *Client) DeleteFile(ctx context.Context, projectID, path, branch, message string) error {
	return c.writeViaCommit(ctx, projectID, path, branch, message, "", actionDelete)
}

// ListBranches 列出项目分支
func (c *Client) ListBranches(ctx context.Context, projectID string) ([]Branch, error) {
	var branches []Branch
	if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/branches", nil, nil, &branches); err != nil {
		return nil, err
	}
	return branches, nil
}

// Tag 项目标签（流水线构建 TAG 下拉数据源）
type Tag struct {
	Name string `json:"name"`
}

// ListTags 列出项目标签
func (c *Client) ListTags(ctx context.Context, projectID string) ([]Tag, error) {
	var tags []Tag
	if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/tags", nil, nil, &tags); err != nil {
		return nil, err
	}
	return tags, nil
}

// CreateTag 在指定 ref（分支名、tag 或 commit SHA）上创建仓库标签（POST /projects/:id/repository/tags）。
func (c *Client) CreateTag(ctx context.Context, projectID, tagName, ref, message string) error {
	projectID = strings.TrimSpace(projectID)
	tagName = strings.TrimSpace(tagName)
	ref = strings.TrimSpace(ref)
	if projectID == "" || tagName == "" || ref == "" {
		return fmt.Errorf("创建标签的项目、标签名与引用均不能为空")
	}
	body := map[string]any{
		"tag_name": tagName,
		"ref":      ref,
	}
	if msg := strings.TrimSpace(message); msg != "" {
		body["message"] = msg
	}
	return c.do(ctx, http.MethodPost, "/projects/"+ProjectIDPath(projectID)+"/repository/tags", nil, body, nil)
}

// CreateBranch 从 ref 创建分支（分支已存在返回 ErrConflict）
func (c *Client) CreateBranch(ctx context.Context, projectID, branch, ref string) error {
	q := url.Values{"branch": []string{branch}, "ref": []string{ref}}
	return c.do(ctx, http.MethodPost, "/projects/"+ProjectIDPath(projectID)+"/repository/branches", q, nil, nil)
}

// CreateMergeRequest 创建 MR
func (c *Client) CreateMergeRequest(ctx context.Context, projectID, source, target, title, description string) (*MergeRequest, error) {
	body := map[string]any{
		"source_branch": source,
		"target_branch": target,
		"title":         title,
		"description":   description,
	}
	var mr MergeRequest
	if err := c.do(ctx, http.MethodPost, "/projects/"+ProjectIDPath(projectID)+"/merge_requests", nil, body, &mr); err != nil {
		return nil, err
	}
	return &mr, nil
}

// GetTree 获取目录树（recursive 时包含子目录内容；分页拉取避免默认每页 20 条导致大 Chart 静默丢文件）
func (c *Client) GetTree(ctx context.Context, projectID, path, ref string, recursive bool) ([]TreeNode, error) {
	q := url.Values{
		"ref":       []string{ref},
		"recursive": []string{strconv.FormatBool(recursive)},
		"per_page":  []string{"100"},
	}
	if path != "" {
		q.Set("path", path)
	}
	var all []TreeNode
	for page := 1; page <= 50; page++ {
		q.Set("page", strconv.Itoa(page))
		var nodes []TreeNode
		if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/tree", q, nil, &nodes); err != nil {
			return nil, err
		}
		if len(nodes) == 0 {
			break
		}
		all = append(all, nodes...)
		if len(nodes) < 100 {
			break
		}
	}
	return all, nil
}

// ListTreeEntries requires a complete, readable listing before callers infer absence.
func (c *Client) ListTreeEntries(ctx context.Context, projectID, path, ref string) ([]TreeNode, error) {
	var entries []TreeNode
	q := url.Values{"ref": {ref}, "per_page": {"100"}}
	if path != "" {
		q.Set("path", path)
	}
	for page := 1; page <= 100; page++ {
		q.Set("page", strconv.Itoa(page))
		var nodes []TreeNode
		if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/tree", q, nil, &nodes); err != nil {
			return nil, err
		}
		if nodes == nil {
			return nil, fmt.Errorf("GitLab 目录树响应不完整")
		}
		if len(nodes) == 0 {
			return entries, nil
		}
		entries = append(entries, nodes...)
	}
	return nil, fmt.Errorf("GitLab 目录树超出核验范围")
}

func (c *Client) HasCommit(ctx context.Context, projectID, sha string) bool {
	if sha == "" {
		return false
	}
	var commit commitResponse
	err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/commits/"+url.PathEscape(sha), nil, nil, &commit)
	return err == nil && commit.ID == sha
}

// GetBranch resolves only a branch, never a tag or detached commit.
func (c *Client) GetBranch(ctx context.Context, projectID, name string) (*Branch, error) {
	var b Branch
	if err := c.do(ctx, http.MethodGet, "/projects/"+ProjectIDPath(projectID)+"/repository/branches/"+url.PathEscape(name), nil, nil, &b); err != nil {
		return nil, err
	}
	return &b, nil
}
