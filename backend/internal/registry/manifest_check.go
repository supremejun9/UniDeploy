package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ManifestChecker 可选接口：通过 Docker Registry V2 HEAD Manifest 轻量校验镜像存在性并返回 sha256 Digest
type ManifestChecker interface {
	CheckManifest(ctx context.Context, repo, reference string) (exists bool, digest string, err error)
}

// ParseImageReference 解析镜像引用（如 harbor.example.com/team/app:v1.2.0、
// swr.cn-north-4.myhuaweicloud.com/org/app:v1@sha256:... 或 nginx:1.25），
// 返回 (显式 scheme[可空], registryHost, repo, reference[tag 或 sha256:...], error)。
func ParseImageReference(imageRef string) (scheme, host, repo, reference string, err error) {
	ref := strings.TrimSpace(imageRef)
	if ref == "" {
		return "", "", "", "", errors.New("镜像引用不能为空")
	}
	if strings.ContainsAny(ref, " \t\r\n\"'") {
		return "", "", "", "", fmt.Errorf("镜像引用含非法字符: %q", imageRef)
	}
	switch {
	case strings.HasPrefix(ref, "https://"):
		scheme = "https"
		ref = strings.TrimPrefix(ref, "https://")
	case strings.HasPrefix(ref, "http://"):
		scheme = "http"
		ref = strings.TrimPrefix(ref, "http://")
	}
	ref = strings.TrimLeft(ref, "/")
	if ref == "" {
		return "", "", "", "", errors.New("镜像引用缺少仓库路径")
	}

	// 先剥离 @sha256:... Digest（若同时携带 :tag@sha256:...，以不可变 Digest 作为 Manifest 查询 reference）
	var digestRef string
	if at := strings.Index(ref, "@"); at >= 0 {
		digestRef = strings.TrimSpace(ref[at+1:])
		ref = ref[:at]
		if !strings.HasPrefix(digestRef, "sha256:") || len(digestRef) <= len("sha256:") {
			return "", "", "", "", fmt.Errorf("镜像 Digest 格式非法: %q", digestRef)
		}
	}

	// 在最后一个 '/' 之后剥离 :tag（避免误切 host:port 中的端口）
	lastSlash := strings.LastIndex(ref, "/")
	tagPart := ""
	namePart := ref
	if colon := strings.Index(ref[lastSlash+1:], ":"); colon >= 0 {
		splitPos := lastSlash + 1 + colon
		namePart = ref[:splitPos]
		tagPart = ref[splitPos+1:]
		if tagPart == "" {
			return "", "", "", "", fmt.Errorf("镜像 Tag 不能为空: %q", imageRef)
		}
	}

	if digestRef != "" {
		reference = digestRef
	} else if tagPart != "" {
		reference = tagPart
	} else {
		reference = "latest"
	}

	// 拆分 host 与 repo：首段含 '.' 或 ':' 或为 localhost 视为显式域名，否则按 Docker Hub 解释
	firstSlash := strings.Index(namePart, "/")
	if firstSlash < 0 {
		host = "registry-1.docker.io"
		repo = "library/" + namePart
	} else {
		firstSeg := namePart[:firstSlash]
		rest := namePart[firstSlash+1:]
		if strings.ContainsAny(firstSeg, ".:") || firstSeg == "localhost" {
			host = firstSeg
			repo = rest
		} else {
			host = "registry-1.docker.io"
			repo = namePart
		}
	}

	if strings.TrimSpace(host) == "" || strings.TrimSpace(repo) == "" {
		return "", "", "", "", fmt.Errorf("镜像引用缺少主机或仓库名: %q", imageRef)
	}
	if _, err := escapeRepoPath(repo); err != nil {
		return "", "", "", "", err
	}
	return scheme, host, repo, reference, nil
}

// CheckImageManifest 发版前轻量探测目标镜像在 Harbor / 华为云 SWR / DockerHub 等 V2 仓库中是否真实存在：
// 发送 HEAD /v2/<name>/manifests/<reference>（Accept Docker Manifest v2 / Manifest List / OCI Manifest & Index），
// 自动处理 Basic 与 Www-Authenticate Bearer Token 换票，返回 (exists, sha256Digest, error)。
func CheckImageManifest(ctx context.Context, imageRef string, cred CredentialParams) (bool, string, error) {
	explicitScheme, host, repo, reference, err := ParseImageReference(imageRef)
	if err != nil {
		return false, "", err
	}

	scheme := explicitScheme
	if scheme == "" {
		scheme = resolveSchemeForHost(host, cred.RegistryURL)
	}
	baseURL := scheme + "://" + host
	if err := ValidateEndpointURL(baseURL); err != nil {
		return false, "", err
	}

	user, pass, err := resolveV2BasicAuth(host, cred)
	if err != nil {
		return false, "", err
	}
	client := newRegistryHTTPClientWithTLS(15*time.Second, cred.InsecureSkipTLSVerify)
	return checkRegistryV2Manifest(ctx, client, baseURL, repo, reference, user, pass)
}

func resolveSchemeForHost(host, credRegistryURL string) string {
	credBase, _ := SplitBaseAndPrefix(credRegistryURL)
	if credBase != "" {
		if u, err := url.Parse(credBase); err == nil && strings.EqualFold(u.Host, host) && (u.Scheme == "http" || u.Scheme == "https") {
			return u.Scheme
		}
	}
	return "https"
}

func resolveV2BasicAuth(host string, cred CredentialParams) (string, string, error) {
	if cred.Type == CredentialTypeHuaweiCloudSWR {
		region := strings.TrimSpace(cred.Region)
		if region == "" {
			region = extractSWRRegionFromHost(host)
		}
		if err := ValidateSWRRegion(region); err != nil {
			return "", "", err
		}
		if strings.TrimSpace(cred.Username) == "" || strings.TrimSpace(cred.Secret) == "" {
			return "", "", fmt.Errorf("%w: SWR 凭证缺少 AccessKey 或 SecretKey", ErrUnauthorized)
		}
		u, p := SWRDockerLoginCredential(region, cred.Username, cred.Secret)
		return u, p, nil
	}
	// 若未显式传 Type=huaweicloud_swr 但提供了 Region + AK/SK 且目标域名为华为云 SWR，自动派生登录口令
	if cred.Type == "" && cred.Region != "" && extractSWRRegionFromHost(host) != "" && cred.Username != "" && cred.Secret != "" {
		if err := ValidateSWRRegion(cred.Region); err != nil {
			return "", "", err
		}
		u, p := SWRDockerLoginCredential(cred.Region, cred.Username, cred.Secret)
		return u, p, nil
	}
	return cred.Username, cred.Secret, nil
}

func extractSWRRegionFromHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if colon := strings.Index(h, ":"); colon >= 0 {
		h = h[:colon]
	}
	if strings.HasPrefix(h, "swr.") && strings.HasSuffix(h, ".myhuaweicloud.com") {
		region := strings.TrimSuffix(strings.TrimPrefix(h, "swr."), ".myhuaweicloud.com")
		if region != "" && !strings.Contains(region, ".") {
			return region
		}
	}
	return ""
}

func checkRegistryV2Manifest(
	ctx context.Context,
	httpClient *http.Client,
	baseURL, repo, reference, username, password string,
) (bool, string, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return false, "", errors.New("镜像 tag 或 digest 不能为空")
	}
	escapedRepo, err := escapeRepoPath(repo)
	if err != nil {
		return false, "", err
	}
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s",
		strings.TrimSuffix(baseURL, "/"), escapedRepo, escapeSegment(reference))

	doHead := func(authHeader string, useBasic bool) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, manifestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", manifestAccept)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		} else if useBasic && (username != "" || password != "") {
			req.SetBasicAuth(username, password)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w: 镜像 Manifest 预检请求失败: %w", ErrRegistryConnectionFailed, err)
		}
		return resp, nil
	}

	resp, err := doHead("", false)
	if err != nil {
		return false, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized {
		challenges := resp.Header.Values("Www-Authenticate")
		_ = resp.Body.Close()

		scheme, params := parseWWWAuthenticate(challenges)
		switch scheme {
		case "bearer":
			token, terr := exchangeBearerChallenge(ctx, httpClient, baseURL, repo, params, username, password)
			if terr != nil {
				return false, "", terr
			}
			resp, err = doHead("Bearer "+token, false)
			if err != nil {
				return false, "", err
			}
			defer func() { _ = resp.Body.Close() }()
		default:
			if username == "" && password == "" {
				return false, "", ErrUnauthorized
			}
			resp, err = doHead("", true)
			if err != nil {
				return false, "", err
			}
			defer func() { _ = resp.Body.Close() }()
		}
	}

	switch resp.StatusCode {
	case http.StatusOK:
		digest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
		if digest == "" && strings.HasPrefix(reference, "sha256:") {
			digest = reference
		}
		return true, digest, nil
	case http.StatusNotFound:
		return false, "", nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, "", ErrUnauthorized
	default:
		return false, "", fmt.Errorf("%w: registry manifest HEAD HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
}

// parseWWWAuthenticate 解析 Www-Authenticate 响应头（优先选择 Bearer，其次 Basic）
func parseWWWAuthenticate(headers []string) (string, map[string]string) {
	var fallbackScheme string
	var fallbackParams map[string]string
	for _, h := range headers {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		scheme, rest := h, ""
		if sp := strings.IndexAny(h, " \t"); sp >= 0 {
			scheme = h[:sp]
			rest = strings.TrimSpace(h[sp+1:])
		}
		lower := strings.ToLower(scheme)
		params := parseAuthParams(rest)
		if lower == "bearer" {
			return "bearer", params
		}
		if fallbackScheme == "" {
			fallbackScheme = lower
			fallbackParams = params
		}
	}
	return fallbackScheme, fallbackParams
}

func parseAuthParams(raw string) map[string]string {
	out := make(map[string]string)
	i := 0
	n := len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && raw[i] != '=' && raw[i] != ',' && raw[i] != ' ' {
			i++
		}
		key := strings.ToLower(strings.TrimSpace(raw[keyStart:i]))
		for i < n && raw[i] == ' ' {
			i++
		}
		if i >= n || raw[i] != '=' {
			for i < n && raw[i] != ',' {
				i++
			}
			continue
		}
		i++ // skip '='
		for i < n && raw[i] == ' ' {
			i++
		}
		var val strings.Builder
		if i < n && raw[i] == '"' {
			i++ // skip opening '"'
			for i < n && raw[i] != '"' {
				if raw[i] == '\\' && i+1 < n {
					i++
				}
				val.WriteByte(raw[i])
				i++
			}
			if i < n && raw[i] == '"' {
				i++ // skip closing '"'
			}
		} else {
			valStart := i
			for i < n && raw[i] != ',' && raw[i] != ' ' {
				i++
			}
			val.WriteString(raw[valStart:i])
		}
		if key != "" {
			out[key] = val.String()
		}
	}
	return out
}

func exchangeBearerChallenge(
	ctx context.Context,
	httpClient *http.Client,
	registryBaseURL, repo string,
	params map[string]string,
	username, password string,
) (string, error) {
	rawRealm := strings.TrimSpace(params["realm"])
	if rawRealm == "" {
		return "", fmt.Errorf("%w: Bearer 挑战缺少 realm", ErrUnauthorized)
	}
	realmURL, err := url.Parse(rawRealm)
	if err != nil {
		return "", fmt.Errorf("%w: Bearer realm 非法", ErrUnauthorized)
	}
	if !realmURL.IsAbs() {
		baseU, berr := url.Parse(registryBaseURL)
		if berr != nil {
			return "", fmt.Errorf("%w: registry URL 非法", ErrUnauthorized)
		}
		realmURL = baseU.ResolveReference(realmURL)
	}
	realmOrigin := fmt.Sprintf("%s://%s", realmURL.Scheme, realmURL.Host)
	if err := ValidateEndpointURL(realmOrigin); err != nil {
		return "", err
	}

	q := realmURL.Query()
	if svc := strings.TrimSpace(params["service"]); svc != "" && q.Get("service") == "" {
		q.Set("service", svc)
	}
	scope := strings.TrimSpace(params["scope"])
	if scope == "" {
		scope = fmt.Sprintf("repository:%s:pull", repo)
	}
	if q.Get("scope") == "" {
		q.Set("scope", scope)
	}
	realmURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realmURL.String(), nil)
	if err != nil {
		return "", err
	}
	if username != "" || password != "" {
		req.SetBasicAuth(username, password)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: Bearer Token 换取请求失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", ErrUnauthorized
	default:
		return "", fmt.Errorf("%w: Bearer Token 服务返回 %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}

	var payload struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", fmt.Errorf("%w: 解析 Bearer Token 响应失败", ErrRegistryConnectionFailed)
	}
	tok := strings.TrimSpace(payload.Token)
	if tok == "" {
		tok = strings.TrimSpace(payload.AccessToken)
	}
	if tok == "" {
		return "", fmt.Errorf("%w: Bearer Token 响应为空", ErrRegistryConnectionFailed)
	}
	return tok, nil
}
