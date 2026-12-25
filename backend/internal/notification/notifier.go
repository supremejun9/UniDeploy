// Package notification 提供钉钉 / 飞书 / 企业微信群机器人通知。
// 通知失败向上返回 error 由调用方决策（outbox 标记失败重试 / 直发路径仅记日志），
// 绝不阻塞部署主流程。
package notification

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// PipelineApprovalNotice 流水线审批申请通知数据：
// DAG approval 节点没有部署记录，改携带流水线/节点维度信息
type PipelineApprovalNotice struct {
	PipelineName string
	RunID        string
	NodeName     string
	ExpiresAt    string
}

// DriftBypassNotice 漂移旁路写入归因通知数据：
// 无部署记录，携带漂移应用与嫌疑写入者明细
type DriftBypassNotice struct {
	Application string
	Environment string
	PlatformApp string
	Namespace   string
	Manager     string
	Operation   string
	WriteTime   string
	Fields      []string
}

// CredentialExpiryNotice 基础设施凭证到期预警通知数据（镜像仓 / GitLab / Kubeconfig）
type CredentialExpiryNotice struct {
	ResourceType  string `json:"resource_type"`
	Name          string `json:"name"`
	ExpiresAt     string `json:"expires_at"`
	DaysRemaining int    `json:"days_remaining"`
	Expired       bool   `json:"expired"`
}

// NotificationPayload 通知统一载荷：Topic 决定消息模板，
// 其余字段按 Topic 取用（部署类主题发送前 Deployment 必须非 nil；
// pipeline 审批/漂移旁路/凭证到期主题使用各自专用字段）
type NotificationPayload struct {
	Topic            string // model.OutboxTopic* 常量
	Approvers        []string
	Deployment       *model.DeploymentRecord
	Pipeline         *PipelineApprovalNotice
	Drift            *DriftBypassNotice
	CredentialExpiry *CredentialExpiryNotice
	PostDeployWatch  *PostDeployWatchNotice
	Status           string
	Comment          string
	// ExternalURL 可选覆盖渠道默认的平台访问前缀（自动去除末尾 '/'），用于生成卡片直达深链
	ExternalURL string
}

// Notifier IM 通知接口：发送失败必须返回 error，
// 调用方（如 outbox 派发器）据此标记失败并重试，避免通知静默丢失
type Notifier interface {
	// Send 按载荷主题发送一条通知；下游网络错误/HTTP 非 200/业务拒绝均返回 error
	Send(ctx context.Context, payload NotificationPayload) error
	// SendPostDeployWatchAlert 发送发版后 5 分钟稳定观察窗异常高优先级告警（含一键回滚深链）
	SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error
}

// Config 通知配置（来自环境变量）
type Config struct {
	Provider           string // dingtalk / feishu / wecom / all / none
	DingTalkWebhookURL string
	DingTalkSecret     string
	FeishuWebhookURL   string
	FeishuSecret       string
	WecomWebhookURL    string
	ExternalURL        string
}

// NewNotifier 按配置构造通知器；未配置或 unknown 时返回 no-op
func NewNotifier(cfg Config) Notifier {
	extURL := normalizeExternalURL(cfg.ExternalURL)
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "dingtalk":
		if strings.TrimSpace(cfg.DingTalkWebhookURL) == "" {
			logger.L.Warn("NOTIFICATION_PROVIDER=dingtalk 但未配置 DINGTALK_WEBHOOK_URL，通知将不发送")
			return &NoopNotifier{}
		}
		n := NewDingTalkNotifier(cfg.DingTalkWebhookURL, cfg.DingTalkSecret)
		n.ExternalURL = extURL
		return n
	case "feishu":
		if strings.TrimSpace(cfg.FeishuWebhookURL) == "" {
			logger.L.Warn("NOTIFICATION_PROVIDER=feishu 但未配置 FEISHU_WEBHOOK_URL，通知将不发送")
			return &NoopNotifier{}
		}
		n := NewFeishuNotifier(cfg.FeishuWebhookURL, cfg.FeishuSecret)
		n.ExternalURL = extURL
		return n
	case "wecom":
		if strings.TrimSpace(cfg.WecomWebhookURL) == "" {
			logger.L.Warn("NOTIFICATION_PROVIDER=wecom 但未配置 WECOM_WEBHOOK_URL，通知将不发送")
			return &NoopNotifier{}
		}
		n := NewWecomNotifier(cfg.WecomWebhookURL)
		n.ExternalURL = extURL
		return n
	case "all", "multi":
		return Build(ChannelConfig{
			Enabled:            true,
			DingTalkWebhookURL: cfg.DingTalkWebhookURL,
			DingTalkSecret:     cfg.DingTalkSecret,
			FeishuWebhookURL:   cfg.FeishuWebhookURL,
			FeishuSecret:       cfg.FeishuSecret,
			WecomWebhookURL:    cfg.WecomWebhookURL,
			ExternalURL:        extURL,
		})
	default:
		return &NoopNotifier{}
	}
}

// MultiNotifier 多渠道并发通知器：向所有已配置渠道并发投递并汇总错误。
type MultiNotifier struct {
	notifiers []Notifier
}

// NewMultiNotifier 将多个通知器组合为并发多渠道通知器：
// 自动过滤 nil 与 *NoopNotifier；无有效渠道返回 *NoopNotifier，单渠道直接返回该渠道。
func NewMultiNotifier(notifiers ...Notifier) Notifier {
	active := make([]Notifier, 0, len(notifiers))
	for _, n := range notifiers {
		if n == nil {
			continue
		}
		if _, isNoop := n.(*NoopNotifier); isNoop {
			continue
		}
		active = append(active, n)
	}
	switch len(active) {
	case 0:
		return &NoopNotifier{}
	case 1:
		return active[0]
	default:
		return &MultiNotifier{notifiers: active}
	}
}

func (m *MultiNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	if len(m.notifiers) == 0 {
		return nil
	}
	errs := make([]error, len(m.notifiers))
	var wg sync.WaitGroup
	for i, n := range m.notifiers {
		wg.Add(1)
		go func(idx int, target Notifier) {
			defer wg.Done()
			errs[idx] = target.Send(ctx, payload)
		}(i, n)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (m *MultiNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	if len(m.notifiers) == 0 {
		return nil
	}
	errs := make([]error, len(m.notifiers))
	var wg sync.WaitGroup
	for i, n := range m.notifiers {
		wg.Add(1)
		go func(idx int, target Notifier) {
			defer wg.Done()
			errs[idx] = target.SendPostDeployWatchAlert(ctx, notice)
		}(i, n)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// NewNotifierFromSettings 从持久化系统通知配置构造通知器（启用时并发投递全部已配置渠道并注入 ExternalURL）。
func NewNotifierFromSettings(s model.NotificationSettings) Notifier {
	return Build(ChannelConfig{
		Enabled:            s.Enabled,
		DingTalkWebhookURL: s.DingTalkWebhookURL,
		DingTalkSecret:     s.DingTalkSecret,
		FeishuWebhookURL:   s.FeishuWebhookURL,
		FeishuSecret:       s.FeishuSecret,
		WecomWebhookURL:    s.WecomWebhookURL,
		ExternalURL:        s.ExternalURL,
	})
}

// NoopNotifier 空实现（未配置通知渠道时）
type NoopNotifier struct{}

func (n *NoopNotifier) Send(ctx context.Context, payload NotificationPayload) error {
	deploymentID := ""
	if payload.Deployment != nil {
		deploymentID = payload.Deployment.ID
	}
	logger.L.Info("通知未配置，跳过通知发送",
		zap.String("topic", payload.Topic),
		zap.String("deployment", deploymentID),
	)
	return nil
}

func (n *NoopNotifier) SendPostDeployWatchAlert(ctx context.Context, notice PostDeployWatchNotice) error {
	logger.L.Info("通知未配置，跳过发版观察窗告警发送",
		zap.String("deployment", notice.DeploymentID),
		zap.String("app", notice.AppName),
		zap.String("env", notice.EnvName),
	)
	return nil
}
