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

	"github.com/unideploy/unideploy/internal/model"
)

func TestDeepLinksAcrossAllChannelsAndTopics(t *testing.T) {
	const extURLWithSlash = "https://unideploy.example.com/"
	const base = "https://unideploy.example.com"

	cases := []struct {
		name     string
		payload  NotificationPayload
		wantLink string
	}{
		{
			name:     "approval_request",
			payload:  approvalRequestPayload(),
			wantLink: base + "/approvals?deployment_id=d0000000-0000-0000-0000-000000000001",
		},
		{
			name: "approval_result",
			payload: NotificationPayload{
				Topic:      model.OutboxTopicApprovalResult,
				Deployment: testDeployment(),
				Status:     "approved",
				Comment:    "ok",
			},
			wantLink: base + "/deployments/d0000000-0000-0000-0000-000000000001",
		},
		{
			name: "deployment_status",
			payload: NotificationPayload{
				Topic:      model.OutboxTopicDeploymentStatus,
				Deployment: testDeployment(),
			},
			wantLink: base + "/deployments/d0000000-0000-0000-0000-000000000001",
		},
		{
			name: "pipeline_approval_request",
			payload: NotificationPayload{
				Topic:     model.OutboxTopicPipelineApprovalRequest,
				Approvers: []string{"lisi"},
				Pipeline:  pipelineApprovalNotice(),
			},
			wantLink: base + "/pipelines/runs/run-123",
		},
		{
			name: "drift_bypass",
			payload: NotificationPayload{
				Topic:     model.OutboxTopicDriftBypass,
				Approvers: []string{"zhangsan"},
				Drift: &DriftBypassNotice{
					Application: "order-prod",
					Environment: "prod",
					Namespace:   "default",
					Manager:     "kubectl-edit",
					Operation:   "更新",
					WriteTime:   "2026-12-25T10:00:00Z",
					Fields:      []string{"spec.replicas"},
				},
			},
			wantLink: base + "/dashboard?tab=drift",
		},
		{
			name: "credential_expiry_warning",
			payload: NotificationPayload{
				Topic: model.OutboxTopicCredentialExpiry,
				CredentialExpiry: &CredentialExpiryNotice{
					ResourceType:  "gitlab_token",
					Name:          "prod-gitops-repo",
					ExpiresAt:     "2026-12-31 23:59:59",
					DaysRemaining: 6,
					Expired:       false,
				},
			},
			wantLink: base + "/settings",
		},
		{
			name: "credential_expiry_expired",
			payload: NotificationPayload{
				Topic: model.OutboxTopicCredentialExpiry,
				CredentialExpiry: &CredentialExpiryNotice{
					ResourceType:  "kubeconfig",
					Name:          "prod-cluster",
					ExpiresAt:     "2026-12-20 00:00:00",
					DaysRemaining: 0,
					Expired:       true,
				},
			},
			wantLink: base + "/settings",
		},
	}

	for _, tc := range cases {
		t.Run("wecom/"+tc.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
			}))
			defer srv.Close()

			n := NewWecomNotifier(srv.URL)
			n.ExternalURL = extURLWithSlash
			if err := n.Send(context.Background(), tc.payload); err != nil {
				t.Fatalf("wecom send failed: %v", err)
			}
			content := body["markdown"].(map[string]any)["content"].(string)
			if !strings.Contains(content, tc.wantLink) {
				t.Fatalf("wecom content missing link %q: %s", tc.wantLink, content)
			}
		})

		t.Run("feishu/"+tc.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
			}))
			defer srv.Close()

			n := NewFeishuNotifier(srv.URL, "")
			n.ExternalURL = extURLWithSlash
			if err := n.Send(context.Background(), tc.payload); err != nil {
				t.Fatalf("feishu send failed: %v", err)
			}
			card := body["card"].(map[string]any)
			elements := card["elements"].([]any)
			text := elements[0].(map[string]any)["text"].(map[string]any)["content"].(string)
			if !strings.Contains(text, tc.wantLink) {
				t.Fatalf("feishu markdown missing link %q: %s", tc.wantLink, text)
			}
			if len(elements) < 2 {
				t.Fatalf("feishu card should include action button element, got %d elements", len(elements))
			}
			actionElem := elements[1].(map[string]any)
			btn := actionElem["actions"].([]any)[0].(map[string]any)
			if btn["url"] != tc.wantLink {
				t.Fatalf("feishu button url = %v, want %s", btn["url"], tc.wantLink)
			}
		})

		t.Run("dingtalk/"+tc.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
			}))
			defer srv.Close()

			n := NewDingTalkNotifier(srv.URL, "")
			n.ExternalURL = extURLWithSlash
			if err := n.Send(context.Background(), tc.payload); err != nil {
				t.Fatalf("dingtalk send failed: %v", err)
			}
			text := body["markdown"].(map[string]any)["text"].(string)
			if !strings.Contains(text, tc.wantLink) {
				t.Fatalf("dingtalk content missing link %q: %s", tc.wantLink, text)
			}
		})
	}
}

func TestPayloadExternalURLOverrideAndCredentialExpiryValidation(t *testing.T) {
	var content string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		content = body["markdown"].(map[string]any)["content"].(string)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()

	n := NewWecomNotifier(srv.URL)
	n.ExternalURL = "https://old.example.com"
	err := n.Send(context.Background(), NotificationPayload{
		Topic:       model.OutboxTopicCredentialExpiry,
		ExternalURL: "https://override.example.com///",
		CredentialExpiry: &CredentialExpiryNotice{
			ResourceType:  "registry",
			Name:          "harbor-uat",
			ExpiresAt:     "2026-12-30",
			DaysRemaining: 5,
		},
	})
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if !strings.Contains(content, "https://override.example.com/settings") {
		t.Fatalf("expected overridden external url in content: %s", content)
	}
	if !strings.Contains(content, "harbor-uat") || !strings.Contains(content, "剩余 **5** 天") {
		t.Fatalf("expected credential details in content: %s", content)
	}

	// Missing CredentialExpiry data must error across all 3 channels
	missing := NotificationPayload{Topic: model.OutboxTopicCredentialExpiry}
	if err := NewWecomNotifier("http://unused.example.com").Send(context.Background(), missing); err == nil {
		t.Fatal("wecom should error when CredentialExpiry is nil")
	}
	if err := NewFeishuNotifier("http://unused.example.com", "").Send(context.Background(), missing); err == nil {
		t.Fatal("feishu should error when CredentialExpiry is nil")
	}
	if err := NewDingTalkNotifier("http://unused.example.com", "").Send(context.Background(), missing); err == nil {
		t.Fatal("dingtalk should error when CredentialExpiry is nil")
	}
}

func TestNewNotifierWecomAndMultiNotifierFromSettings(t *testing.T) {
	var mu sync.Mutex
	received := map[string]string{}

	makeSrv := func(name, okBody string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			received[name] = string(b)
			mu.Unlock()
			_, _ = w.Write([]byte(okBody))
		}))
	}

	wecomSrv := makeSrv("wecom", `{"errcode":0}`)
	defer wecomSrv.Close()
	feishuSrv := makeSrv("feishu", `{"code":0}`)
	defer feishuSrv.Close()
	dingSrv := makeSrv("dingtalk", `{"errcode":0}`)
	defer dingSrv.Close()

	// NewNotifier supports "wecom" + ExternalURL
	wn, ok := NewNotifier(Config{
		Provider:        "wecom",
		WecomWebhookURL: wecomSrv.URL,
		ExternalURL:     "https://cd.example.com/",
	}).(*WecomNotifier)
	if !ok {
		t.Fatal("NewNotifier(wecom) should return *WecomNotifier")
	}
	if wn.ExternalURL != "https://cd.example.com" {
		t.Fatalf("ExternalURL = %q, want https://cd.example.com", wn.ExternalURL)
	}
	if _, ok := NewNotifier(Config{Provider: "wecom"}).(*NoopNotifier); !ok {
		t.Fatal("wecom without webhook url should degrade to *NoopNotifier")
	}

	// NewNotifierFromSettings fans out concurrently to all configured channels
	multi := NewNotifierFromSettings(model.NotificationSettings{
		Enabled:            true,
		WecomWebhookURL:    wecomSrv.URL,
		FeishuWebhookURL:   feishuSrv.URL,
		DingTalkWebhookURL: dingSrv.URL,
		ExternalURL:        "https://cd.example.com",
	})
	if err := multi.Send(context.Background(), approvalRequestPayload()); err != nil {
		t.Fatalf("multi send failed: %v", err)
	}
	for _, ch := range []string{"wecom", "feishu", "dingtalk"} {
		body, ok := received[ch]
		if !ok {
			t.Fatalf("channel %s did not receive notification", ch)
		}
		if !strings.Contains(body, "https://cd.example.com/approvals?deployment_id=d0000000-0000-0000-0000-000000000001") {
			t.Fatalf("channel %s missing deep link: %s", ch, body)
		}
	}

	// Disabled settings return NoopNotifier
	disabled := NewNotifierFromSettings(model.NotificationSettings{
		Enabled:         false,
		WecomWebhookURL: wecomSrv.URL,
	})
	if _, ok := disabled.(*NoopNotifier); !ok {
		t.Fatal("disabled settings should return *NoopNotifier")
	}
}

func TestSendTestNotification(t *testing.T) {
	var feishuHadSign, dingHadSign bool

	wecomSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer wecomSrv.Close()

	feishuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if body["sign"] != "" && body["timestamp"] != "" {
			feishuHadSign = true
		}
		_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))
	}))
	defer feishuSrv.Close()

	dingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sign") != "" && r.URL.Query().Get("timestamp") != "" {
			dingHadSign = true
		}
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer dingSrv.Close()

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`bad request`))
	}))
	defer badSrv.Close()

	settings := model.NotificationSettings{
		Enabled:            true,
		WecomWebhookURL:    wecomSrv.URL,
		FeishuWebhookURL:   feishuSrv.URL,
		FeishuSecret:       "feishu-sec",
		DingTalkWebhookURL: dingSrv.URL,
		DingTalkSecret:     "ding-sec",
		ExternalURL:        "https://cd.example.com/",
	}

	t.Run("all configured channels succeed", func(t *testing.T) {
		results := SendTestNotification(context.Background(), settings, "all")
		if len(results) != 3 {
			t.Fatalf("len(results) = %d, want 3", len(results))
		}
		wantOrder := []string{"wecom", "feishu", "dingtalk"}
		for i, wantCh := range wantOrder {
			if results[i].Channel != wantCh || !results[i].OK || results[i].Error != "" {
				t.Fatalf("results[%d] = %+v, want channel=%s OK=true", i, results[i], wantCh)
			}
		}
		if !feishuHadSign || !dingHadSign {
			t.Fatalf("expected signed test requests: feishu=%v dingtalk=%v", feishuHadSign, dingHadSign)
		}
	})

	t.Run("single channel partial error reporting", func(t *testing.T) {
		s := settings
		s.WecomWebhookURL = badSrv.URL
		results := SendTestNotification(context.Background(), s, "wecom")
		if len(results) != 1 || results[0].Channel != "wecom" || results[0].OK || results[0].Error == "" {
			t.Fatalf("expected wecom failure result, got %+v", results)
		}
	})

	t.Run("unconfigured channel and invalid channel", func(t *testing.T) {
		empty := model.NotificationSettings{}
		resAll := SendTestNotification(context.Background(), empty, "all")
		if len(resAll) != 1 || resAll[0].OK {
			t.Fatalf("expected unconfigured all error, got %+v", resAll)
		}
		resSingle := SendTestNotification(context.Background(), empty, "feishu")
		if len(resSingle) != 1 || resSingle[0].Channel != "feishu" || resSingle[0].OK {
			t.Fatalf("expected unconfigured feishu error, got %+v", resSingle)
		}
		resInvalid := SendTestNotification(context.Background(), settings, "slack")
		if len(resInvalid) != 1 || resInvalid[0].OK {
			t.Fatalf("expected invalid channel error, got %+v", resInvalid)
		}
	})
}
