package service

import (
	"context"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// TestMaskWebhookURL 回显掩码：token/key/secret/sign 类参数值以 ****** 掩码，
// URL 结构与其余参数保留
func TestMaskWebhookURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			"钉钉 access_token 掩码",
			"https://oapi.dingtalk.com/robot/send?access_token=abc123def",
			"https://oapi.dingtalk.com/robot/send?access_token=******",
		},
		{
			"企业微信 key 掩码",
			"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=693a91f6",
			"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=******",
		},
		{
			"多参数仅敏感值掩码",
			"https://hook.example.com/send?token=t0p&channel=ops",
			"https://hook.example.com/send?channel=ops&token=******",
		},
		{
			"无敏感参数原样返回",
			"https://open.feishu.cn/open-apis/bot/v2/hook/uuid-here",
			"https://open.feishu.cn/open-apis/bot/v2/hook/uuid-here",
		},
		{
			"空值返回空",
			"",
			"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MaskWebhookURL(tc.raw); got != tc.want {
				t.Fatalf("期望 %q，实际 %q", tc.want, got)
			}
		})
	}
}

func newSettingServiceForTest(t *testing.T) *SettingService {
	t.Helper()
	db := testServiceDB(t)
	stubPublicDNS(t)
	return NewSettingService(
		repository.NewSystemSettingRepository(db),
		notification.NewDynamicNotifier(nil),
		jenkins.NewClient("", "", ""),
	)
}

// 回归：保存后热更新的渠道须持有明文 URL（加密落库值会被出站校验拒为非 http/https）
func TestUpdateNotificationSettingsReloadsPlaintextChannel(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyNotifications).Delete(&model.SystemSetting{})
	})
	const realURL = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=reload-plain"
	if _, err := svc.UpdateNotificationSettings(context.Background(), model.NotificationSettings{
		Enabled:         true,
		WecomWebhookURL: realURL,
	}); err != nil {
		t.Fatalf("保存通知配置失败: %v", err)
	}
	wecom, ok := svc.notifier.Current().(*notification.WecomNotifier)
	if !ok {
		t.Fatalf("热更新后应为企业微信渠道，实际 %T", svc.notifier.Current())
	}
	if wecom.WebhookURL != realURL {
		t.Fatalf("热更新渠道应使用明文 URL，实际 %q", wecom.WebhookURL)
	}
}

// TestNotificationSettingsMasking 端到端脱敏语义：
// 1) 保存真实 webhook 后，Get 仅返回掩码 URL；2) 提交掩码形态保持原配置；
// 3) 提交明文 http 被拒绝；4) secret 留空沿隐藏原值
func TestNotificationSettingsMasking(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()

	// 清理本用例配置
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyNotifications).Delete(&model.SystemSetting{})
	})

	const realURL = "https://oapi.dingtalk.com/robot/send?access_token=real-secret-token"
	const maskedURL = "https://oapi.dingtalk.com/robot/send?access_token=******"
	const secret = "SEC9999"

	// 首次保存：真实 URL + secret
	saved, err := svc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:            true,
		DingTalkWebhookURL: realURL,
		DingTalkSecret:     secret,
	})
	if err != nil {
		t.Fatalf("保存通知配置失败: %v", err)
	}
	if saved.DingTalkWebhookURL != maskedURL {
		t.Fatalf("回显应为掩码 URL，实际 %q", saved.DingTalkWebhookURL)
	}
	if strings.Contains(saved.DingTalkWebhookURL, "real-secret-token") {
		t.Fatal("回显泄露真实 token")
	}
	if saved.DingTalkSecret != "" || !saved.DingTalkSecretSet {
		t.Fatalf("secret 应脱敏并以 *_set 标记: %+v", saved)
	}

	// 提交掩码形态（前端原样回传）+ secret 留空：应保持原 URL 与 secret
	updated, err := svc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:            true,
		DingTalkWebhookURL: maskedURL,
		DingTalkSecret:     "",
	})
	if err != nil {
		t.Fatalf("提交掩码 URL 应合法: %v", err)
	}
	if updated.DingTalkWebhookURL != maskedURL {
		t.Fatalf("掩码提交后回显应仍为掩码 URL，实际 %q", updated.DingTalkWebhookURL)
	}
	if !updated.DingTalkSecretSet {
		t.Fatal("掩码提交后原 secret 应被沿用（*_set 为 true）")
	}
	stored, err := svc.loadNotificationSettings(ctx)
	if err != nil {
		t.Fatalf("读取库中配置失败: %v", err)
	}
	if stored.DingTalkWebhookURL != realURL {
		t.Fatalf("库中 URL 应保持原值，实际 %q", stored.DingTalkWebhookURL)
	}
	if stored.DingTalkSecret != secret {
		t.Fatalf("库中 secret 应保持原值，实际被覆盖为 %q", stored.DingTalkSecret)
	}

	// 明文 http 拒绝保存
	if _, err := svc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:            true,
		DingTalkWebhookURL: "http://oapi.dingtalk.com/robot/send?access_token=x",
	}); err == nil {
		t.Fatal("明文 http webhook 应被拒绝")
	} else if !isValidationErr(err) {
		t.Fatalf("明文 http 应返回参数校验错误（400），实际 %v", err)
	}

	// URL 保持不变 + secret 留空 → 沿用旧 secret（原有语义不被掩码逻辑破坏）
	kept, err := svc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:            true,
		DingTalkWebhookURL: realURL,
		DingTalkSecret:     "",
	})
	if err != nil {
		t.Fatalf("URL 未变 + secret 留空应保存成功: %v", err)
	}
	if !kept.DingTalkSecretSet {
		t.Fatal("URL 未变时 secret 应沿用")
	}
	stored2, err := svc.loadNotificationSettings(ctx)
	if err != nil {
		t.Fatalf("读取库中配置失败: %v", err)
	}
	if stored2.DingTalkSecret != secret {
		t.Fatalf("沿用后库中 secret 应不变，实际 %q", stored2.DingTalkSecret)
	}
}

func isValidationErr(err error) bool {
	if appErr, ok := err.(*errx.AppError); ok {
		return appErr.HTTPStatus == 400
	}
	return false
}

// TestGetNotificationSettingsMasksAllChannels 三个渠道的 URL 均被掩码
func TestGetNotificationSettingsMasksAllChannels(t *testing.T) {
	db := testServiceDB(t)
	svc := newSettingServiceForTest(t)
	ctx := context.Background()
	t.Cleanup(func() {
		db.Unscoped().Where("key = ?", model.SettingKeyNotifications).Delete(&model.SystemSetting{})
	})

	if _, err := svc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:            true,
		DingTalkWebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=ding-secret",
		FeishuWebhookURL:   "https://open.feishu.cn/open-apis/bot/v2/hook/feishu-uuid",
		WecomWebhookURL:    "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=wecom-key",
	}); err != nil {
		t.Fatalf("保存失败: %v", err)
	}

	got, err := svc.GetNotificationSettings(ctx)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !strings.HasSuffix(got.DingTalkWebhookURL, "access_token=******") {
		t.Fatalf("钉钉 URL 未掩码: %q", got.DingTalkWebhookURL)
	}
	if !strings.Contains(got.FeishuWebhookURL, "feishu-uuid") {
		t.Fatalf("飞书 webhook 无敏感 query 参数应原样回显: %q", got.FeishuWebhookURL)
	}
	if !strings.HasSuffix(got.WecomWebhookURL, "key=******") {
		t.Fatalf("企业微信 URL 未掩码: %q", got.WecomWebhookURL)
	}
}
