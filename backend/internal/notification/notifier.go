// Package notification 提供钉钉 / 飞书 / 企业微信群机器人通知。
// 通知失败向上返回 error 由调用方决策（outbox 标记失败重试 / 直发路径仅记日志），
// 绝不阻塞部署主流程。
package notification

import (
	"context"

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

// NotificationPayload 通知统一载荷：Topic 决定消息模板，
// 其余字段按 Topic 取用（部署类主题发送前 Deployment 必须非 nil；
// pipeline 审批主题发送前 Pipeline 必须非 nil，两者互斥）
type NotificationPayload struct {
	Topic      string // model.OutboxTopic* 常量
	Approvers  []string
	Deployment *model.DeploymentRecord
	Pipeline   *PipelineApprovalNotice
	Drift      *DriftBypassNotice
	Status     string
	Comment    string
}

// Notifier IM 通知接口：发送失败必须返回 error，
// 调用方（如 outbox 派发器）据此标记失败并重试，避免通知静默丢失
type Notifier interface {
	// Send 按载荷主题发送一条通知；下游网络错误/HTTP 非 200/业务拒绝均返回 error
	Send(ctx context.Context, payload NotificationPayload) error
}

// Config 通知配置（来自环境变量）
type Config struct {
	Provider           string // dingtalk / feishu / none
	DingTalkWebhookURL string
	DingTalkSecret     string
	FeishuWebhookURL   string
	FeishuSecret       string
}

// NewNotifier 按配置构造通知器；未配置或 unknown 时返回 no-op
func NewNotifier(cfg Config) Notifier {
	switch cfg.Provider {
	case "dingtalk":
		if cfg.DingTalkWebhookURL == "" {
			logger.L.Warn("NOTIFICATION_PROVIDER=dingtalk 但未配置 DINGTALK_WEBHOOK_URL，通知将不发送")
			return &NoopNotifier{}
		}
		return NewDingTalkNotifier(cfg.DingTalkWebhookURL, cfg.DingTalkSecret)
	case "feishu":
		if cfg.FeishuWebhookURL == "" {
			logger.L.Warn("NOTIFICATION_PROVIDER=feishu 但未配置 FEISHU_WEBHOOK_URL，通知将不发送")
			return &NoopNotifier{}
		}
		return NewFeishuNotifier(cfg.FeishuWebhookURL, cfg.FeishuSecret)
	default:
		return &NoopNotifier{}
	}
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
