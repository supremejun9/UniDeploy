package webhook

import (
	"net/http"
	"sync"
	"time"
)

// delivery 头集合：GitHub / GitLab 投递方自带全局唯一投递 ID；
// ArgoCD Webhook 会原样转发上游头；X-UniDeploy-Delivery 供自研回调方（Jenkins
// 通知模板、通用 CI 回调）显式携带
var deliveryHeaders = []string{
	"X-Github-Delivery",
	"X-Gitlab-Event-UUID",
	"X-Unideploy-Delivery",
}

// DeliveryID 提取投递唯一 ID；无投递头返回空串（调用方跳过重放防护）
func DeliveryID(h http.Header) string {
	for _, name := range deliveryHeaders {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	return ""
}

// ReplayGuard 投递一次性消费判定：同一条投递（唯一投递 ID）在 TTL 窗口内
// 只处理一次，第二次消费即判定为重放/重复投递并拒绝。
//
// 防线语义：攻击者抓包重放整段请求时携带相同投递 ID，重放请求在 TTL 窗口内
// 必命中 seen；新鲜伪造请求需伪造新 ID，则退化为普通签名/令牌对抗。
//
// 内存 TTL 实现（单实例完整生效）：多副本下各副本独立去重属可接受降级——
// 跨副本重复投递的下游处理本身幂等（只推进在途记录），去重主要拦截的是
// 同副本高频重放与投递方重试风暴。
type ReplayGuard struct {
	mu      sync.Mutex
	seen    map[string]time.Time
	ttl     time.Duration
	maxKeys int
}

// DefaultReplayTTL 重放拦截窗口：覆盖 GitHub/GitLab 的重投递与常见重试窗口
const DefaultReplayTTL = 24 * time.Hour

// replayGuardMaxKeys 内存上限：超限触发一轮过期清扫（正常量级远达不到）
const replayGuardMaxKeys = 1 << 20

func NewReplayGuard(ttl time.Duration) *ReplayGuard {
	if ttl <= 0 {
		ttl = DefaultReplayTTL
	}
	return &ReplayGuard{
		seen:    make(map[string]time.Time),
		ttl:     ttl,
		maxKeys: replayGuardMaxKeys,
	}
}

// Seen 报告 key 是否在 TTL 窗口内已出现过：首次出现登记并返回 false，
// 窗口内再次出现返回 true。key 为空（无投递头）恒返回 false
func (g *ReplayGuard) Seen(key string) bool {
	if key == "" {
		return false
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if first, ok := g.seen[key]; ok && now.Sub(first) < g.ttl {
		return true
	}
	if len(g.seen) >= g.maxKeys {
		g.sweepLocked(now)
	}
	g.seen[key] = now
	return false
}

func (g *ReplayGuard) sweepLocked(now time.Time) {
	for k, at := range g.seen {
		if now.Sub(at) >= g.ttl {
			delete(g.seen, k)
		}
	}
}
