package notification

import (
	"context"
	"strings"
	"sync"

	"github.com/unideploy/unideploy/pkg/logger"
)

// ChannelConfig 渠道配置（来自系统设置或环境变量）
type ChannelConfig struct {
	Enabled            bool
	DingTalkWebhookURL string
	DingTalkSecret     string
	FeishuWebhookURL   string
	FeishuSecret       string
	WecomWebhookURL    string
	ExternalURL        string
}

// Build 按 enabled 与已配置的渠道构造具体通知器（启用时支持企微/飞书/钉钉多渠道并发投递）；无可用渠道时返回 no-op
func Build(cfg ChannelConfig) Notifier {
	if !cfg.Enabled {
		return &NoopNotifier{}
	}
	extURL := normalizeExternalURL(cfg.ExternalURL)
	var notifiers []Notifier
	if url := strings.TrimSpace(cfg.DingTalkWebhookURL); url != "" {
		n := NewDingTalkNotifier(url, cfg.DingTalkSecret)
		n.ExternalURL = extURL
		notifiers = append(notifiers, n)
	}
	if url := strings.TrimSpace(cfg.FeishuWebhookURL); url != "" {
		n := NewFeishuNotifier(url, cfg.FeishuSecret)
		n.ExternalURL = extURL
		notifiers = append(notifiers, n)
	}
	if url := strings.TrimSpace(cfg.WecomWebhookURL); url != "" {
		n := NewWecomNotifier(url)
		n.ExternalURL = extURL
		notifiers = append(notifiers, n)
	}
	return NewMultiNotifier(notifiers...)
}

// DynamicNotifier 可热更新的通知器：通知配置保存后调用 Reload 即时切换渠道，
// 持有方（部署/审批服务）无需重建。
type DynamicNotifier struct {
	mu      sync.RWMutex
	current Notifier
}

func NewDynamicNotifier(initial Notifier) *DynamicNotifier {
	if initial == nil {
		initial = &NoopNotifier{}
	}
	return &DynamicNotifier{current: initial}
}

// Reload 切换底层通知器
func (d *DynamicNotifier) Reload(next Notifier) {
	if next == nil {
		next = &NoopNotifier{}
	}
	d.mu.Lock()
	d.current = next
	d.mu.Unlock()
	logger.L.Info("通知渠道已热更新")
}

// Current 当前生效的渠道
func (d *DynamicNotifier) Current() Notifier {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.current
}

func (d *DynamicNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	d.mu.RLock()
	current := d.current
	d.mu.RUnlock()
	return current.Send(ctx, payload)
}

func (d *DynamicNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	d.mu.RLock()
	current := d.current
	d.mu.RUnlock()
	return current.SendPostDeployWatchAlert(ctx, notice)
}
