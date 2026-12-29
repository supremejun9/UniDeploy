package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"
)

// ClientsetCache 按 env.ID 缓存 K8s clientset，避免每次操作重建连接。
// 失效机制：kubeconfig 内容（SHA256）变化或超过 TTL 时重建。
type ClientsetCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]*clientsetEntry
}

type clientsetEntry struct {
	clientset  kubernetes.Interface
	configHash [sha256.Size]byte
	createdAt  time.Time
}

const defaultClientsetTTL = 10 * time.Minute

func NewClientsetCache() *ClientsetCache {
	return &ClientsetCache{
		ttl:     defaultClientsetTTL,
		entries: map[string]*clientsetEntry{},
	}
}

// sharedClientsets 包级共享缓存：包内函数仅有 kubeconfig 可作标识，按其 SHA256 hex 作 key。
var sharedClientsets = NewClientsetCache()

// ClientsetForKubeconfig 返回 kubeconfig 对应的包级共享缓存 clientset（10 分钟 TTL，避免逐次重建 RESTConfig/TLS）。
func ClientsetForKubeconfig(kubeconfig []byte) (kubernetes.Interface, error) {
	return sharedClientsets.GetByKubeconfig(kubeconfig)
}

// newClientset 返回 kubeconfig 对应的共享 clientset（10 分钟 TTL，kubeconfig 变更自动重建）。
func newClientset(kubeconfig []byte) (kubernetes.Interface, error) {
	return sharedClientsets.GetByKubeconfig(kubeconfig)
}

// GetByKubeconfig 按 kubeconfig SHA256 摘要作为 key 查询或构建缓存 clientset。
func (c *ClientsetCache) GetByKubeconfig(kubeconfig []byte) (kubernetes.Interface, error) {
	sum := sha256.Sum256(kubeconfig)
	return c.Get(hex.EncodeToString(sum[:]), kubeconfig)
}

// Get 返回 envID 对应的 clientset；kubeconfig 变更或缓存过期时重建。
func (c *ClientsetCache) Get(envID string, kubeconfig []byte) (kubernetes.Interface, error) {
	hash := sha256.Sum256(kubeconfig)
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[envID]; ok &&
		entry.configHash == hash &&
		time.Since(entry.createdAt) < c.ttl {
		return entry.clientset, nil
	}
	// 未命中（TTL 过期或 kubeconfig 变更）时顺带回收全部过期条目：
	// 凭证轮换后旧 clientset（含连接池）不滞留内存
	now := time.Now()
	for id, e := range c.entries {
		if id != envID && now.Sub(e.createdAt) >= c.ttl {
			delete(c.entries, id)
		}
	}
	config, err := RESTConfigFromCleanKubeconfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	config.Timeout = 15 * time.Second
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	c.entries[envID] = &clientsetEntry{
		clientset:  clientset,
		configHash: hash,
		createdAt:  time.Now(),
	}
	return clientset, nil
}
