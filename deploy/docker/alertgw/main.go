package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"time"
)

// Alertmanager webhook → IM 群机器人适配层（生产就绪 E4 配套）。
// Alertmanager 的 webhook_configs 只发 JSON，IM 机器人各说各话（钉钉加签、
// 飞书签名、企微 Markdown）——本服务在中间转换，全部环境变量可选：
// 未配置的渠道静默跳过，全空时退化为日志接收端（机制演练用）。
//
//   ALERTGW_LISTEN                  监听地址（默认 :8080）
//   ALERTGW_WECOM_WEBHOOK           企业微信群机器人 webhook
//   ALERTGW_DINGTALK_WEBHOOK        钉钉群机器人 webhook
//   ALERTGW_DINGTALK_SECRET         钉钉加签密钥（安全设置选「加签」时）
//   ALERTGW_FEISHU_WEBHOOK          飞书群机器人 webhook
//   ALERTGW_FEISHU_SECRET           飞书签名校验密钥（开启签名校验时）
type config struct {
	listen string

	wecom    string
	ding     string
	dingSec  string
	feishu   string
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
	log.Printf("alertgw 启动 listen=%s 渠道=%d（全空=日志接收端）", cfg.listen, channels)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/alertmanager", func(w http.ResponseWriter, r *http.Request) {
		var p amPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			log.Printf("payload 解码失败: %v", err)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		text := renderText(p.Alerts)
		log.Printf("收到 %d 条告警:\n%s", len(p.Alerts), text)

		client := &http.Client{Timeout: 10 * time.Second}
		if cfg.wecom != "" {
			sendWeCom(client, cfg.wecom, text)
		}
		if cfg.ding != "" {
			sendDingTalk(client, cfg.ding, cfg.dingSec, text)
		}
		if cfg.feishu != "" {
			sendFeishu(client, cfg.feishu, cfg.feishuSec, text)
		}
		w.WriteHeader(http.StatusOK)
	})
	if err := http.ListenAndServe(cfg.listen, mux); err != nil {
		log.Fatal(err)
	}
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

func postJSON(client *http.Client, url string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		log.Printf("渲染失败: %v", err)
		return
	}
	resp, err := client.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		log.Printf("投递失败: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("投递非 200: %s", resp.Status)
	} else {
		log.Printf("投递成功 -> %s", maskWebhook(url))
	}
}

// sendWeCom 企业微信群机器人：Markdown 消息
func sendWeCom(client *http.Client, webhook, text string) {
	postJSON(client, webhook, map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]string{"content": text},
	})
}

// sendDingTalk 钉钉群机器人：Markdown 消息；安全设置选「加签」时附 timestamp+sign
func sendDingTalk(client *http.Client, webhook, secret, text string) {
	u := webhook
	if secret != "" {
		ts := time.Now().UnixMilli()
		mac := hmac.New(sha256.New, []byte(fmt.Sprintf("%d\n%s", ts, secret)))
		sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		sep := "?"
		if containsQuery(webhook) {
			sep = "&"
		}
		u = fmt.Sprintf("%s%stimestamp=%d&sign=%s", webhook, sep, ts, url.QueryEscape(sign))
	}
	postJSON(client, u, map[string]any{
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
func sendFeishu(client *http.Client, webhook, secret, text string) {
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
	postJSON(client, webhook, body)
}

// maskWebhook 日志只留主机路径形态，不回显 query（钉钉/企微/飞书 webhook 含 token）
func maskWebhook(url string) string {
	for i := 0; i < len(url); i++ {
		if url[i] == '?' {
			return url[:i] + "?***"
		}
	}
	return url
}
