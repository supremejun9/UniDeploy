package config

import (
	"encoding/base64"
	"testing"

	"github.com/unideploy/unideploy/pkg/crypto"
)

func TestDatabaseMigrationDefaults(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("DB_AUTO_MIGRATE", "")
	t.Setenv("DB_MIGRATE_ENABLED", "")
	cfg := Load()
	if cfg.Database.AutoMigrate || !cfg.Database.MigrateEnabled {
		t.Fatalf("启动应默认使用 SQL 迁移: %+v", cfg.Database)
	}
}

func TestValidateDatabaseMigration(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := &Config{Database: DatabaseConfig{AutoMigrate: true, MigrateEnabled: enabled}}
		if err := cfg.ValidateDatabaseMigration(); err == nil {
			t.Fatal("运行时不得启用 AutoMigrate")
		}
	}
	cfg := &Config{Database: DatabaseConfig{MigrateEnabled: true}}
	if err := cfg.ValidateDatabaseMigration(); err != nil {
		t.Fatal(err)
	}
}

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

// SECRET_ENCRYPT_KEY 校验：release 缺失拒绝启动（防环境密钥明文落库）；
// 格式非法（解码后非 32 字节）两种模式都拒绝，与启动时 crypto.Init 同规则
func TestCheckEncryptKey(t *testing.T) {
	validBase64 := base64.StdEncoding.EncodeToString(make([]byte, 32))
	validRaw := "01234567890123456789012345678901"
	// .env.example 曾用占位串：43 字符，base64 解码 30 字节、原文也非 32 字节
	badPlaceholder := "change-me-generate-with-openssl-rand-base64-24"

	t.Run("release 未配置返回错误", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "release"}}
		if err := cfg.checkEncryptKey(); err == nil {
			t.Fatal("release 模式缺失 SECRET_ENCRYPT_KEY 应拒绝启动")
		}
	})
	t.Run("release 错误格式返回错误", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "release"}, Security: SecurityConfig{EncryptKey: badPlaceholder}}
		if err := cfg.checkEncryptKey(); err == nil {
			t.Fatal("release 模式非法格式应拒绝启动")
		}
	})
	t.Run("release 正确格式通过", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "release"}, Security: SecurityConfig{EncryptKey: validBase64}}
		if err := cfg.checkEncryptKey(); err != nil {
			t.Fatalf("release 模式合法 base64 密钥应通过: %v", err)
		}
	})
	t.Run("dev 未配置放行", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "debug"}}
		if err := cfg.checkEncryptKey(); err != nil {
			t.Fatalf("dev 模式缺失 SECRET_ENCRYPT_KEY 应放行（明文落库 + Warn）: %v", err)
		}
	})
	t.Run("dev 错误格式返回错误", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "debug"}, Security: SecurityConfig{EncryptKey: badPlaceholder}}
		if err := cfg.checkEncryptKey(); err == nil {
			t.Fatal("dev 模式非法格式也应拒绝启动")
		}
	})
	t.Run("32 字节原文通过", func(t *testing.T) {
		cfg := &Config{Server: ServerConfig{Mode: "debug"}, Security: SecurityConfig{EncryptKey: validRaw}}
		if err := cfg.checkEncryptKey(); err != nil {
			t.Fatalf("32 字节原文应通过: %v", err)
		}
	})
}

// ValidateEncryptKey 与 crypto.Init 的解析规则必须一致：
// 启动前置校验（config）放行的密钥，运行时初始化（crypto.Init）不允许失败
func TestValidateEncryptKeyMatchesCryptoInit(t *testing.T) {
	cases := []string{
		base64.StdEncoding.EncodeToString(make([]byte, 32)), // 合法 base64(32B)
		"01234567890123456789012345678901",                  // 32 字节原文
		"short",                                             // 短串
		"change-me-generate-with-openssl-rand-base64-24",    // 旧占位串
		base64.StdEncoding.EncodeToString(make([]byte, 16)), // base64(16B)，解码后不足 32
		"line1\nline2",                                      // 含换行
	}
	for _, key := range cases {
		cfgErr := ValidateEncryptKey(key)
		initErr := crypto.Init(key)
		if (cfgErr == nil) != (initErr == nil) {
			t.Fatalf("校验结果不一致 key=%q: ValidateEncryptKey=%v, crypto.Init=%v", key, cfgErr, initErr)
		}
	}
}

// Retention 保留期配置：默认值（run 90/平台事件 30/部署 180）与 env 覆盖，
// 0 = 关闭对应表清理（leader 任务按 days<=0 跳过）
func TestRetentionConfigEnv(t *testing.T) {
	t.Run("默认值", func(t *testing.T) {
		// 置空串：getEnvInt 对空值返回默认值，避免宿主环境变量干扰断言
		t.Setenv("RETENTION_RUN_DAYS", "")
		t.Setenv("RETENTION_PLATFORM_EVENT_DAYS", "")
		t.Setenv("RETENTION_DEPLOYMENT_DAYS", "")
		cfg := Load()
		if cfg.Retention.RunDays != 90 {
			t.Fatalf("RETENTION_RUN_DAYS 默认应为 90，实际 %d", cfg.Retention.RunDays)
		}
		if cfg.Retention.PlatformEventDays != 30 {
			t.Fatalf("RETENTION_PLATFORM_EVENT_DAYS 默认应为 30，实际 %d", cfg.Retention.PlatformEventDays)
		}
		if cfg.Retention.DeploymentDays != 180 {
			t.Fatalf("RETENTION_DEPLOYMENT_DAYS 默认应为 180，实际 %d", cfg.Retention.DeploymentDays)
		}
	})
	t.Run("env 覆盖与 0 关闭", func(t *testing.T) {
		t.Setenv("RETENTION_RUN_DAYS", "7")
		t.Setenv("RETENTION_PLATFORM_EVENT_DAYS", "0")
		t.Setenv("RETENTION_DEPLOYMENT_DAYS", "365")
		cfg := Load()
		if cfg.Retention.RunDays != 7 || cfg.Retention.PlatformEventDays != 0 || cfg.Retention.DeploymentDays != 365 {
			t.Fatalf("env 覆盖未生效: %+v", cfg.Retention)
		}
	})
}

// 多副本共享原语（WS 票据/登录限流/GitOps 锁）Redis 强制化：
// release + 选主多副本未配 REDIS_ADDR 必须拒绝；单副本/开发模式放行（P0-1）
func TestValidateRedisRequirement(t *testing.T) {
	base := func(mode string) *Config {
		return &Config{Server: ServerConfig{Mode: mode}}
	}
	cases := []struct {
		name    string
		cfg     *Config
		wantErr bool
	}{
		{"release多副本未配Redis拒绝", func() *Config {
			c := base("release")
			c.Leader = LeaderConfig{Mode: "auto", Namespace: "prod"}
			return c
		}(), true},
		{"release多副本配Redis放行", func() *Config {
			c := base("release")
			c.Leader = LeaderConfig{Mode: "auto", Namespace: "prod"}
			c.Redis = RedisConfig{Addr: "redis:6379"}
			return c
		}(), false},
		{"release单副本未配Redis放行", func() *Config {
			c := base("release")
			c.Leader = LeaderConfig{Mode: "auto"}
			return c
		}(), false},
		{"release显式off未配Redis放行", func() *Config {
			c := base("release")
			c.Leader = LeaderConfig{Mode: "off", Namespace: "prod"}
			return c
		}(), false},
		{"dev多副本未配Redis放行", func() *Config {
			c := base("debug")
			c.Leader = LeaderConfig{Mode: "auto", Namespace: "dev"}
			return c
		}(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.ValidateRedisRequirement()
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v，期望 wantErr=%v", err, tc.wantErr)
			}
		})
	}

	t.Run("选主启用判定与main一致", func(t *testing.T) {
		c := base("release")
		c.Leader = LeaderConfig{Mode: "auto", Namespace: "ns"}
		if !c.IsLeaderElectionEnabled() {
			t.Fatal("auto+Namespace 应启用选主")
		}
		c.Leader.Mode = "off"
		if c.IsLeaderElectionEnabled() {
			t.Fatal("off 应禁用选主")
		}
		c.Leader.Mode = "auto"
		c.Leader.Namespace = ""
		if c.IsLeaderElectionEnabled() {
			t.Fatal("无 Namespace 不应启用选主")
		}
	})
}

// /metrics 共享令牌：release 强制配置，dev 放行（P1-6）
func TestValidateMetricsToken(t *testing.T) {
	if err := (&Config{Server: ServerConfig{Mode: "release"}}).ValidateMetricsToken(); err == nil {
		t.Fatal("release 未配置 METRICS_TOKEN 应拒绝")
	}
	if err := (&Config{Server: ServerConfig{Mode: "release"}, Security: SecurityConfig{MetricsToken: "tok"}}).ValidateMetricsToken(); err != nil {
		t.Fatalf("release 配置后应放行: %v", err)
	}
	if err := (&Config{Server: ServerConfig{Mode: "debug"}}).ValidateMetricsToken(); err != nil {
		t.Fatalf("dev 未配置应放行: %v", err)
	}
}
