package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Alertmanager webhook → IM 群机器人适配层（生产就绪 E4 配套）。
// Alertmanager 的 webhook_configs 只发 JSON，IM 机器人各说各话（钉钉加签、
// 飞书签名、企微 Markdown）——本服务在中间转换，全部环境变量可选：
// 未配置的渠道静默跳过，全空时退化为日志接收端（机制演练用）。
//
//	ALERTGW_LISTEN                  监听地址（默认 :8080）
//	ALERTGW_SHARED_TOKEN            端点共享令牌（可选）：配置后请求必须带
//	                                X-AlertGW-Token 头，未配置时保持网络隔离即裸跑
//	ALERTGW_WECOM_WEBHOOK           企业微信群机器人 webhook
//	ALERTGW_DINGTALK_WEBHOOK        钉钉群机器人 webhook
//	ALERTGW_DINGTALK_SECRET         钉钉加签密钥（安全设置选「加签」时）
//	ALERTGW_FEISHU_WEBHOOK          飞书群机器人 webhook
//	ALERTGW_FEISHU_SECRET           飞书签名校验密钥（开启签名校验时）
type config struct {
	listen string
	token  string

	wecom     string
	ding      string
	dingSec   string
	feishu    string
	feishuSec string
}

type amAlert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
}

type amPayload struct {
	Alerts []amAlert `json:"alerts"`
}

func main() {
	cfg := config{
		listen:    envOr("ALERTGW_LISTEN", ":8080"),
		token:     os.Getenv("ALERTGW_SHARED_TOKEN"),
		wecom:     os.Getenv("ALERTGW_WECOM_WEBHOOK"),
		ding:      os.Getenv("ALERTGW_DINGTALK_WEBHOOK"),
		dingSec:   os.Getenv("ALERTGW_DINGTALK_SECRET"),
		feishu:    os.Getenv("ALERTGW_FEISHU_WEBHOOK"),
		feishuSec: os.Getenv("ALERTGW_FEISHU_SECRET"),
	}
	channels := 0
	for _, u := range []string{cfg.wecom, cfg.ding, cfg.feishu} {
		if u != "" {
			channels++
		}
	}
	log.Printf("alertgw 启动 listen=%s 渠道=%d 鉴权=%t（全空=日志接收端）", cfg.listen, channels, cfg.token != "")
	if channels > 0 && cfg.token == "" {
		log.Printf("警告: 已配置投递渠道但 ALERTGW_SHARED_TOKEN 为空，/alertmanager 端点无鉴权；生产请配置共享令牌")
	}
	if err := http.ListenAndServe(cfg.listen, newMux(cfg)); err != nil {
		log.Fatal(err)
	}
}

// newMux 装配 HTTP 路由：抽成函数便于单测直接覆盖鉴权与投递失败回 503
func newMux(cfg config) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/alertmanager", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r, cfg.token) {
			// 请求头与 URL query 均可携带：Alertmanager webhook_configs 设自定义头
			// 需较新版本，URL 直接拼 ?token= 兼容所有版本（日志经 maskWebhook 脱敏）
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var p amPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			log.Printf("payload 解码失败: %v", err)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		text := renderText(p.Alerts)
		log.Printf("收到 %d 条告警:\n%s", len(p.Alerts), text)

		client := &http.Client{Timeout: 10 * time.Second}
		delivered := 0
		expected := 0
		if cfg.wecom != "" {
			expected++
			if sendWeCom(client, cfg.wecom, text) {
				delivered++
			}
		}
		if cfg.ding != "" {
			expected++
			if sendDingTalk(client, cfg.ding, cfg.dingSec, text) {
				delivered++
			}
		}
		if cfg.feishu != "" {
			expected++
			if sendFeishu(client, cfg.feishu, cfg.feishuSec, text) {
				delivered++
			}
		}
		// 配置了渠道但全部投递失败：回 503 让 Alertmanager 按重试策略补投，
		// 避免告警静默丢失；部分成功仍回 200（重复投递由聚合窗口兜底）
		if expected > 0 && delivered == 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

// authorized 端点共享令牌校验：未配置令牌（本地日志接收端/网络隔离）放行；
// 配置后须在 X-AlertGW-Token 头或 token query 携带，常量时间比较防时序侧信道
func authorized(r *http.Request, token string) bool {
	if token == "" {
		return true
	}
	got := r.Header.Get("X-AlertGW-Token")
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// renderText 渲染告警为 Markdown 文本（企微/钉钉原生支持；飞书降级为纯文本）
func renderText(alerts []amAlert) string {
	text := ""
	for i, a := range alerts {
		icon := "🚨 FIRING"
		if a.Status != "firing" {
			icon = "✅ RESOLVED"
			if !a.StartsAt.IsZero() && !a.EndsAt.IsZero() && a.EndsAt.After(a.StartsAt) {
				icon += fmt.Sprintf("（持续 %s）", a.EndsAt.Sub(a.StartsAt).Round(time.Second))
			}
		}
		text += fmt.Sprintf("**%s** %s\n> %s\n> severity: %s · instance: %s · %s\n",
			icon, a.Labels["alertname"],
			firstNonEmpty(a.Annotations["description"], a.Annotations["summary"]),
			a.Labels["severity"], a.Labels["instance"],
			a.StartsAt.Format("2006-01-02 15:04:05"))
		if i < len(alerts)-1 {
			text += "\n"
		}
	}
	if text == "" {
		text = "（空告警组）"
	}
	return text
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func postJSON(client *http.Client, url string, body any) bool {
	b, err := json.Marshal(body)
	if err != nil {
		log.Printf("渲染失败: %v", err)
		return false
	}
	resp, err := client.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		// *url.Error 的文本含完整 URL（钉钉/企微/飞书 webhook query 带 token），
		// 回显前把原 URL 替换为脱敏形态
		log.Printf("投递失败 %s: %v", maskWebhook(url), strings.ReplaceAll(err.Error(), url, maskWebhook(url)))
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("投递非 200: %s", resp.Status)
		return false
	}
	log.Printf("投递成功 -> %s", maskWebhook(url))
	return true
}

// sendWeCom 企业微信群机器人：Markdown 消息
func sendWeCom(client *http.Client, webhook, text string) bool {
	return postJSON(client, webhook, map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]string{"content": text},
	})
}

// sendDingTalk 钉钉群机器人：Markdown 消息；安全设置选「加签」时附 timestamp+sign。
// 钉钉约定 sign=base64(hmac_sha256(key=secret, data="{ts}\n{secret}"))——
// key 是 secret、data 是签名字符串；此前错用飞书算法（key/data 反置）被 100% 拒收
func sendDingTalk(client *http.Client, webhook, secret, text string) bool {
	u := webhook
	if secret != "" {
		ts := time.Now().UnixMilli()
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(fmt.Sprintf("%d\n%s", ts, secret)))
		sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		sep := "?"
		if containsQuery(webhook) {
			sep = "&"
		}
		u = fmt.Sprintf("%s%stimestamp=%d&sign=%s", webhook, sep, ts, url.QueryEscape(sign))
	}
	return postJSON(client, u, map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]string{"title": "UniDeploy 告警", "text": text},
	})
}

func containsQuery(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '?' {
			return true
		}
	}
	return false
}

// sendFeishu 飞书群机器人：文本消息（Markdown 需 card 模板，纯文本足够告警语义）；
// 开启签名校验时按飞书 v2 约定 sign=base64(hmac_sha256(stringToSign))，key 为空
func sendFeishu(client *http.Client, webhook, secret, text string) bool {
	body := map[string]any{
		"msg_type": "text",
		"content":  map[string]string{"text": text},
	}
	if secret != "" {
		ts := time.Now().Unix()
		mac := hmac.New(sha256.New, []byte(fmt.Sprintf("%d\n%s", ts, secret)))
		body["timestamp"] = fmt.Sprintf("%d", ts)
		body["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	return postJSON(client, webhook, body)
}

// maskWebhook 日志脱敏：query 一律截断（钉钉/企微 access_token、签名参数），
// 飞书 webhook 的 token 位于路径 /open-apis/bot/v2/hook/<token>，路径尾段同样打码
func maskWebhook(raw string) string {
	base := raw
	suffix := ""
	if i := strings.Index(base, "?"); i >= 0 {
		base = base[:i]
		suffix = "?***"
	}
	if i := strings.Index(base, "/hook/"); i >= 0 {
		base = base[:i+len("/hook/")] + "***"
	}
	return base + suffix
}
