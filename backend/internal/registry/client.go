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

func SortByCreatedDesc(tags []TagInfo) []TagInfo {
	sort.SliceStable(tags, func(i, j int) bool {
		if tags[i].CreatedAt.Equal(tags[j].CreatedAt) {
			return tags[i].Tag > tags[j].Tag
		}
		return tags[i].CreatedAt.After(tags[j].CreatedAt)
	})
	return tags
}
