package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

func samplePostWatchNotice() PostDeployWatchNotice {
	return PostDeployWatchNotice{
		DeploymentID:  "dep-2026-001",
		AppName:       "order-service",
		EnvName:       "prod",
		Namespace:     "prod-orders",
		ImageTag:      "harbor.example.com/team/order:v2.4.1",
		Reason:        "容器在发版后 3 分钟内发生 OOMKilled 并进入 CrashLoopBackOff",
		PodName:       "order-service-7f9d-abc",
		ContainerName: "order-api",
		RestartDelta:  3,
		OOMKilled:     true,
		CrashLoop:     true,
		OccurredAt:    time.Date(2026, 12, 25, 10, 30, 0, 0, time.UTC),
	}
}

func TestSendPostDeployWatchAlertAcrossAllChannels(t *testing.T) {
	const extURL = "https://unideploy.example.com/"
	const wantRollback = "https://unideploy.example.com/deployments/dep-2026-001?action=rollback"
	notice := samplePostWatchNotice()

	t.Run("wecom auto rollback link", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		}))
		defer srv.Close()

		n := NewWecomNotifier(srv.URL)
		n.ExternalURL = extURL
		if err := n.SendPostDeployWatchAlert(context.Background(), notice); err != nil {
			t.Fatalf("wecom SendPostDeployWatchAlert failed: %v", err)
		}
		content := body["markdown"].(map[string]any)["content"].(string)
		for _, want := range []string{"order-service", "prod", "OOMKilled", "CrashLoopBackOff", "重启增量 +3", wantRollback} {
			if !strings.Contains(content, want) {
				t.Errorf("wecom content missing %q: %s", want, content)
			}
		}
	})

	t.Run("feishu red card and danger button", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
		}))
		defer srv.Close()

		n := NewFeishuNotifier(srv.URL, "")
		n.ExternalURL = extURL
		if err := n.SendPostDeployWatchAlert(context.Background(), notice); err != nil {
			t.Fatalf("feishu SendPostDeployWatchAlert failed: %v", err)
		}
		card := body["card"].(map[string]any)
		header := card["header"].(map[string]any)
		if header["template"] != "red" {
			t.Fatalf("feishu header template = %v, want red", header["template"])
		}
		elements := card["elements"].([]any)
		text := elements[0].(map[string]any)["text"].(map[string]any)["content"].(string)
		for _, want := range []string{"order-service", "OOMKilled", "CrashLoopBackOff", wantRollback} {
			if !strings.Contains(text, want) {
				t.Errorf("feishu text missing %q: %s", want, text)
			}
		}
		btn := elements[1].(map[string]any)["actions"].([]any)[0].(map[string]any)
		if btn["url"] != wantRollback || btn["type"] != "danger" {
			t.Fatalf("unexpected feishu rollback button: %+v", btn)
		}
	})

	t.Run("dingtalk explicit rollback url override", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		}))
		defer srv.Close()

		customNotice := notice
		customNotice.RollbackURL = "https://custom.example.com/rollback/now"

		n := NewDingTalkNotifier(srv.URL, "")
		n.ExternalURL = extURL
		if err := n.SendPostDeployWatchAlert(context.Background(), customNotice); err != nil {
			t.Fatalf("dingtalk SendPostDeployWatchAlert failed: %v", err)
		}
		md := body["markdown"].(map[string]any)
		text := md["text"].(string)
		for _, want := range []string{"order-service", "OOMKilled", "https://custom.example.com/rollback/now"} {
			if !strings.Contains(text, want) {
				t.Errorf("dingtalk text missing %q: %s", want, text)
			}
		}
	})
}

func TestDynamicMultiNoopAndSendTopicPostDeployWatch(t *testing.T) {
	var mu sync.Mutex
	received := map[string]string{}

	makeSrv := func(name, okResp string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			received[name] = string(b)
			mu.Unlock()
			_, _ = w.Write([]byte(okResp))
		}))
	}

	wecomSrv := makeSrv("wecom", `{"errcode":0}`)
	defer wecomSrv.Close()
	feishuSrv := makeSrv("feishu", `{"code":0}`)
	defer feishuSrv.Close()
	dingSrv := makeSrv("dingtalk", `{"errcode":0}`)
	defer dingSrv.Close()

	// NoopNotifier handles SendPostDeployWatchAlert without error
	if err := (&NoopNotifier{}).SendPostDeployWatchAlert(context.Background(), samplePostWatchNotice()); err != nil {
		t.Fatalf("noop SendPostDeployWatchAlert failed: %v", err)
	}

	// DynamicNotifier wrapping MultiNotifier fans out to all 3 channels
	multi := Build(ChannelConfig{
		Enabled:            true,
		WecomWebhookURL:    wecomSrv.URL,
		FeishuWebhookURL:   feishuSrv.URL,
		DingTalkWebhookURL: dingSrv.URL,
		ExternalURL:        "https://cd.example.com",
	})
	dyn := NewDynamicNotifier(multi)
	if err := dyn.SendPostDeployWatchAlert(context.Background(), samplePostWatchNotice()); err != nil {
		t.Fatalf("dynamic SendPostDeployWatchAlert failed: %v", err)
	}
	wantLink := "https://cd.example.com/deployments/dep-2026-001?action=rollback"
	for _, ch := range []string{"wecom", "feishu", "dingtalk"} {
		body, ok := received[ch]
		if !ok {
			t.Fatalf("channel %s did not receive post-deploy watch alert", ch)
		}
		if !strings.Contains(body, wantLink) {
			t.Fatalf("channel %s missing rollback link %s: %s", ch, wantLink, body)
		}
	}

	// Send via NotificationPayload with OutboxTopicPostDeployWatch also works & validates nil
	notice := samplePostWatchNotice()
	if err := dyn.Send(context.Background(), NotificationPayload{
		Topic:           model.OutboxTopicPostDeployWatch,
		PostDeployWatch: &notice,
		ExternalURL:     "https://override.example.com",
	}); err != nil {
		t.Fatalf("Send(OutboxTopicPostDeployWatch) failed: %v", err)
	}
	for _, ch := range []string{"wecom", "feishu", "dingtalk"} {
		if !strings.Contains(received[ch], "https://override.example.com/deployments/dep-2026-001?action=rollback") {
			t.Fatalf("channel %s missing overridden rollback link: %s", ch, received[ch])
		}
	}

	missing := NotificationPayload{Topic: model.OutboxTopicPostDeployWatch}
	if err := NewWecomNotifier("http://unused.example.com").Send(context.Background(), missing); err == nil {
		t.Fatal("wecom should error when PostDeployWatch is nil")
	}
	if err := NewFeishuNotifier("http://unused.example.com", "").Send(context.Background(), missing); err == nil {
		t.Fatal("feishu should error when PostDeployWatch is nil")
	}
	if err := NewDingTalkNotifier("http://unused.example.com", "").Send(context.Background(), missing); err == nil {
		t.Fatal("dingtalk should error when PostDeployWatch is nil")
	}
}
