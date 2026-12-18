package executors

import (
	"context"
	"fmt"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// notifyMessageMaxLen 插值后消息长度上限：上游产出（如日志摘要）过大时截断，防打爆 Webhook
const notifyMessageMaxLen = 4000

// NotifyExecutor 消息通知节点：进程内直发群机器人文本消息（企微/钉钉/飞书），
// 不拉 K8s Job；config: webhook_url（必填）、message（必填，支持 ${VAR} 插值）、
// format（wecom/dingtalk/feishu，默认 wecom）
type NotifyExecutor struct{}

var _ pipeline.TaskExecutor = (*NotifyExecutor)(nil)

func NewNotifyExecutor() *NotifyExecutor { return &NotifyExecutor{} }

func (e *NotifyExecutor) Type() string { return model.NodeTypeNotify }

func (e *NotifyExecutor) Execute(ctx context.Context, tc *pipeline.TaskContext) error {
	webhookURL, err := requireConfig(tc.Node.Config, "webhook_url")
	if err != nil {
		return err
	}
	message, err := requireConfig(tc.Node.Config, "message")
	if err != nil {
		return err
	}
	format := configStr(tc.Node.Config, "format")
	if format == "" {
		format = notification.WebhookFormatWecom
	}
	if !notification.IsValidWebhookFormat(format) {
		return fmt.Errorf("不支持的通知格式 %q（wecom/dingtalk/feishu）", format)
	}
	expanded, err := ExpandVars(message, tc.Variables)
	if err != nil {
		return fmt.Errorf("通知消息变量解析失败: %w", err)
	}
	message = expanded
	runes := []rune(message)
	if len(runes) > notifyMessageMaxLen {
		message = string(runes[:notifyMessageMaxLen])
		runes = runes[:notifyMessageMaxLen]
		tc.WriteLog(fmt.Sprintf("消息超过 %d 字符上限，已截断", notifyMessageMaxLen))
	}
	tc.WriteLog(fmt.Sprintf("推送消息（format=%s，%d 字符）", format, len(runes)))
	if err := notification.SendWebhookText(ctx, format, webhookURL, message); err != nil {
		return fmt.Errorf("消息推送失败: %w", err)
	}
	tc.WriteLog("消息已推送")
	return nil
}
