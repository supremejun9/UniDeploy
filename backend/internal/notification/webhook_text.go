package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/netguard"
)

// WebhookText 渠道格式常量（DAG notify 节点与「测试发送」共用）
const (
	WebhookFormatWecom    = "wecom"    // 企业微信机器人
	WebhookFormatDingTalk = "dingtalk" // 钉钉机器人
	WebhookFormatFeishu   = "feishu"   // 飞书机器人
)

const webhookTextHTTPTimeout = 10 * time.Second

// webhookTextClient 每跳重定向与拨号时刻复查目标地址（防 302 跳内网与 DNS rebinding）
var webhookTextClient = netguard.NewClient(webhookTextHTTPTimeout)

// IsValidWebhookFormat 校验渠道格式
func IsValidWebhookFormat(f string) bool {
	switch f {
	case WebhookFormatWecom, WebhookFormatDingTalk, WebhookFormatFeishu:
		return true
	}
	return false
}

// webhookTextPayload 按渠道构造文本消息报文：
// 企微/钉钉同构 {"msgtype":"text","text":{"content"}}；飞书 {"msg_type":"text","content":{"text"}}
func webhookTextPayload(format, message string) map[string]any {
	if format == WebhookFormatFeishu {
		return map[string]any{
			"msg_type": "text",
			"content":  map[string]any{"text": message},
		}
	}
	return map[string]any{
		"msgtype": "text",
		"text":    map[string]any{"content": message},
	}
}

// webhookURLGuard 发送前的 URL 校验钩子：默认强制 SSRF 校验（netguard.ValidateURL）。
// 钩子只替换入口校验；重定向与拨号层复查由 webhookTextClient 始终执行，
// 测试向 httptest 环回地址直发时须同时经 netguard allowlist 放行
var webhookURLGuard = netguard.ValidateURL

// SetWebhookURLGuardForTest 测试专用：替换 URL 校验实现并返回恢复函数（生产代码禁止调用）
func SetWebhookURLGuardForTest(g func(string) error) (restore func()) {
	prev := webhookURLGuard
	webhookURLGuard = g
	return func() { webhookURLGuard = prev }
}

// SendWebhookText 向群机器人 Webhook 直发文本消息：
// SSRF 校验失败 / 编码失败 / 网络错误 / HTTP 非 200 / 业务 errcode 非 0 均返回 error
func SendWebhookText(ctx context.Context, format, url, message string) error {
	url = strings.TrimSpace(url)
	if url == "" {
		return fmt.Errorf("webhook URL 为空")
	}
	if err := webhookURLGuard(url); err != nil {
		return err
	}
	body, err := json.Marshal(webhookTextPayload(format, message))
	if err != nil {
		return fmt.Errorf("webhook 报文编码失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("webhook 构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := webhookTextClient.Do(req)
	if err != nil {
		return fmt.Errorf("webhook 网络错误: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("webhook HTTP %d: %s", resp.StatusCode, truncateBody(data))
	}
	var result struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		// 非 JSON 响应（自建网关）不做业务码判定，HTTP 200 即成功
		return nil
	}
	if result.ErrCode != 0 {
		return fmt.Errorf("webhook 拒绝: errcode=%d errmsg=%s", result.ErrCode, result.ErrMsg)
	}
	return nil
}
