package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WebhookText 渠道格式常量（DAG notify 节点与「测试发送」共用）
const (
	WebhookFormatWecom    = "wecom"    // 企业微信机器人
	WebhookFormatDingTalk = "dingtalk" // 钉钉机器人
	WebhookFormatFeishu   = "feishu"   // 飞书机器人
)

const webhookTextHTTPTimeout = 10 * time.Second

var webhookTextClient = &http.Client{Timeout: webhookTextHTTPTimeout}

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

// webhookURLGuard 发送前的 URL 校验钩子：默认强制 SSRF 校验。
// 单测经 httptest 环回地址直发，由 SetWebhookURLGuardForTest 临时放行，用后必须恢复
var webhookURLGuard = validateWebhookURL

// SetWebhookURLGuardForTest 测试专用：替换 URL 校验实现并返回恢复函数（生产代码禁止调用）
func SetWebhookURLGuardForTest(g func(string) error) (restore func()) {
	prev := webhookURLGuard
	webhookURLGuard = g
	return func() { webhookURLGuard = prev }
}

// validateWebhookURL SSRF 防护：scheme 仅允许 http/https；主机为 IP（含 IPv6）
// 时直接校验，为域名时解析出全部 IP 逐个校验——任一 IP 落在受限网段即拒绝；
// 域名解析失败视为不可达直接报错
func validateWebhookURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("webhook URL 解析失败: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("webhook URL 仅支持 http/https 协议: %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("webhook URL 缺少主机名")
	}
	if ip := net.ParseIP(host); ip != nil {
		return rejectRestrictedIP(ip)
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("webhook 域名解析失败（视为不可达）: %s: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("webhook 域名解析无结果（视为不可达）: %s", host)
	}
	for _, ip := range ips {
		if err := rejectRestrictedIP(ip); err != nil {
			return err
		}
	}
	return nil
}

// rejectRestrictedIP 拒绝指向本机/内网/链路本地的地址，防 Webhook 探测内网：
// 环回（127/8、::1）、私网（RFC1918、fc00::/7 唯一本地）、链路本地
// （169.254/16、fe80::/10）、未指定地址（0.0.0.0、::）均在黑名单
func rejectRestrictedIP(ip net.IP) error {
	host := ip.String()
	// IPv4-mapped IPv6（::ffff:127.0.0.1）按 IPv4 判定，防映射形式绕过
	if v4 := ip.To4(); v4 != nil {
		host = v4.String()
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return fmt.Errorf("webhook URL 指向受限地址 %s：禁止访问环回/内网/链路本地地址", host)
	}
	return nil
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
