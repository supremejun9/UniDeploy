package eventbus

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
)

// 出站 Webhook 投递参数（任务包 09 R27）
const (
	webhookTimeout  = 5 * time.Second
	signatureHeader = "X-UniDeploy-Signature"
)

// WebhookSubscriber 出站 Webhook 订阅者：把事件 POST 给配置的 URL 列表，
// 请求体带 HMAC-SHA256 签名头，超时 5s；任一 URL 失败即返回 error，
// 由分发循环按退避重试（未启用的 URL 跳过，不阻塞事件分发）。
// 配置结构见 model.WebhookSettings（system_settings key=platform_webhooks）
type WebhookSubscriber struct {
	settings *repository.SystemSettingRepository
	client   *http.Client
	// now 签名时间戳来源（测试可注入）
	now func() time.Time
}

func NewWebhookSubscriber(settings *repository.SystemSettingRepository) *WebhookSubscriber {
	return &WebhookSubscriber{
		settings: settings,
		client:   netguard.NewClient(webhookTimeout),
		now:      time.Now,
	}
}

func (s *WebhookSubscriber) Name() string { return "webhook" }

// OnEvent 读取最新配置并投递：每次投递前读库，配置变更即时生效（无需热更新钩子）
func (s *WebhookSubscriber) OnEvent(ctx context.Context, evt Event) error {
	cfg, err := s.loadSettings(ctx)
	if err != nil {
		return fmt.Errorf("读取 Webhook 配置失败: %w", err)
	}
	if cfg == nil || !cfg.Enabled || len(cfg.URLs) == 0 {
		return nil
	}
	secret, err := crypto.DecryptIfEncrypted(cfg.Secret)
	if err != nil {
		return fmt.Errorf("解密 Webhook 密钥失败: %w", err)
	}
	body, err := json.Marshal(webhookBody{
		ID:            evt.ID,
		Topic:         evt.Topic,
		AggregateType: evt.AggregateType,
		AggregateID:   evt.AggregateID,
		Payload:       evt.Payload,
		Timestamp:     s.now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fmt.Errorf("编码 Webhook 请求体失败: %w", err)
	}
	var firstErr error
	for _, rawURL := range cfg.URLs {
		if err := s.post(ctx, rawURL, secret, body); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type webhookBody struct {
	ID            string          `json:"id"`
	Topic         string          `json:"topic"`
	AggregateType string          `json:"aggregate_type"`
	AggregateID   string          `json:"aggregate_id"`
	Payload       model.JSONValue `json:"payload"`
	Timestamp     string          `json:"timestamp"`
}

func (s *WebhookSubscriber) post(ctx context.Context, rawURL string, secret string, body []byte) error {
	// SSRF 防护：投递前复查目标（入口校验之外兜底存量配置），拨号层由 netguard 客户端再复查
	if err := netguard.ValidateURL(rawURL); err != nil {
		return fmt.Errorf("Webhook 投递目标被拒绝: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造 Webhook 请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(signatureHeader, signPayload(secret, body))
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("Webhook 投递失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("Webhook 投递收到非 2xx 响应: %d", resp.StatusCode)
	}
	return nil
}

// signPayload HMAC-SHA256 签名：hex(hmac_sha256(secret, body))，
// 接收方以同一密钥对原始 body 重算比对即可校验来源
func signPayload(secret string, body []byte) string {
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// loadSettings 读取并解析 Webhook 配置；库中无配置返回 nil（订阅者空转）
func (s *WebhookSubscriber) loadSettings(ctx context.Context) (*model.WebhookSettings, error) {
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyPlatformWebhooks)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return nil, nil
	}
	var cfg model.WebhookSettings
	if err := setting.Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}
