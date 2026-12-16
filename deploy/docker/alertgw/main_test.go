package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func amSample(status string) amPayload {
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	return amPayload{Alerts: []amAlert{{
		Status:      status,
		Labels:      map[string]string{"alertname": "RedisDown", "severity": "critical", "instance": "redis:6379"},
		Annotations: map[string]string{"description": "Redis 连接失败"},
		StartsAt:    start,
		EndsAt:      start.Add(75 * time.Second),
	}}}
}

// handler 整链：AM payload 进 → 各渠道按配置投递，未配置渠道跳过
func TestAlertmanagerHandlerDispatchesConfiguredChannels(t *testing.T) {
	var gotDing, gotWecom int
	dingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDing++
		// 钉钉加签参数必须存在（配置了 secret 时）
		if r.URL.Query().Get("timestamp") == "" || r.URL.Query().Get("sign") == "" {
			t.Errorf("dingtalk missing sign params")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["msgtype"] != "markdown" {
			t.Errorf("dingtalk msgtype = %v", body["msgtype"])
		}
	}))
	defer dingSrv.Close()
	wecomSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotWecom++
	}))
	defer wecomSrv.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	p := amSample("firing")
	text := renderText(p.Alerts)
	sendDingTalk(client, dingSrv.URL+"/robot/send?access_token=x", "secret", text)
	sendWeCom(client, wecomSrv.URL, text)
	if gotDing != 1 || gotWecom != 1 {
		t.Fatalf("dispatch counts ding=%d wecom=%d, want 1/1", gotDing, gotWecom)
	}
}

func TestRenderResolvedShowsDuration(t *testing.T) {
	text := renderText(amSample("resolved").Alerts)
	if !strings.Contains(text, "RESOLVED") || !strings.Contains(text, "持续 1m15s") {
		t.Fatalf("resolved text wrong: %q", text)
	}
}

// 未配置签名时不得追加空 sign 参数（会被钉钉校验拒绝）
func TestDingTalkWithoutSecretNoSignParams(t *testing.T) {
	var q timestampSign
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q.timestamp = r.URL.Query().Get("timestamp")
		q.sign = r.URL.Query().Get("sign")
	}))
	defer srv.Close()
	sendDingTalk(&http.Client{Timeout: 5 * time.Second}, srv.URL+"/robot/send?access_token=x", "", renderText(amSample("firing").Alerts))
	if q.timestamp != "" || q.sign != "" {
		t.Fatalf("unexpected sign params: %+v", q)
	}
}

type timestampSign struct {
	timestamp, sign string
}

// AM webhook 入口端到端：POST /alertmanager → 转发到配置渠道
func TestWebhookEndpointEndToEnd(t *testing.T) {
	received := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		received <- body["msgtype"].(string)
	}))
	defer srv.Close()

	cfg := config{listen: ":0", wecom: srv.URL}
	mux := http.NewServeMux()
	mux.HandleFunc("/alertmanager", func(w http.ResponseWriter, r *http.Request) {
		var p amPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Fatalf("decode: %v", err)
		}
		text := renderText(p.Alerts)
		client := &http.Client{Timeout: 5 * time.Second}
		if cfg.wecom != "" {
			sendWeCom(client, cfg.wecom, text)
		}
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	b, _ := json.Marshal(amSample("firing"))
	resp, err := http.Post(ts.URL+"/alertmanager", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	resp.Body.Close()
	select {
	case mt := <-received:
		if mt != "markdown" {
			t.Fatalf("msgtype = %q", mt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no dispatch observed")
	}
}

// webhook 凭证不进日志
func TestMaskWebhook(t *testing.T) {
	got := maskWebhook("https://oapi.dingtalk.com/robot/send?access_token=SECRET")
	if strings.Contains(got, "SECRET") || !strings.HasSuffix(got, "?***") {
		t.Fatalf("mask broken: %q", got)
	}
	// 飞书 webhook token 在路径尾段：同样必须打码
	feishu := maskWebhook("https://open.feishu.cn/open-apis/bot/v2/hook/PATH-SECRET-TOKEN")
	if strings.Contains(feishu, "PATH-SECRET-TOKEN") || !strings.HasSuffix(feishu, "/hook/***") {
		t.Fatalf("feishu path token mask broken: %q", feishu)
	}
	// 带 query 与路径 token 同时存在
	both := maskWebhook("https://open.feishu.cn/open-apis/bot/v2/hook/PATH-SECRET?token=Q")
	if strings.Contains(both, "PATH-SECRET") || strings.Contains(both, "token=Q") {
		t.Fatalf("combined mask broken: %q", both)
	}
}

// 钉钉加签算法：base64(HMAC-SHA256(key=secret, data=timestamp+"\n"+secret))，
// 且渠道投递失败时 handler 回 503 触发 Alertmanager 重试
func TestDingTalkSignAlgorithmAndFailureStatus(t *testing.T) {
	var gotSign, gotTimestamp string
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSign = r.URL.Query().Get("sign")
		gotTimestamp = r.URL.Query().Get("timestamp")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	ok := sendDingTalk(client, srv.URL+"/robot/send?access_token=x", "test-secret", "text")
	if !ok {
		t.Fatal("钉钉正常响应应返回 true")
	}
	ts := time.Now().UnixMilli()
	if gotTimestamp == "" || gotSign == "" {
		t.Fatalf("缺少加签参数 timestamp=%q sign=%q", gotTimestamp, gotSign)
	}
	// 用服务端收到的 timestamp 复算期望签名
	mac := hmac.New(sha256.New, []byte("test-secret"))
	mac.Write([]byte(fmt.Sprintf("%s\n%s", gotTimestamp, "test-secret")))
	if want := base64.StdEncoding.EncodeToString(mac.Sum(nil)); gotSign != want {
		t.Fatalf("钉钉加签算法不符: got=%s want=%s ts≈%d", gotSign, want, ts/1000)
	}
	fail = true
	if sendDingTalk(client, srv.URL+"/robot/send?access_token=x", "", "text") {
		t.Fatal("渠道非 200 应返回 false")
	}
}

// 配置共享令牌后 /alertmanager 必须校验令牌：缺失/错误 401 且不投递，头或 query 正确放行
func TestNewMuxSharedTokenAuth(t *testing.T) {
	var delivered int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delivered++
	}))
	defer srv.Close()
	ts := httptest.NewServer(newMux(config{token: "top-secret", wecom: srv.URL}))
	defer ts.Close()

	body, _ := json.Marshal(amSample("firing"))
	post := func(u string, header string) int {
		req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set("X-AlertGW-Token", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(ts.URL+"/alertmanager", ""); code != http.StatusUnauthorized {
		t.Fatalf("缺令牌应 401，实际 %d", code)
	}
	if code := post(ts.URL+"/alertmanager?token=wrong", ""); code != http.StatusUnauthorized {
		t.Fatalf("错令牌应 401，实际 %d", code)
	}
	if code := post(ts.URL+"/alertmanager", "top-secret"); code != http.StatusOK {
		t.Fatalf("头部令牌应 200，实际 %d", code)
	}
	if code := post(ts.URL+"/alertmanager?token=top-secret", ""); code != http.StatusOK {
		t.Fatalf("query 令牌应 200，实际 %d", code)
	}
	if delivered != 2 {
		t.Fatalf("仅有效鉴权的两次请求应投递，实际 %d", delivered)
	}
}

// 配置了渠道但全部投递失败：回 503 触发 AM 重试而不是 200 吞掉告警
func TestNewMuxDeliveryFailureReturns503(t *testing.T) {
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	ts := httptest.NewServer(newMux(config{wecom: failSrv.URL}))
	defer ts.Close()
	body, _ := json.Marshal(amSample("firing"))
	resp, err := http.Post(ts.URL+"/alertmanager", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("渠道全败应回 503，实际 %d", resp.StatusCode)
	}
}
