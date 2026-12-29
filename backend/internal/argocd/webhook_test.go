package argocd

import (
	"testing"
)

func TestParseWebhookPayloadWrappedEvent(t *testing.T) {
	body := []byte(`{
		"type": "ApplicationStatusChanged",
		"application": {
			"metadata": {"name": "user-service-dev"},
			"status": {
				"health": {"status": "Healthy"},
				"sync": {"status": "Synced"}
			}
		}
	}`)
	event, err := ParseWebhookPayload(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if event.Type != "ApplicationStatusChanged" {
		t.Fatalf("type 不匹配: %s", event.Type)
	}
	if event.Application != "user-service-dev" {
		t.Fatalf("application 不匹配: %s", event.Application)
	}
	if event.Health != "Healthy" || event.Sync != "Synced" {
		t.Fatalf("状态不匹配: %+v", event)
	}
}

func TestParseWebhookPayloadBareApplication(t *testing.T) {
	body := []byte(`{
		"metadata": {"name": "orders-service-staging"},
		"status": {
			"health": {"status": "Degraded"},
			"sync": {"status": "Synced"}
		}
	}`)
	event, err := ParseWebhookPayload(body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if event.Application != "orders-service-staging" {
		t.Fatalf("application 不匹配: %s", event.Application)
	}
	if event.Health != "Degraded" {
		t.Fatalf("health 不匹配: %s", event.Health)
	}
}

func TestParseWebhookPayloadInvalid(t *testing.T) {
	if _, err := ParseWebhookPayload([]byte(`{not-json`)); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
	if _, err := ParseWebhookPayload([]byte(`{"foo": "bar"}`)); err == nil {
		t.Fatal("缺少应用名应返回错误")
	}
}

func TestValidateWebhookToken(t *testing.T) {
	if ValidateWebhookToken("tok", "") {
		t.Fatal("未配置令牌时应拒绝")
	}
	if ValidateWebhookToken("wrong", "secret") {
		t.Fatal("错误令牌应拒绝")
	}
	if !ValidateWebhookToken("secret", "secret") {
		t.Fatal("正确令牌应通过")
	}
}

func TestIsTerminalArgoStatus(t *testing.T) {
	cases := []struct {
		health string
		sync   string
		want   string
	}{
		{"Healthy", "Synced", "success"},
		{"Degraded", "Synced", "failed"},
		{"Degraded", "OutOfSync", "failed"},
		{"Healthy", "OutOfSync", ""},
		{"Progressing", "Syncing", ""},
		{"Missing", "Unknown", ""},
	}
	for _, c := range cases {
		if got := IsTerminalArgoStatus(c.health, c.sync); got != c.want {
			t.Fatalf("IsTerminalArgoStatus(%s, %s) = %q，期望 %q", c.health, c.sync, got, c.want)
		}
	}
}
