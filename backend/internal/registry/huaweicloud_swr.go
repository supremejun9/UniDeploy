package registry

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	swrSDKDateFormat  = "20060102T150405Z"
	swrSignAlgorithm  = "SDK-HMAC-SHA256"
	swrHeaderXSDKDate = "X-Sdk-Date"
	swrSignedHeaders  = "host;x-sdk-date"
)

// SWRConfig 华为云 SWR 对接配置（标准 APIGW AK/SK 签名 + Docker V2 Bearer 兼容降级；ProjectID 可选）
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

	// nowFunc 单元测试注入固定时钟（默认 time.Now）
	nowFunc func() time.Time
}

func NewSWRClient(cfg SWRConfig) *SWRClient {
	return &SWRClient{
		cfg:  cfg,
		http: newRegistryHTTPClient(15 * time.Second),
	}
}

func (c *SWRClient) now() time.Time {
	if c.nowFunc != nil {
		return c.nowFunc().UTC()
	}
	return time.Now().UTC()
}

// swrHost SWR API / Registry 主机前缀
func (c *SWRClient) swrHost() string {
	if c.endpointOverride != "" {
		return strings.TrimSuffix(c.endpointOverride, "/")
	}
	return "https://swr." + strings.TrimSpace(c.cfg.Region) + ".myhuaweicloud.com"
}

// rfc3986Escape 按 RFC 3986 编码（仅保留 A-Za-z0-9-_.~ 不编码，空格编为 %20）
func rfc3986Escape(s string) string {
	var buf strings.Builder
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == '~' {
			buf.WriteByte(b)
		} else {
			fmt.Fprintf(&buf, "%%%02X", b)
		}
	}
	return buf.String()
}

// buildSWRCanonicalURI 构造华为云 APIGW CanonicalURI：逐段 RFC3986 编码，且末尾必须带 "/"
func buildSWRCanonicalURI(u *url.URL) string {
	rawPath := u.EscapedPath()
	if rawPath == "" {
		return "/"
	}
	segments := strings.Split(rawPath, "/")
	encoded := make([]string, len(segments))
	for i, seg := range segments {
		unescaped, err := url.PathUnescape(seg)
		if err != nil {
			unescaped = seg
		}
		encoded[i] = rfc3986Escape(unescaped)
	}
	uri := strings.Join(encoded, "/")
	if !strings.HasSuffix(uri, "/") {
		uri += "/"
	}
	return uri
}

// buildSWRCanonicalQuery 构造华为云 APIGW CanonicalQueryString：按 key、value 字典序排列并 RFC3986 编码
func buildSWRCanonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		ek := rfc3986Escape(k)
		vs := append([]string(nil), values[k]...)
		sort.Strings(vs)
		if len(vs) == 0 {
			pairs = append(pairs, ek+"=")
			continue
		}
		for _, v := range vs {
			pairs = append(pairs, ek+"="+rfc3986Escape(v))
		}
	}
	return strings.Join(pairs, "&")
}

// SignSWRRequest 按华为云 APIGW SDK-HMAC-SHA256 规范为请求注入 X-Sdk-Date 与 Authorization 头。
// CanonicalRequest =
//
//	Method + "\n" + CanonicalURI(末尾带/) + "\n" + CanonicalQueryString + "\n" +
//	CanonicalHeaders(host, x-sdk-date) + "\n" + SignedHeaders + "\n" + HexEncode(SHA256(body))
func SignSWRRequest(req *http.Request, accessKey, secretKey string, at time.Time) (string, error) {
	if req == nil || req.URL == nil {
		return "", errors.New("SWR 签名请求不能为空")
	}
	var bodyBytes []byte
	if req.Body != nil && req.Body != http.NoBody {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		if err != nil {
			return "", fmt.Errorf("读取请求体失败: %w", err)
		}
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	sdkDate := req.Header.Get(swrHeaderXSDKDate)
	if sdkDate == "" {
		sdkDate = at.UTC().Format(swrSDKDateFormat)
		req.Header.Set(swrHeaderXSDKDate, sdkDate)
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	canonicalURI := buildSWRCanonicalURI(req.URL)
	canonicalQuery := buildSWRCanonicalQuery(req.URL.RawQuery)
	canonicalHeaders := fmt.Sprintf("host:%s\nx-sdk-date:%s\n", strings.TrimSpace(host), strings.TrimSpace(sdkDate))
	bodySum := sha256.Sum256(bodyBytes)
	bodyHex := hex.EncodeToString(bodySum[:])

	canonicalRequest := fmt.Sprintf("%s\n%s\n%s\n%s\n%s\n%s",
		strings.ToUpper(req.Method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		swrSignedHeaders,
		bodyHex,
	)

	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := fmt.Sprintf("%s\n%s\n%s", swrSignAlgorithm, sdkDate, hex.EncodeToString(crSum[:]))

	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))

	authHeader := fmt.Sprintf("%s Access=%s, SignedHeaders=%s, Signature=%s",
		swrSignAlgorithm, accessKey, swrSignedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
	return canonicalRequest, nil
}

// splitSWRNamespaceAndRepo 拆分 SWR 镜像路径为 (namespace, repository)：
//   - "team/order-service" -> ("team", "order-service")
//   - "team/group/order-service" -> ("team", "group$order-service")（华为云 SWR API 规范：多级仓库名 / 替换为 $）
//   - "order-service"（无组织前缀兜底） -> ("library", "order-service")
//   - 含空段、"." 或 ".." 路径穿越直接拒绝
func splitSWRNamespaceAndRepo(repo string) (namespace string, swrRepo string, fullV2Repo string, err error) {
	trimmed := strings.Trim(strings.TrimSpace(repo), "/")
	if trimmed == "" {
		return "", "", "", errors.New("SWR 仓库名不能为空")
	}
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", "", "", fmt.Errorf("仓库名含非法路径段: %q", p)
		}
	}
	if len(parts) == 1 {
		return "library", parts[0], "library/" + parts[0], nil
	}
	return parts[0], strings.Join(parts[1:], "$"), strings.Join(parts, "/"), nil
}

type swrManageTagItem struct {
	Tag      string `json:"Tag"`
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
	Created  string `json:"created"`
	Updated  string `json:"updated"`
	Manifest string `json:"manifest"`
}

func (item swrManageTagItem) toTagInfo() (TagInfo, bool) {
	name := strings.TrimSpace(item.Tag)
	if name == "" {
		name = strings.TrimSpace(item.Name)
	}
	if name == "" {
		return TagInfo{}, false
	}
	var createdAt time.Time
	for _, ts := range []string{item.Updated, item.Created} {
		if ts == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			createdAt = t
			break
		}
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			createdAt = t
			break
		}
	}
	return TagInfo{
		Tag:       name,
		CreatedAt: createdAt,
		Size:      item.Size,
		Digest:    strings.TrimSpace(item.Digest),
	}, true
}

func parseSWRManageTagsPayload(data []byte) ([]TagInfo, error) {
	trimmed := bytes.TrimSpace(data)
	var items []swrManageTagItem
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("解析 SWR Tag 列表失败: %w", err)
		}
	} else {
		var wrapper struct {
			Tags []swrManageTagItem `json:"tags"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			return nil, fmt.Errorf("解析 SWR Tag 列表失败: %w", err)
		}
		items = wrapper.Tags
	}
	out := make([]TagInfo, 0, len(items))
	for _, it := range items {
		if info, ok := it.toTagInfo(); ok {
			out = append(out, info)
		}
	}
	return SortByCreatedDesc(out), nil
}

func (c *SWRClient) doSignedRequest(ctx context.Context, method, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if _, err := SignSWRRequest(req, c.cfg.AccessKey, c.cfg.SecretKey, c.now()); err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: SWR 请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	return resp, nil
}

// fetchDockerV2Token 通过 SWR Docker Registry V2 认证端点换取 Bearer Token（免 IAM API 权限 / 免 project_id）
func (c *SWRClient) fetchDockerV2Token(ctx context.Context, scope string) (string, error) {
	user, pass := SWRDockerLoginCredential(c.cfg.Region, c.cfg.AccessKey, c.cfg.SecretKey)
	q := url.Values{}
	q.Set("service", "dockyard")
	if scope != "" {
		q.Set("scope", scope)
	}
	authURL := c.swrHost() + "/swr/auth/v2/registry/auth?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(user, pass)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: SWR Docker V2 认证请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", fmt.Errorf("%w: 华为云 SWR 认证失败，请检查区域与 AK/SK", ErrUnauthorized)
	default:
		return "", fmt.Errorf("%w: SWR Docker V2 认证返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}

	var payload struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("解析 SWR Docker V2 Token 失败: %w", err)
	}
	tok := strings.TrimSpace(payload.Token)
	if tok == "" {
		tok = strings.TrimSpace(payload.AccessToken)
	}
	if tok == "" {
		return "", fmt.Errorf("%w: SWR Docker V2 响应缺少 token", ErrRegistryConnectionFailed)
	}
	return tok, nil
}

// listTagsViaDockerV2 APIGW 无管理面 IAM 权限（401/403）时的标准 Docker Registry V2 降级链路
func (c *SWRClient) listTagsViaDockerV2(ctx context.Context, v2Repo string, limit int) ([]TagInfo, error) {
	escapedRepo, err := escapeRepoPath(v2Repo)
	if err != nil {
		return nil, err
	}
	token, err := c.fetchDockerV2Token(ctx, fmt.Sprintf("repository:%s:pull", v2Repo))
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v2/%s/tags/list?n=%d", c.swrHost(), escapedRepo, limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: SWR V2 Tag 列表请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%w: 华为云 SWR 认证失败，请检查区域与 AK/SK", ErrUnauthorized)
	case http.StatusNotFound:
		return nil, ErrRepositoryNotFound
	default:
		return nil, fmt.Errorf("%w: SWR V2 列表接口返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var v2Resp struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(data, &v2Resp); err != nil {
		return nil, fmt.Errorf("解析 SWR V2 Tag 列表失败: %w", err)
	}
	names := v2Resp.Tags
	if len(names) > limit {
		names = names[:limit]
	}
	out := make([]TagInfo, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		info := TagInfo{Tag: name}
		// 最佳努力通过 HEAD Manifest 补充 Digest（单 Tag 失败不中断）
		headURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.swrHost(), escapedRepo, rfc3986Escape(name))
		if hreq, herr := http.NewRequestWithContext(ctx, http.MethodHead, headURL, nil); herr == nil {
			hreq.Header.Set("Authorization", "Bearer "+token)
			hreq.Header.Set("Accept", manifestAccept)
			if hresp, herr := c.http.Do(hreq); herr == nil {
				if hresp.StatusCode == http.StatusOK {
					info.Digest = strings.TrimSpace(hresp.Header.Get("Docker-Content-Digest"))
				}
				_ = hresp.Body.Close()
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// ListTags 拉取 SWR 仓库 Tag 列表：
// 优先使用华为云标准 APIGW SDK-HMAC-SHA256 签名请求 /v2/manage/namespaces/{namespace}/repos/{repository}/tags
// （单次请求直接拿齐 Tag / Digest / Size / 更新时间，无需填写 project_id）；
// 当子账号仅授予容器镜像推拉权限而无 APIGW 管理面权限（返回 401/403）时，自动优雅降级为
// Docker Registry V2 Bearer Token（/swr/auth/v2/registry/auth + /v2/<ns>/<repo>/tags/list）。
func (c *SWRClient) ListTags(ctx context.Context, repo string, limit int) ([]TagInfo, error) {
	if limit <= 0 {
		limit = DefaultTagLimit
	}
	if err := c.cfg.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	namespace, swrRepo, v2Repo, err := splitSWRNamespaceAndRepo(repo)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v2/manage/namespaces/%s/repos/%s/tags?limit=%d&offset=0&order_column=updated&order_type=desc",
		c.swrHost(), rfc3986Escape(namespace), rfc3986Escape(swrRepo), limit)

	resp, err := c.doSignedRequest(ctx, http.MethodGet, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		tags, perr := parseSWRManageTagsPayload(data)
		if perr != nil {
			return nil, perr
		}
		if len(tags) > limit {
			tags = tags[:limit]
		}
		return tags, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		// 子账号可能未开通 APIGW 管理面 IAM 策略：尝试标准 Docker V2 Bearer 认证兜底
		return c.listTagsViaDockerV2(ctx, v2Repo, limit)
	case http.StatusNotFound:
		return nil, ErrRepositoryNotFound
	default:
		// 不回读响应体：SWR 错误详情不进入对外错误文案（防 SSRF 响应回显）
		return nil, fmt.Errorf("%w: SWR 列表接口返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
}

// TestConnection 验证 SWR 凭证连通性：
// 先以 SDK-HMAC-SHA256 请求 /v2/manage/namespaces；若子账号无管理面权限（401/403），
// 自动回退校验 Docker V2 派生登录凭证（/swr/auth/v2/registry/auth），免填 project_id 即可验活。
func (c *SWRClient) TestConnection(ctx context.Context) error {
	if err := c.cfg.validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	endpoint := c.swrHost() + "/v2/manage/namespaces"
	resp, err := c.doSignedRequest(ctx, http.MethodGet, endpoint)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		_, verr := c.fetchDockerV2Token(ctx, "")
		return verr
	default:
		return fmt.Errorf("%w: SWR 连通性探测返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
}

// Ping 验证 SWR 凭证有效性（与 ProbeCredential 兼容，委托 TestConnection）
func (c *SWRClient) Ping(ctx context.Context) error {
	return c.TestConnection(ctx)
}

// CheckManifest 精确校验 SWR 仓库中指定 Tag 或 Digest 是否存在并返回 Digest
func (c *SWRClient) CheckManifest(ctx context.Context, repo, reference string) (bool, string, error) {
	if err := c.cfg.validate(); err != nil {
		return false, "", fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	_, _, v2Repo, err := splitSWRNamespaceAndRepo(repo)
	if err != nil {
		return false, "", err
	}
	user, pass := SWRDockerLoginCredential(c.cfg.Region, c.cfg.AccessKey, c.cfg.SecretKey)
	return checkRegistryV2Manifest(ctx, c.http, c.swrHost(), v2Repo, reference, user, pass)
}

// TagExists 实现 TagExistenceChecker 接口：通过轻量 HEAD Manifest 判断 Tag 是否存在
func (c *SWRClient) TagExists(ctx context.Context, repo, tag string) (bool, error) {
	exists, _, err := c.CheckManifest(ctx, repo, tag)
	return exists, err
}

type swrNamespaceListResponse struct {
	Namespaces []json.RawMessage `json:"namespaces"`
}

// ListNamespaces 列出 SWR 组织（应用表单的项目下拉数据源）。
// 组织名即镜像路径 {host}/{namespace}/{repo} 的首段；响应兼容对象数组与 {namespaces:[...]} 两种形态。
func (c *SWRClient) ListNamespaces(ctx context.Context) ([]string, error) {
	if err := c.cfg.validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnauthorized, err)
	}
	endpoint := c.swrHost() + "/v2/manage/namespaces"
	resp, err := c.doSignedRequest(ctx, http.MethodGet, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%w: 华为云 SWR 认证或组织读取权限不足，请检查 AK/SK 与 IAM 权限", ErrUnauthorized)
	default:
		return nil, fmt.Errorf("%w: SWR 组织列表接口返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	trimmed := bytes.TrimSpace(data)
	var rawItems []json.RawMessage
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			return nil, fmt.Errorf("解析 SWR 组织列表失败: %w", err)
		}
	} else {
		var list swrNamespaceListResponse
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("解析 SWR 组织列表失败: %w", err)
		}
		rawItems = list.Namespaces
	}

	out := make([]string, 0, len(rawItems))
	for _, raw := range rawItems {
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
