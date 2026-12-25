package notification

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/unideploy/unideploy/internal/model"
)

// ChannelTestResult 单个通知渠道连通性测试回执
type ChannelTestResult struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

func normalizeExternalURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func effectiveExternalURL(notifierURL, payloadURL string) string {
	if trimmed := normalizeExternalURL(payloadURL); trimmed != "" {
		return trimmed
	}
	return normalizeExternalURL(notifierURL)
}

// resolveDeepLink 按通知主题生成平台直达深链及按钮/链接文案。
// baseURL 为空时返回 ("", "")。
func resolveDeepLink(baseURL string, payload NotificationPayload) (label string, link string) {
	base := normalizeExternalURL(baseURL)
	if base == "" {
		return "", ""
	}
	switch payload.Topic {
	case model.OutboxTopicApprovalRequest:
		if payload.Deployment != nil && strings.TrimSpace(payload.Deployment.ID) != "" {
			return "前往审批处理", base + "/approvals?deployment_id=" + url.QueryEscape(strings.TrimSpace(payload.Deployment.ID))
		}
		return "前往审批处理", base + "/approvals"
	case model.OutboxTopicDeploymentStatus, model.OutboxTopicApprovalResult:
		if payload.Deployment != nil && strings.TrimSpace(payload.Deployment.ID) != "" {
			return "查看部署详情", base + "/deployments/" + url.PathEscape(strings.TrimSpace(payload.Deployment.ID))
		}
		return "查看部署列表", base + "/deployments"
	case model.OutboxTopicPipelineApprovalRequest:
		if payload.Pipeline != nil && strings.TrimSpace(payload.Pipeline.RunID) != "" {
			return "前往流水线审批", base + "/pipelines/runs/" + url.PathEscape(strings.TrimSpace(payload.Pipeline.RunID))
		}
		return "查看流水线", base + "/pipelines"
	case model.OutboxTopicDriftBypass:
		return "查看 GitOps 漂移", base + "/dashboard?tab=drift"
	case model.OutboxTopicCredentialExpiry:
		return "前往系统设置更新凭证", base + "/settings"
	default:
		// 兼容未设置 Topic 但携带专用结构体的直发场景
		switch {
		case payload.Pipeline != nil && strings.TrimSpace(payload.Pipeline.RunID) != "":
			return "前往流水线审批", base + "/pipelines/runs/" + url.PathEscape(strings.TrimSpace(payload.Pipeline.RunID))
		case payload.Drift != nil:
			return "查看 GitOps 漂移", base + "/dashboard?tab=drift"
		case payload.CredentialExpiry != nil:
			return "前往系统设置更新凭证", base + "/settings"
		default:
			return "", ""
		}
	}
}

func appendMarkdownDeepLink(content, baseURL string, payload NotificationPayload) string {
	label, link := resolveDeepLink(baseURL, payload)
	if link == "" {
		return content
	}
	return content + fmt.Sprintf("\n\n[%s](%s)", label, link)
}

// SendTestNotification 向指定通知渠道（all / wecom / feishu / dingtalk）发送连通性测试消息，
// 返回逐渠道发送回执（并发投递，结果按固定顺序返回）。
func SendTestNotification(ctx context.Context, settings model.NotificationSettings, channel string) []ChannelTestResult {
	if ctx == nil {
		ctx = context.Background()
	}
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		ch = "all"
	}

	type testTarget struct {
		name string
		send func(context.Context) error
	}

	extURL := normalizeExternalURL(settings.ExternalURL)

	makeWecom := func(webhookURL string) testTarget {
		return testTarget{
			name: WebhookFormatWecom,
			send: func(ctx context.Context) error {
				n := NewWecomNotifier(webhookURL)
				n.ExternalURL = extURL
				content := "## 【连通性测试】UniDeploy 通知渠道配置正常\n>这是一条来自 UniDeploy 平台的连通性测试消息，收到即表示当前企业微信群机器人配置生效。"
				if extURL != "" {
					content += fmt.Sprintf("\n\n[打开 UniDeploy 平台](%s)", extURL)
				}
				return n.send(ctx, content, nil)
			},
		}
	}
	makeFeishu := func(webhookURL, secret string) testTarget {
		return testTarget{
			name: WebhookFormatFeishu,
			send: func(ctx context.Context) error {
				n := NewFeishuNotifier(webhookURL, secret)
				n.ExternalURL = extURL
				card := feishuCard(
					"【连通性测试】UniDeploy 通知渠道配置正常",
					"blue",
					[]string{
						"这是一条来自 UniDeploy 平台的连通性测试消息，收到即表示当前飞书群机器人配置生效。",
					},
				)
				if extURL != "" {
					card = appendFeishuCardLink(card, "打开 UniDeploy 平台", extURL)
				}
				return n.send(ctx, card)
			},
		}
	}
	makeDingTalk := func(webhookURL, secret string) testTarget {
		return testTarget{
			name: WebhookFormatDingTalk,
			send: func(ctx context.Context) error {
				n := NewDingTalkNotifier(webhookURL, secret)
				n.ExternalURL = extURL
				text := "### 【连通性测试】UniDeploy 通知渠道配置正常\n\n这是一条来自 UniDeploy 平台的连通性测试消息，收到即表示当前钉钉群机器人配置生效。"
				if extURL != "" {
					text += fmt.Sprintf("\n\n[打开 UniDeploy 平台](%s)", extURL)
				}
				msg := map[string]any{
					"msgtype": "markdown",
					"markdown": map[string]any{
						"title": "【连通性测试】UniDeploy 通知渠道配置正常",
						"text":  text,
					},
				}
				return n.send(ctx, msg)
			},
		}
	}

	var targets []testTarget
	switch ch {
	case "all":
		if u := strings.TrimSpace(settings.WecomWebhookURL); u != "" {
			targets = append(targets, makeWecom(u))
		}
		if u := strings.TrimSpace(settings.FeishuWebhookURL); u != "" {
			targets = append(targets, makeFeishu(u, settings.FeishuSecret))
		}
		if u := strings.TrimSpace(settings.DingTalkWebhookURL); u != "" {
			targets = append(targets, makeDingTalk(u, settings.DingTalkSecret))
		}
		if len(targets) == 0 {
			return []ChannelTestResult{{
				Channel: "all",
				OK:      false,
				Error:   "未配置任何通知渠道 Webhook URL",
			}}
		}
	case WebhookFormatWecom:
		u := strings.TrimSpace(settings.WecomWebhookURL)
		if u == "" {
			return []ChannelTestResult{{Channel: WebhookFormatWecom, OK: false, Error: "未配置企业微信 Webhook URL"}}
		}
		targets = append(targets, makeWecom(u))
	case WebhookFormatFeishu:
		u := strings.TrimSpace(settings.FeishuWebhookURL)
		if u == "" {
			return []ChannelTestResult{{Channel: WebhookFormatFeishu, OK: false, Error: "未配置飞书 Webhook URL"}}
		}
		targets = append(targets, makeFeishu(u, settings.FeishuSecret))
	case WebhookFormatDingTalk:
		u := strings.TrimSpace(settings.DingTalkWebhookURL)
		if u == "" {
			return []ChannelTestResult{{Channel: WebhookFormatDingTalk, OK: false, Error: "未配置钉钉 Webhook URL"}}
		}
		targets = append(targets, makeDingTalk(u, settings.DingTalkSecret))
	default:
		return []ChannelTestResult{{
			Channel: ch,
			OK:      false,
			Error:   fmt.Sprintf("不支持的通知渠道: %s", channel),
		}}
	}

	results := make([]ChannelTestResult, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, t testTarget) {
			defer wg.Done()
			err := t.send(ctx)
			res := ChannelTestResult{
				Channel: t.name,
				OK:      err == nil,
			}
			if err != nil {
				res.Error = err.Error()
			}
			results[idx] = res
		}(i, target)
	}
	wg.Wait()
	return results
}
