package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SWRConfig 华为云 SWR 对接配置（AK/SK 换取 IAM 临时 Token）
type SWRConfig struct {
	Region    string `json:"region"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	// SecretKeySet 回显标记：SK 已配置（SK 本身不回传）
	SecretKeySet bool   `json:"secret_key_set"`
	ProjectID    string `json:"project_id"`
}

func (c SWRConfig) validate() error {
	missing := make([]string, 0, 3)
	if strings.TrimSpace(c.Region) == "" {
		missing = append(missing, "region")
	}
	if strings.TrimSpace(c.AccessKey) == "" {
		missing = append(missing, "access_key")
	}
	if strings.TrimSpace(c.SecretKey) == "" {
		missing = append(missing, "secret_key")
	}
	if len(missing) > 0 {
		return fmt.Errorf("SWR 配置缺少必填项: %s", strings.Join(missing, ", "))
	}
	return nil
}

// SWRClient 华为云容器镜像服务（Software Repository for Cloud）
type SWRClient struct {
	cfg  SWRConfig
	http *http.Client

	// endpointOverride 端点覆盖（单元测试注入假服务；生产恒为空，
	// 端点按 region 拼接官方域名并由 ValidateSWRRegion 保证 region 合法）
	endpointOverride string

	mu     sync.Mutex
	token  string
	expiry time.Time
}

func NewSWRClient(cfg SWRConfig) *SWRClient {
	return &SWRClient{
		cfg:  cfg,
		http: newRegistryHTTPClient(15 * time.Second),
	}
}

// iamURL IAM 认证端点
func (c *SWRClient) iamURL() string {
	if c.endpointOverride != "" {
		return c.endpointOverride + "/v3/auth/tokens"
	}
	return "https://iam." + c.cfg.Region + ".myhuaweicloud.com/v3/auth/tokens"
}

// swrHost SWR API 主机前缀
func (c *SWRClient) swrHost() string {
	if c.endpointOverride != "" {
		return c.endpointOverride
	}
	return "https://swr." + c.cfg.Region + ".myhuaweicloud.com"
}

// iamTokenBody 构造华为云 IAM v3 token 请求体（AK/SK → temporary token）
type iamTokenScope struct {
	Project struct {
		ID string `json:"id"`
	} `json:"project"`
}

type iamTokenBody struct {
	Auth struct {
		Identity struct {
			Methods  []string `json:"methods"`
			Identity struct {
				User struct {
					Name   string `json:"name"`
					Domain struct {
						Name string `json:"name"`
					} `json:"domain"`
					Password string `json:"password"`
				} `json:"user"`
			} `json:"password"`
		} `json:"identity"`
		// Scope 项目级 token 需要；为 nil 时签发 unscoped token（仅验证 AK/SK 有效性）
		Scope *iamTokenScope `json:"scope,omitempty"`
	} `json:"auth"`
}

func (c *SWRClient) fetchToken(ctx context.Context) (string, error) {
	if err := c.cfg.validate(); err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	c.mu.Lock()
	if c.token != "" && time.Now().Before(c.expiry) {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()

	body := iamTokenBody{}
	body.Auth.Identity.Methods = []string{"token"}
	// SWR 常见场景：IAM 用户名与 domain 同名（主账号子用户填实际 IAM 用户名/domain）
	body.Auth.Identity.Identity.User.Name = c.cfg.AccessKey
	body.Auth.Identity.Identity.User.Domain.Name = c.cfg.AccessKey
	body.Auth.Identity.Identity.User.Password = c.cfg.SecretKey
	if c.cfg.ProjectID != "" {
		body.Auth.Scope = &iamTokenScope{}
		body.Auth.Scope.Project.ID = c.cfg.ProjectID
	}
	payload, _ := json.Marshal(body)

	endpoint := c.iamURL()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: IAM 认证请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", fmt.Errorf("%w: 华为云 IAM 认证失败，请检查 AK/SK", ErrUnauthorized)
	}
	if resp.StatusCode != http.StatusCreated {
		// 不回读响应体：IAM 错误详情不进入对外错误文案
		return "", fmt.Errorf("%w: IAM 认证返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
	token := resp.Header.Get("X-Subject-Token")
	if token == "" {
		return "", fmt.Errorf("IAM 响应缺少 X-Subject-Token")
	}
	c.mu.Lock()
	c.token = token
	c.expiry = time.Now().Add(20 * time.Minute) // IAM token 有效期通常 24h，保守缓存 20 分钟
	c.mu.Unlock()
	return token, nil
}

type swrTagListResponse struct {
	Tags []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

type swrTagDetailResponse struct {
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	Created  string `json:"created"` // RFC3339
	Size     int64  `json:"size"`
	Manifest struct {
		Size int64 `json:"size"`
	} `json:"manifest"`
}

// ListTags 拉取 SWR 仓库 Tag 列表（按需求路径 /v2/{projectID}/{repo}/tags/list），
// 创建时间取自各 Tag 的 Manifest（created 字段），按时间倒序。
func (c *SWRClient) ListTags(ctx context.Context, repo string, limit int) ([]TagInfo, error) {
	if limit <= 0 {
		limit = DefaultTagLimit
	}
	token, err := c.fetchToken(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.cfg.ProjectID) == "" {
		return nil, fmt.Errorf("SWR 配置缺少 project_id，请在系统设置或凭证中补充")
	}
	escapedRepo, err := escapeRepoPath(repo)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v2/%s/%s/tags/list?limit=%d&order=createTime_desc",
		c.swrHost(), escapeSegment(c.cfg.ProjectID), escapedRepo, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Auth-Token", token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: SWR 请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		// token 可能失效，清缓存后返回认证错误（下次调用重新换取）
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: SWR 认证失败，请检查 AK/SK 与项目 ID", ErrUnauthorized)
	case http.StatusNotFound:
		return nil, ErrRepositoryNotFound
	default:
		// 不回读响应体：SWR 错误详情不进入对外错误文案
		return nil, fmt.Errorf("%w: SWR 列表接口返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}

	var list swrTagListResponse
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("解析 SWR Tag 列表失败: %w", err)
	}
	out := make([]TagInfo, 0, len(list.Tags))
	for _, tag := range list.Tags {
		info := TagInfo{Tag: tag.Name}
		// Manifest 解析创建时间（容错：单 tag 失败不中断整体）
		if detail, err := c.tagDetail(ctx, token, repo, tag.Name); err == nil {
			info.Size = detail.Size
			info.Digest = strings.TrimSpace(detail.Digest)
			if t, err := time.Parse(time.RFC3339, detail.Created); err == nil {
				info.CreatedAt = t
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// Ping 验证 SWR 凭证有效性：通过 IAM 换取临时 Token
// （project_id 已配置时签发项目级 token，否则签发 unscoped token 仅验证 AK/SK）
func (c *SWRClient) Ping(ctx context.Context) error {
	_, err := c.fetchToken(ctx)
	if err != nil {
		return err
	}
	return nil
}

type swrNamespaceListResponse struct {
	Namespaces []json.RawMessage `json:"namespaces"`
}

// ListNamespaces 列出 SWR 组织（应用表单的项目下拉数据源）。
// 组织名即镜像路径 {host}/{namespace}/{repo} 的首段；响应元素兼容字符串与 {name} 对象两种形态
func (c *SWRClient) ListNamespaces(ctx context.Context) ([]string, error) {
	token, err := c.fetchToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := c.swrHost() + "/v2/manage/namespaces?limit=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Auth-Token", token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: SWR 请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: SWR 认证失败，请检查 AK/SK 与项目 ID", ErrUnauthorized)
	default:
		// 不回读响应体：SWR 错误详情不进入对外错误文案
		return nil, fmt.Errorf("%w: SWR 组织列表接口返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
	var list swrNamespaceListResponse
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("解析 SWR 组织列表失败: %w", err)
	}
	out := make([]string, 0, len(list.Namespaces))
	for _, raw := range list.Namespaces {
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			var obj struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &obj); err != nil || obj.Name == "" {
				continue
			}
			name = obj.Name
		}
		if name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

func (c *SWRClient) tagDetail(ctx context.Context, token string, repo string, tag string) (*swrTagDetailResponse, error) {
	escapedRepo, err := escapeRepoPath(repo)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v2/%s/%s/tags/%s",
		c.swrHost(), escapeSegment(c.cfg.ProjectID), escapedRepo, url.PathEscape(tag))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Auth-Token", token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("SWR tag 详情返回 %d", resp.StatusCode)
	}
	var detail swrTagDetailResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&detail); err != nil {
		return nil, err
	}
	return &detail, nil
}
