package executors

import (
	"context"
	"fmt"
	"regexp"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// notifyMessageMaxLen 插值后消息长度上限：上游产出（如日志摘要）过大时截断，防打爆 Webhook
const notifyMessageMaxLen = 4000

// varPattern ${VAR} 占位符（变量名字母/数字/下划线）；未定义的占位保持原样
var varPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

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
	message = interpolateVars(message, tc.Variables)
	if len(message) > notifyMessageMaxLen {
		message = message[:notifyMessageMaxLen]
		tc.WriteLog(fmt.Sprintf("消息超过 %d 字符上限，已截断", notifyMessageMaxLen))
	}
	tc.WriteLog(fmt.Sprintf("推送消息（format=%s，%d 字符）", format, len(message)))
	if err := notification.SendWebhookText(ctx, format, webhookURL, message); err != nil {
		return fmt.Errorf("消息推送失败: %w", err)
	}
	tc.WriteLog("消息已推送")
	return nil
}

// interpolateVars 将 message 中的 ${VAR} 替换为 Variables 对应值；未定义保持原样
func interpolateVars(message string, vars map[string]string) string {
	return varPattern.ReplaceAllStringFunc(message, func(m string) string {
		name := m[2 : len(m)-1]
		if v, ok := vars[name]; ok {
			return v
		}
		return m
	})
}
