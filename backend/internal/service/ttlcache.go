package service

import (
	"reflect"
	"sync"
	"time"
)

// simpleTTLCache 进程级 TTL 缓存（批次4 复核收敛：三份简单缓存统一实现）。
// ttl 到期回源由调用方负责（get miss 时回源后 put）；超过 maxEntries 整体清空；
// put 拒绝 nil 指针值（防缓存穿透），get 的 nil 接收者安全语义与既有各份一致
// （测试手工构造 Service 未装配缓存时静默 miss）。
type simpleTTLCache[V any] struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	entries map[string]ttlEntry[V]
}

type ttlEntry[V any] struct {
	value     V
	expiresAt time.Time
}

func newSimpleTTLCache[V any](ttl time.Duration, maxEntries int) *simpleTTLCache[V] {
	return &simpleTTLCache[V]{ttl: ttl, max: maxEntries, entries: map[string]ttlEntry[V]{}}
}

func (c *simpleTTLCache[V]) get(key string) (V, bool) {
	var zero V
	// nil 安全：测试等场景手工构造 Service 未装配缓存时静默 miss
	if c == nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expiresAt) {
		return zero, false
	}
	return e.value, true
}

func (c *simpleTTLCache[V]) put(key string, v V) {
	if c == nil {
		return
	}
	// nil 指针拒绝（防缓存穿透）：nil 被缓存后每次 get 都命中空值，调用方永不回源；
	// 非指针类型无此问题，跳过检查
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// 键空间量级极小（环境 ID / 应用×仓库×limit）；超限整体清空防膨胀
	if len(c.entries) >= c.max {
		c.entries = map[string]ttlEntry[V]{}
	}
	c.entries[key] = ttlEntry[V]{value: v, expiresAt: time.Now().Add(c.ttl)}
}

func (c *simpleTTLCache[V]) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]ttlEntry[V]{}
}
