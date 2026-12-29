package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type HarborClient struct {
	baseURL  string
	username string
	password string
	http     *http.Client
}

func NewHarborClient(baseURL string, username string, password string) *HarborClient {
	return NewHarborClientWithTLS(baseURL, username, password, false)
}

func NewHarborClientWithTLS(baseURL string, username string, password string, insecureSkipVerify bool) *HarborClient {
	return &HarborClient{
		baseURL:  strings.TrimSuffix(baseURL, "/"),
		username: username,
		password: password,
		http:     newRegistryHTTPClientWithTLS(15*time.Second, insecureSkipVerify),
	}
}

type harborArtifact struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Tags   []struct {
		Name     string    `json:"name"`
		PullTime time.Time `json:"pull_time"`
		PushTime time.Time `json:"push_time"`
	} `json:"tags"`
}

func (c *HarborClient) ListTags(ctx context.Context, repo string, limit int) ([]TagInfo, error) {
	if limit <= 0 {
		limit = DefaultTagLimit
	}
	project, name := "library", repo
	if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
		project, name = parts[0], parts[1]
	}
	// Harbor v2 要求 repository_name 中的 / 双重编码为 %252F；
	// 单层编码 %2F 会被服务端提前解成路径分隔符导致 404
	escapedName := strings.ReplaceAll(url.PathEscape(name), "%2F", "%252F")
	endpoint := fmt.Sprintf(
		"%s/api/v2.0/projects/%s/repositories/%s/artifacts?page=1&page_size=%d&with_tag=true",
		c.baseURL, url.PathEscape(project), escapedName, limit,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: harbor api 调用失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case http.StatusNotFound:
		return nil, ErrRepositoryNotFound
	default:
		// 不回读响应体：下游错误响应内容不进入对外错误文案（半盲 SSRF 探测面收敛）
		return nil, fmt.Errorf("%w: harbor api HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var artifacts []harborArtifact
	if err := json.Unmarshal(body, &artifacts); err != nil {
		return nil, fmt.Errorf("解析 Harbor 响应失败: %w", err)
	}
	tags := make([]TagInfo, 0, len(artifacts))
	for _, artifact := range artifacts {
		for _, tag := range artifact.Tags {
			createdAt := tag.PushTime
			if createdAt.IsZero() {
				createdAt = tag.PullTime
			}
			tags = append(tags, TagInfo{Tag: tag.Name, CreatedAt: createdAt, Size: artifact.Size, Digest: strings.TrimSpace(artifact.Digest)})
		}
	}
	return SortByCreatedDesc(tags), nil
}

// TagExists 精确探测 Harbor 仓库中指定 Tag 是否存在（GET artifacts/{tag}）。
// 返回 (false, nil) 表示仓库或 Tag 明确不存在（HTTP 404）；认证/网络异常返回 error 供调用方区分。
func (c *HarborClient) TagExists(ctx context.Context, repo, tag string) (bool, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return false, nil
	}
	project, name := "library", repo
	if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
		project, name = parts[0], parts[1]
	}
	escapedName := strings.ReplaceAll(url.PathEscape(name), "%2F", "%252F")
	endpoint := fmt.Sprintf(
		"%s/api/v2.0/projects/%s/repositories/%s/artifacts/%s",
		c.baseURL, url.PathEscape(project), escapedName, escapeSegment(tag),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: harbor api 调用失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, ErrUnauthorized
	default:
		return false, fmt.Errorf("%w: harbor api HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
}

// CheckManifest 通过 Docker Registry V2 HEAD Manifest 校验 Harbor 镜像存在性并返回 sha256 Digest
func (c *HarborClient) CheckManifest(ctx context.Context, repo, reference string) (bool, string, error) {
	return checkRegistryV2Manifest(ctx, c.http, c.baseURL, repo, reference, c.username, c.password)
}

// Ping 验证 Harbor 凭证：请求当前用户信息，认证失败返回 ErrUnauthorized
func (c *HarborClient) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v2.0/users/current", nil)
	if err != nil {
		return err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: harbor api 调用失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrUnauthorized
	default:
		return fmt.Errorf("%w: harbor api HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
}

type harborProject struct {
	Name string `json:"name"`
}

// ListProjects 列出 Harbor 项目（应用表单的项目下拉数据源），按名称排序
func (c *HarborClient) ListProjects(ctx context.Context) ([]string, error) {
	endpoint := c.baseURL + "/api/v2.0/projects?page=1&page_size=100&sort=name"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: harbor api 调用失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrUnauthorized
	default:
		// 不回读响应体：下游错误响应内容不进入对外错误文案（半盲 SSRF 探测面收敛）
		return nil, fmt.Errorf("%w: harbor api HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var projects []harborProject
	if err := json.Unmarshal(body, &projects); err != nil {
		return nil, fmt.Errorf("解析 Harbor 项目列表失败: %w", err)
	}
	out := make([]string, 0, len(projects))
	for _, p := range projects {
		if p.Name != "" {
			out = append(out, p.Name)
		}
	}
	return out, nil
}
