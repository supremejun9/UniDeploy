package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/pkg/rt"
	"golang.org/x/sync/singleflight"
)

const (
	// argoStatusCacheStaleTTL 回源失败时旧快照的保留期：
	// ArgoCD 抖动窗口内详情页继续展示上次成功状态而非报错
	argoStatusCacheStaleTTL = 30 * time.Second
	// argoStatusCacheMaxKeys 限制目标快照的缓存总数。
	argoStatusCacheMaxKeys = 512
)

// argoStatusSnapshot 部署状态外部双调（GetApplicationStatus + GetResourceTree）的合并快照。
// 资源树随快照一并缓存：40901 工作负载 diff 确认流程依赖它，不拆接口
type argoStatusSnapshot struct {
	live      *ArgoCDLiveStatus
	resources []argocd.ResourceNode
}

// argoStatusCache 部署状态页 ArgoCD 短 TTL 缓存：详情页高频刷新不再每次
// 实时双调 ArgoCD；过期回源经 singleflight 合并，避免并发刷新打穿；
// 回源失败时在 stale 保留期内退回旧快照
type argoStatusCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	staleTTL time.Duration
	entries  map[string]argoStatusEntry
	sf       singleflight.Group
}

type argoStatusEntry struct {
	snapshot *argoStatusSnapshot
	expires  time.Time // 新鲜期截止：now+ttl
	staleAt  time.Time // 旧值保留期截止：now+ttl+staleTTL
}

func newArgoStatusCache(ttl time.Duration) *argoStatusCache {
	return &argoStatusCache{
		ttl:      ttl,
		staleTTL: argoStatusCacheStaleTTL,
		entries:  map[string]argoStatusEntry{},
	}
}

// invalidateAppEnv 清理指定应用×环境的部署状态缓存（Webhook 到达或部署收敛终态时立即生效）
func (c *argoStatusCache) invalidateAppEnv(appID, envID string) {
	if c == nil || appID == "" || envID == "" {
		return
	}
	prefix := fmt.Sprintf("%q|%q|", appID, envID)
	c.mu.Lock()
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

// InvalidateAppEnvStatus 主动清理指定应用×环境的 ArgoCD 状态快照缓存（供接管同步/回填等外部写链路联动）。
func (s *DeploymentService) InvalidateAppEnvStatus(appID, envID string) {
	if s == nil || s.statusCache == nil {
		return
	}
	s.statusCache.invalidateAppEnv(appID, envID)
}

// 只有暂时不可达可复用旧值；对象失配、不可见和权限错误必须清除旧值。
func (c *argoStatusCache) get(key string, fetch func() (*argoStatusSnapshot, error)) (*argoStatusSnapshot, error) {
	if c == nil {
		return fetch()
	}
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.snapshot, nil
	}

	v, err, _ := c.sf.Do(key, func() (any, error) {
		c.mu.Lock()
		cached, exists := c.entries[key]
		c.mu.Unlock()
		if exists && time.Now().Before(cached.expires) {
			return cached.snapshot, nil
		}
		snap, ferr := fetch()
		if ferr != nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			var retryable *rt.RetryableError
			if !errors.As(ferr, &retryable) && !errors.Is(ferr, context.DeadlineExceeded) {
				delete(c.entries, key)
			} else if exists && time.Now().Before(cached.staleAt) {
				return cached.snapshot, nil
			}
			return nil, ferr
		}
		// 防御 (nil,nil)：通用 fetch 契约下缓存 nil 快照等于投毒，拒绝写入并透传错误
		if snap == nil {
			return nil, errors.New("argo status fetch returned nil")
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.entries) >= argoStatusCacheMaxKeys {
			c.entries = map[string]argoStatusEntry{}
		}
		now := time.Now()
		c.entries[key] = argoStatusEntry{
			snapshot: snap,
			expires:  now.Add(c.ttl),
			staleAt:  now.Add(c.ttl + c.staleTTL),
		}
		return snap, nil
	})
	if err == nil {
		// singleflight.Do 返回 any，comma-ok 断言防 panic（正常路径必命中）
		if snap, isSnap := v.(*argoStatusSnapshot); isSnap && snap != nil {
			return snap, nil
		}
		return nil, errors.New("argoStatusCache: unexpected snapshot type")
	}

	return nil, err
}
