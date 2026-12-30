package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/pkg/safego"
)

const (
	dockerHubRegistryURL = "https://registry-1.docker.io"
	dockerHubAuthURL     = "https://auth.docker.io/token"
	dockerHubService     = "registry.docker.io"
	fetchConcurrency     = 8
)

type DockerHubClient struct {
	username    string
	token       string
	registryURL string
	authURL     string
	http        *http.Client
}

func NewDockerHubClient(username string, token string) *DockerHubClient {
	c := &DockerHubClient{
		username: username,
		token:    token,
		http:     newRegistryHTTPClient(15 * time.Second),
	}
	return c.withEndpoints(dockerHubRegistryURL, dockerHubAuthURL)
}

func (c *DockerHubClient) withEndpoints(registryURL string, authURL string) *DockerHubClient {
	c.registryURL = strings.TrimSuffix(registryURL, "/")
	c.authURL = authURL
	return c
}

func (c *DockerHubClient) do(ctx context.Context, method string, url string, bearer string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return c.http.Do(req)
}

func (c *DockerHubClient) fetchToken(ctx context.Context, repo string) (string, error) {
	escapedRepo, err := escapeRepoPath(repo)
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s?service=%s&scope=repository:%s:pull", c.authURL, dockerHubService, escapedRepo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	if c.username != "" {
		req.SetBasicAuth(c.username, c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker hub 认证服务调用失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("docker hub 认证服务 HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("解析 docker hub token 失败: %w", err)
	}
	return payload.Token, nil
}

var manifestAccept = strings.Join([]string{
	"application/vnd.docker.distribution.manifest.v2+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.oci.image.index.v1+json",
}, ", ")

type manifestResponse struct {
	Config struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"config"`
	Layers []struct {
		Size int64 `json:"size"`
	} `json:"layers"`
	Manifests []struct {
		Digest string `json:"digest"`
	} `json:"manifests"`
}

// fetchTagDetail 拉取单 Tag 的 manifest/blob 详情；
// repo 参数必须已经过 escapeRepoPath 转义（由 ListTags 统一处理）
func (c *DockerHubClient) fetchTagDetail(ctx context.Context, repo string, tag string, token string) (TagInfo, bool) {
	manifestURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.registryURL, repo, url.PathEscape(tag))
	resp, err := c.do(ctx, http.MethodGet, manifestURL, token, manifestAccept)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return TagInfo{Tag: tag}, false
	}
	contentDigest := strings.TrimSpace(resp.Header.Get("Docker-Content-Digest"))
	var manifest manifestResponse
	err = json.NewDecoder(resp.Body).Decode(&manifest)
	_ = resp.Body.Close()
	if err != nil {
		return TagInfo{Tag: tag}, false
	}
	if manifest.Config.Digest == "" && len(manifest.Manifests) > 0 {
		subURL := fmt.Sprintf("%s/v2/%s/manifests/%s", c.registryURL, repo, url.PathEscape(manifest.Manifests[0].Digest))
		sub, err := c.do(ctx, http.MethodGet, subURL, token, manifestAccept)
		if err != nil || sub.StatusCode != http.StatusOK {
			if sub != nil {
				_ = sub.Body.Close()
			}
			return TagInfo{Tag: tag}, false
		}
		if contentDigest == "" {
			contentDigest = strings.TrimSpace(sub.Header.Get("Docker-Content-Digest"))
		}
		manifest = manifestResponse{}
		err = json.NewDecoder(sub.Body).Decode(&manifest)
		_ = sub.Body.Close()
		if err != nil {
			return TagInfo{Tag: tag}, false
		}
	}
	if contentDigest == "" {
		contentDigest = strings.TrimSpace(manifest.Config.Digest)
	}
	info := TagInfo{Tag: tag, CreatedAt: time.Time{}, Digest: contentDigest}
	info.Size = manifest.Config.Size
	for _, layer := range manifest.Layers {
		info.Size += layer.Size
	}
	if manifest.Config.Digest == "" {
		return info, true
	}
	blobURL := fmt.Sprintf("%s/v2/%s/blobs/%s", c.registryURL, repo, url.PathEscape(manifest.Config.Digest))
	blob, err := c.do(ctx, http.MethodGet, blobURL, token, "")
	if err != nil || blob.StatusCode != http.StatusOK {
		if blob != nil {
			_ = blob.Body.Close()
		}
		return info, true
	}
	var config struct {
		Created time.Time `json:"created"`
	}
	if err := json.NewDecoder(blob.Body).Decode(&config); err == nil {
		info.CreatedAt = config.Created
	}
	_ = blob.Body.Close()
	return info, true
}

// CheckManifest 通过 Docker Registry V2 HEAD Manifest 校验 Docker Hub 镜像存在性并返回 sha256 Digest
func (c *DockerHubClient) CheckManifest(ctx context.Context, repo, reference string) (bool, string, error) {
	return checkRegistryV2Manifest(ctx, c.http, c.registryURL, repo, reference, c.username, c.token)
}

// TagExists 实现 TagExistenceChecker 接口
func (c *DockerHubClient) TagExists(ctx context.Context, repo, tag string) (bool, error) {
	exists, _, err := c.CheckManifest(ctx, repo, tag)
	return exists, err
}

// Ping 验证 Docker Hub 凭证：匿名拉取也放行，携带无效凭证时认证服务返回 401
func (c *DockerHubClient) Ping(ctx context.Context) error {
	if _, err := c.fetchToken(ctx, "library/rate-limit"); err != nil {
		return err
	}
	return nil
}

func (c *DockerHubClient) ListTags(ctx context.Context, repo string, limit int) ([]TagInfo, error) {
	if limit <= 0 {
		limit = DefaultTagLimit
	}
	escapedRepo, err := escapeRepoPath(repo)
	if err != nil {
		return nil, err
	}
	token, err := c.fetchToken(ctx, repo)
	if err != nil {
		return nil, err
	}
	tagsURL := fmt.Sprintf("%s/v2/%s/tags/list?n=100", c.registryURL, escapedRepo)
	resp, err := c.do(ctx, http.MethodGet, tagsURL, token, "")
	if err != nil {
		return nil, fmt.Errorf("%w: docker hub api 调用失败: %w", ErrRegistryConnectionFailed, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, ErrUnauthorized
	case http.StatusNotFound:
		return nil, ErrRepositoryNotFound
	default:
		// 不回读响应体：下游错误详情不进入对外错误文案
		return nil, fmt.Errorf("%w: docker hub api HTTP %d", ErrRegistryConnectionFailed, resp.StatusCode)
	}
	var tagsPayload struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &tagsPayload); err != nil {
		return nil, fmt.Errorf("解析 docker hub tags 失败: %w", err)
	}
	names := tagsPayload.Tags
	if len(names) > limit {
		names = names[:limit]
	}

	sem := make(chan struct{}, fetchConcurrency)
	var wg sync.WaitGroup
	results := make([]TagInfo, len(names))
	for i, name := range names {
		wg.Add(1)
		safego.Go("dockerhub.tagDetail", func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			detail, ok := c.fetchTagDetail(ctx, escapedRepo, name, token)
			if !ok {
				results[i] = TagInfo{Tag: name}
				return
			}
			results[i] = detail
		})
	}
	wg.Wait()
	return SortByCreatedDesc(results), nil
}
