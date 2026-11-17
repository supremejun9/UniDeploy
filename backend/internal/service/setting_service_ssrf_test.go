package service

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
)

// publicDNS 假解析器：任意域名解析到公网地址，设置入口的 SSRF 校验不依赖真实 DNS
type publicDNS struct{}

func (publicDNS) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
}

func stubPublicDNS(t *testing.T) {
	t.Helper()
	t.Cleanup(netguard.SetResolverForTest(publicDNS{}))
}

// TestUpdateNotificationSettingsRejectsInternalURL 通知渠道 Webhook 配置入口做 SSRF 校验：
// 指向内网/回环/云元数据的 URL 拒绝保存并返回参数校验错误（400）
func TestUpdateNotificationSettingsRejectsInternalURL(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyNotifications).Delete(&model.SystemSetting{})
	})

	for _, raw := range []string{
		"https://10.0.0.1/robot/send?access_token=x",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]:8443/hook",
		"https://localhost/hook",
	} {
		for _, in := range []model.NotificationSettings{
			{Enabled: true, DingTalkWebhookURL: raw},
			{Enabled: true, FeishuWebhookURL: raw},
			{Enabled: true, WecomWebhookURL: raw},
		} {
			if _, err := svc.UpdateNotificationSettings(ctx, in); err == nil {
				t.Fatalf("内网 Webhook %q 应拒绝保存", raw)
			} else if !isValidationErr(err) {
				t.Fatalf("内网 Webhook %q 应返回参数校验错误（400），实际 %v", raw, err)
			}
		}
	}
}

// TestUpdateWebhookSettingsRejectsInternalURL 平台出站 Webhook 配置入口做 SSRF 校验
func TestUpdateWebhookSettingsRejectsInternalURL(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyPlatformWebhooks).Delete(&model.SystemSetting{})
	})

	for _, raw := range []string{
		"http://10.0.0.1/hook",
		"http://169.254.169.254/latest/meta-data",
		"http://[::ffff:127.0.0.1]:8080/hook",
		"http://100.64.0.1/hook",
		"http://localhost:8080/hook",
	} {
		_, err := svc.UpdateWebhookSettings(ctx, model.WebhookSettings{Enabled: true, URLs: []string{raw}})
		if err == nil {
			t.Fatalf("内网出站 Webhook %q 应拒绝保存", raw)
		}
		if !isValidationErr(err) {
			t.Fatalf("内网出站 Webhook %q 应返回参数校验错误（400），实际 %v", raw, err)
		}
		if !strings.Contains(err.Error(), "OUTBOUND_WEBHOOK_ALLOWLIST") {
			t.Fatalf("拦截提示应指引 allowlist 配置，实际 %v", err)
		}
	}

	saved, err := svc.UpdateWebhookSettings(ctx, model.WebhookSettings{Enabled: true, URLs: []string{"https://hooks.example.com/unideploy"}})
	if err != nil {
		t.Fatalf("公网出站 Webhook 应可保存: %v", err)
	}
	if len(saved.URLs) != 1 {
		t.Fatalf("保存结果应含 1 个 URL，实际 %v", saved.URLs)
	}
}
