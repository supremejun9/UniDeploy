package config

import "testing"

// JWT 签名密钥强度校验：HS256 下短密钥可被离线爆破，
// release 模式据此拒绝启动（ValidateJWTSecret 只负责强度判定）
func TestValidateJWTSecret(t *testing.T) {
	t.Run("短密钥返回错误", func(t *testing.T) {
		cfg := &Config{JWT: JWTConfig{Secret: "abc"}}
		if err := cfg.ValidateJWTSecret(); err == nil {
			t.Fatal("3 字节密钥应返回强度错误")
		}
	})
	t.Run("31 字节密钥返回错误", func(t *testing.T) {
		cfg := &Config{JWT: JWTConfig{Secret: "0123456789012345678901234567890"}}
		if err := cfg.ValidateJWTSecret(); err == nil {
			t.Fatal("31 字节密钥应返回强度错误")
		}
	})
	t.Run("32 字节密钥通过", func(t *testing.T) {
		cfg := &Config{JWT: JWTConfig{Secret: "01234567890123456789012345678901"}}
		if err := cfg.ValidateJWTSecret(); err != nil {
			t.Fatalf("32 字节密钥应通过，实际 %v", err)
		}
	})
	t.Run("长密钥通过", func(t *testing.T) {
		cfg := &Config{JWT: JWTConfig{Secret: "unideploy-integration-test-secret-0123456789-abcdefghij"}}
		if err := cfg.ValidateJWTSecret(); err != nil {
			t.Fatalf("长密钥应通过，实际 %v", err)
		}
	})
}

// DB SSL 模式解析：release 且用户未显式指定时强制 require（防生产连接明文传输）
func TestResolveDBSSLMode(t *testing.T) {
	cases := []struct {
		name     string
		explicit string
		release  bool
		want     string
	}{
		{"release 未指定强制 require", "", true, "require"},
		{"开发未指定保持 disable", "", false, "disable"},
		{"显式指定优先于默认（release verify-full）", "verify-full", true, "verify-full"},
		{"显式指定优先于默认（开发 disable）", "disable", false, "disable"},
		{"显式值含空白被修剪", " require ", true, "require"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveDBSSLMode(tc.explicit, tc.release); got != tc.want {
				t.Fatalf("期望 %q，实际 %q", tc.want, got)
			}
		})
	}
}

// 通知机器人回调必须 https：webhook URL 携带 access_token/secret 凭证，
// 明文 http 会把凭证暴露在传输路径
func TestValidateNotifyWebhookURLs(t *testing.T) {
	t.Run("https 配置通过", func(t *testing.T) {
		cfg := &Config{Notify: NotifyConfig{
			DingTalkWebhookURL: "https://oapi.dingtalk.com/robot/send?access_token=abc",
			FeishuWebhookURL:   "https://open.feishu.cn/open-apis/bot/v2/hook/xxx",
		}}
		if err := ValidateNotifyWebhookURLs(cfg); err != nil {
			t.Fatalf("https webhook 应通过: %v", err)
		}
	})
	t.Run("钉钉明文 http 拒绝", func(t *testing.T) {
		cfg := &Config{Notify: NotifyConfig{DingTalkWebhookURL: "http://oapi.dingtalk.com/robot/send?access_token=abc"}}
		if err := ValidateNotifyWebhookURLs(cfg); err == nil {
			t.Fatal("明文 http webhook 应被拒绝")
		}
	})
	t.Run("飞书明文 http 拒绝", func(t *testing.T) {
		cfg := &Config{Notify: NotifyConfig{FeishuWebhookURL: "http://open.feishu.cn/hook/xxx"}}
		if err := ValidateNotifyWebhookURLs(cfg); err == nil {
			t.Fatal("飞书明文 http webhook 应被拒绝")
		}
	})
	t.Run("空配置通过", func(t *testing.T) {
		if err := ValidateNotifyWebhookURLs(&Config{}); err != nil {
			t.Fatalf("未配置 webhook 不应报错: %v", err)
		}
	})
}
