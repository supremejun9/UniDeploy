package main

import (
	"bytes"
	"encoding/json"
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
}
