package registry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

type TagInfo struct {
	Tag       string    `json:"tag"`
	CreatedAt time.Time `json:"created_at"`
	Size      int64     `json:"size"`
}

type Client interface {
	ListTags(ctx context.Context, repo string, limit int) ([]TagInfo, error)
}

var (
	ErrUnauthorized       = errors.New("registry authentication failed")
	ErrRepositoryNotFound = errors.New("repository not found")
)

const DefaultTagLimit = 50

type Manager struct {
	HarborUsername    string
	HarborPassword    string
	DockerHubUsername string
	DockerHubToken    string

	mu        sync.Mutex
	swrConfig *SWRConfig
}

func NewManager(harborUsername, harborPassword, dockerHubUsername, dockerHubToken string) *Manager {
	return &Manager{
		HarborUsername:    harborUsername,
		HarborPassword:    harborPassword,
		DockerHubUsername: dockerHubUsername,
		DockerHubToken:    dockerHubToken,
	}
}

// UpdateSWRConfig 热更新华为云 SWR 配置（系统设置保存后调用）
func (m *Manager) UpdateSWRConfig(cfg SWRConfig) {
	m.mu.Lock()
	m.swrConfig = &cfg
	m.mu.Unlock()
}

func (m *Manager) swr() *SWRConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.swrConfig
}

func (m *Manager) ClientFor(registryType string, registryURL string) (Client, string, error) {
	base, prefix := SplitBaseAndPrefix(registryURL)
	switch registryType {
	case "harbor":
		if base == "" {
			return nil, "", errors.New("harbor 类型必须配置 registry_url")
		}
		// SSRF 防线：release 模式拒绝内网/回环端点
		if err := ValidateEndpointURL(base); err != nil {
			return nil, "", err
		}
		return NewHarborClient(base, m.HarborUsername, m.HarborPassword), prefix, nil
	case "dockerhub":
		return NewDockerHubClient(m.DockerHubUsername, m.DockerHubToken), prefix, nil
	case "huaweicloud_swr":
		cfg := m.swr()
		if cfg == nil {
			return nil, "", errors.New("华为云 SWR 未配置，请先在系统设置中填写区域/AK/SK/项目 ID")
		}
		if err := ValidateSWRRegion(cfg.Region); err != nil {
			return nil, "", err
		}
		return NewSWRClient(*cfg), prefix, nil
	default:
		return nil, "", fmt.Errorf("不支持的镜像仓库类型: %s", registryType)
	}
}

func SplitBaseAndPrefix(rawURL string) (base string, prefix string) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed, ""
	}
	base = strings.TrimSuffix(fmt.Sprintf("%s://%s", u.Scheme, u.Host), "://")
	prefix = strings.Trim(u.Path, "/")
	if prefix == "." || prefix == "/" {
		prefix = ""
	}
	return base, prefix
}

func JoinRepo(prefix string, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "/" + name
}

// escapeSegment 单段转义：PathEscape 基础上强制转义 &
// （& 在路径段合法，但被拼入 query 值时会截断参数）
func escapeSegment(v string) string {
	return strings.ReplaceAll(url.PathEscape(v), "&", "%26")
}

// escapeRepoPath 仓库名按 / 拆段逐一 url.PathEscape 后回拼：
// 阻断 repo 名中 ?、#、%2F 等字符改写请求路径/查询（对齐 harbor.go 的分段转义做法）；
// "." 与 ".." 纯点段 PathEscape 无法中性化，直接拒绝（放行会被服务端路径规范化穿越）
func escapeRepoPath(repo string) (string, error) {
	parts := strings.Split(repo, "/")
	for _, p := range parts {
		if p == "." || p == ".." {
			return "", fmt.Errorf("仓库名含非法路径段: %q", p)
		}
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = escapeSegment(p)
	}
	return strings.Join(out, "/"), nil
}

func SortByCreatedDesc(tags []TagInfo) []TagInfo {
	sort.SliceStable(tags, func(i, j int) bool {
		if tags[i].CreatedAt.Equal(tags[j].CreatedAt) {
			return tags[i].Tag > tags[j].Tag
		}
		return tags[i].CreatedAt.After(tags[j].CreatedAt)
	})
	return tags
}
