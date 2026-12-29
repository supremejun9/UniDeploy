package config

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/pkg/crypto"
)

func TestAlpineImageConfig(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("ALPINE_IMAGE", "")
	cfg := Load()
	if cfg.Build.AlpineImage != "alpine:3.20" {
		t.Fatalf("默认任务镜像不符: %s", cfg.Build.AlpineImage)
	}

	t.Setenv("ALPINE_IMAGE", "registry.example.test/tasks/alpine:custom")
	cfg = Load()
	if cfg.Build.AlpineImage != "registry.example.test/tasks/alpine:custom" {
		t.Fatalf("环境变量覆盖未生效: %s", cfg.Build.AlpineImage)
	}
}

func TestBuildkitImageConfig(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("BUILDKIT_IMAGE", "")
	cfg := Load()
	if cfg.Build.BuildkitImage != "moby/buildkit:buildx-stable-1-rootless" {
		t.Fatalf("默认构建镜像不符: %s", cfg.Build.BuildkitImage)
	}

	t.Setenv("BUILDKIT_IMAGE", "registry.example.test/tasks/buildkit:custom")
	cfg = Load()
	if cfg.Build.BuildkitImage != "registry.example.test/tasks/buildkit:custom" {
		t.Fatalf("环境变量覆盖未生效: %s", cfg.Build.BuildkitImage)
	}
}

func TestGitCloneImageConfig(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("GIT_CLONE_IMAGE", "")
	cfg := Load()
	if cfg.Build.GitCloneImage != "alpine/git:latest" {
		t.Fatalf("默认克隆镜像不符: %s", cfg.Build.GitCloneImage)
	}

	t.Setenv("GIT_CLONE_IMAGE", "registry.example.test/tasks/git-curl:custom")
	cfg = Load()
	if cfg.Build.GitCloneImage != "registry.example.test/tasks/git-curl:custom" {
		t.Fatalf("环境变量覆盖未生效: %s", cfg.Build.GitCloneImage)
	}
}

func TestBuildkitModeAndCORSOriginsTrim(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("BUILDKIT_MODE", "")
	t.Setenv("BUILDKIT_DAEMON_ADDR", "")
	t.Setenv("CORS_ORIGINS", "https://console.example.com/, http://localhost:5173/// ")
	cfg := Load()
	if cfg.Build.BuildkitMode != "job" || cfg.Build.BuildkitDaemonAddr != "" {
		t.Fatalf("默认 BUILDKIT_MODE 应为 job 且地址为空: %+v", cfg.Build)
	}
	if len(cfg.Server.CORSOrigins) != 2 ||
		cfg.Server.CORSOrigins[0] != "https://console.example.com" ||
		cfg.Server.CORSOrigins[1] != "http://localhost:5173" {
		t.Fatalf("CORS_ORIGINS 应自动修剪末尾斜杠: %+v", cfg.Server.CORSOrigins)
	}

	t.Setenv("BUILDKIT_MODE", "DAEMON")
	t.Setenv("BUILDKIT_DAEMON_ADDR", "tcp://buildkitd.unideploy-builds.svc:1234")
	cfg = Load()
	if cfg.Build.BuildkitMode != "daemon" || cfg.Build.BuildkitDaemonAddr != "tcp://buildkitd.unideploy-builds.svc:1234" {
		t.Fatalf("BUILDKIT_MODE/BUILDKIT_DAEMON_ADDR 解析不符: %+v", cfg.Build)
	}
}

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
	t.Run("通知关闭时占位 URL 放行", func(t *testing.T) {
		// k8s secrets.yaml 原样 apply：provider=none + 占位 webhook，release 启动不得被阻断
		cfg := &Config{Notify: NotifyConfig{
			Provider:           "none",
			DingTalkWebhookURL: "<placeholder-dingtalk-webhook-url>",
			DingTalkSecret:     "<placeholder-dingtalk-secret>",
			FeishuWebhookURL:   "<placeholder-feishu-webhook-url>",
			FeishuSecret:       "<placeholder-feishu-secret>",
		}}
		if err := ValidateNotifyWebhookURLs(cfg); err != nil {
			t.Fatalf("provider=none 的占位 webhook 不应阻断启动: %v", err)
		}
	})
	t.Run("占位值按未配置跳过（provider 开启）", func(t *testing.T) {
		cfg := &Config{Notify: NotifyConfig{
			Provider:           "dingtalk",
			DingTalkWebhookURL: "<placeholder-dingtalk-webhook-url>",
			FeishuWebhookURL:   "<placeholder-feishu-webhook-url>",
		}}
		if err := ValidateNotifyWebhookURLs(cfg); err != nil {
			t.Fatalf("占位 webhook 应按未配置跳过: %v", err)
		}
	})
	t.Run("通知开启时真实 http 仍拒绝", func(t *testing.T) {
		cfg := &Config{Notify: NotifyConfig{
			Provider:           "dingtalk",
			DingTalkWebhookURL: "http://oapi.dingtalk.com/robot/send?access_token=abc",
		}}
		if err := ValidateNotifyWebhookURLs(cfg); err == nil {
			t.Fatal("通知开启时明文 http webhook 仍应被拒绝")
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

// 制品存储 s3 后端：release 缺 S3 连接配置必须拒绝启动（缺失会静默降级、
// 制品功能不可用仅剩一条 Warn）；齐备放行；backend=local 不校验
func TestValidateArtifactS3Backend(t *testing.T) {
	base := func(backend string) *Config {
		return &Config{
			Server:   ServerConfig{Mode: "release"},
			Artifact: ArtifactConfig{StorageBackend: backend},
			S3:       S3Config{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk"},
		}
	}
	t.Run("缺 endpoint 拒绝", func(t *testing.T) {
		cfg := base("s3")
		cfg.S3.Endpoint = ""
		err := cfg.ValidateArtifactS3Backend()
		if err == nil || !strings.Contains(err.Error(), "S3_ENDPOINT") {
			t.Fatalf("缺少 S3_ENDPOINT 应拒绝并报出变量名，实际: %v", err)
		}
	})
	t.Run("缺 access key 拒绝", func(t *testing.T) {
		cfg := base("s3")
		cfg.S3.AccessKey = " "
		err := cfg.ValidateArtifactS3Backend()
		if err == nil || !strings.Contains(err.Error(), "S3_ACCESS_KEY") {
			t.Fatalf("缺少 S3_ACCESS_KEY 应拒绝并报出变量名，实际: %v", err)
		}
	})
	t.Run("缺 secret key 拒绝", func(t *testing.T) {
		cfg := base("s3")
		cfg.S3.SecretKey = ""
		err := cfg.ValidateArtifactS3Backend()
		if err == nil || !strings.Contains(err.Error(), "S3_SECRET_KEY") {
			t.Fatalf("缺少 S3_SECRET_KEY 应拒绝并报出变量名，实际: %v", err)
		}
	})
	t.Run("齐备放行", func(t *testing.T) {
		if err := base("s3").ValidateArtifactS3Backend(); err != nil {
			t.Fatalf("S3 配置齐备应放行: %v", err)
		}
	})
	t.Run("backend=local 不校验", func(t *testing.T) {
		cfg := base("local")
		cfg.S3 = S3Config{}
		if err := cfg.ValidateArtifactS3Backend(); err != nil {
			t.Fatalf("backend=local 不依赖 S3，不应校验: %v", err)
		}
	})
	t.Run("backend 大小写不敏感", func(t *testing.T) {
		if err := base("S3").ValidateArtifactS3Backend(); err != nil {
			t.Fatalf("ARTIFACT_STORAGE_BACKEND 大小写不敏感: %v", err)
		}
	})
	t.Run("dev 模式不校验（调用方责任，降级合法）", func(t *testing.T) {
		cfg := base("s3")
		cfg.Server.Mode = "debug"
		cfg.S3 = S3Config{}
		if cfg.IsRelease() {
			t.Fatal("dev 模式 IsRelease 应为 false（validate() 据此跳过校验）")
		}
	})
}

// DSN 追加 sslrootcert：verify-full 依赖 CA 校验服务器证书链与主机名；
// 空值不得出现在 DSN 中（require 模式不校验证书）；
// 路径单引号包裹并转义内嵌引号/反斜杠——DSN 空格分隔 key=value，
// 裸拼接可借"值内空格 + 重复 key 后者生效"注入 sslmode=disable 降级 TLS
func TestDSNSSLRootCert(t *testing.T) {
	withCA := &Config{Database: DatabaseConfig{
		Host: "postgres", Port: "5432", User: "unideploy", Password: "pw",
		Name: "unideploy", SSLMode: "verify-full", SSLRootCert: "/etc/ssl/db-ca.crt",
	}}
	want := "host=postgres port=5432 user=unideploy password='pw' dbname=unideploy sslmode=verify-full TimeZone=UTC sslrootcert='/etc/ssl/db-ca.crt'"
	if got := DSN(withCA); got != want {
		t.Fatalf("DSN 应追加 sslrootcert：\n got  %s\n want %s", got, want)
	}
	evil := &Config{Database: DatabaseConfig{
		Host: "postgres", Port: "5432", User: "unideploy", Password: "pw",
		Name: "unideploy", SSLMode: "verify-full", SSLRootCert: `/x sslmode=disable`,
	}}
	got := DSN(evil)
	if !strings.Contains(got, `sslrootcert='/x sslmode=disable'`) {
		t.Fatalf("含空格路径应整体引号包裹（防参数注入）: %s", got)
	}
	// password 与 sslrootcert 各自引号包裹：共 4 个引号，恶意值都闭合在引号内
	if !strings.HasSuffix(got, `'`) || strings.Count(got, `'`) != 4 {
		t.Fatalf("恶意路径必须完整闭合在引号内，不得终止引号后追加参数: %s", got)
	}
	withQuote := &Config{Database: DatabaseConfig{
		Host: "postgres", Port: "5432", User: "unideploy", Password: "pw",
		Name: "unideploy", SSLMode: "verify-full", SSLRootCert: `/ca'rt.crt`,
	}}
	if got := DSN(withQuote); !strings.Contains(got, `sslrootcert='/ca\'rt.crt'`) {
		t.Fatalf("内嵌单引号应转义: %s", got)
	}
	// 密码同样引号包裹+转义：含空格/引号的密码既会解析失败，也可注入 sslmode 降级 TLS
	evilPwd := &Config{Database: DatabaseConfig{
		Host: "postgres", Port: "5432", User: "unideploy", Password: `p'w sslmode=disable`,
		Name: "unideploy", SSLMode: "verify-full",
	}}
	gotPwd := DSN(evilPwd)
	if !strings.Contains(gotPwd, `password='p\'w sslmode=disable'`) {
		t.Fatalf("恶意密码必须整体闭合在引号内且转义内嵌引号: %s", gotPwd)
	}
	if !strings.Contains(gotPwd, " sslmode=verify-full TimeZone=UTC") {
		t.Fatalf("密码注入不得覆盖真实 sslmode 参数（密码值已闭合并转义于引号内）: %s", gotPwd)
	}
	withoutCA := &Config{Database: DatabaseConfig{
		Host: "postgres", Port: "5432", User: "unideploy", Password: "pw",
		Name: "unideploy", SSLMode: "require",
	}}
	if got := DSN(withoutCA); strings.Contains(got, "sslrootcert") {
		t.Fatalf("SSLRootCert 为空时 DSN 不应包含 sslrootcert: %s", got)
	}
}

// OAuth2 issuer：显式 OAUTH2_ISSUER 优先（保留路径，如 Keycloak realm）；
// 未配置时取 AuthURL 的 scheme://host；scheme/host 小写、去尾斜杠
func TestOAuth2EffectiveIssuer(t *testing.T) {
	cases := []struct {
		name, issuer, authURL, want string
	}{
		{"显式 issuer 去尾斜杠并小写 host", "HTTPS://SSO.Example.com/realms/Corp/", "https://other/auth", "https://sso.example.com/realms/Corp"},
		{"回退 AuthURL 只取 scheme://host", "", "https://IdP.example.com:8443/realms/x/protocol/openid-connect/auth", "https://idp.example.com:8443"},
		{"空白 issuer 视为未配置", "   ", "http://127.0.0.1:9000/auth", "http://127.0.0.1:9000"},
		{"去掉 https 默认端口", "https://sso.example.com:443/realms/corp", "", "https://sso.example.com/realms/corp"},
		{"去掉 http 默认端口", "", "http://IdP.local:80/auth", "http://idp.local"},
		{"非默认端口保留", "https://sso.example.com:80/x", "", "https://sso.example.com:80/x"},
		{"无法解析返回空串", "", "not-a-url", ""},
		{"均为空返回空串", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := OAuth2Config{Issuer: tc.issuer, AuthURL: tc.authURL}.EffectiveIssuer()
			if got != tc.want {
				t.Fatalf("EffectiveIssuer()=%q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestValidateOAuth2Issuer(t *testing.T) {
	base := func(mode, issuer string) *Config {
		c := &Config{}
		c.Server.Mode = mode
		c.OAuth2 = OAuth2Config{Enabled: true, AuthURL: "https://sso.example.com/auth", Issuer: issuer}
		return c
	}
	if err := base("release", "").ValidateOAuth2Issuer(); err == nil {
		t.Fatal("release 未配置 OAUTH2_ISSUER 应拒绝启动")
	}
	if err := base("release", "https://sso.example.com/realms/corp").ValidateOAuth2Issuer(); err != nil {
		t.Fatalf("release 显式配置应放行: %v", err)
	}
	if err := base("debug", "").ValidateOAuth2Issuer(); err != nil {
		t.Fatalf("dev 回退 AuthURL 应放行: %v", err)
	}
	disabled := base("release", "")
	disabled.OAuth2.Enabled = false
	if err := disabled.ValidateOAuth2Issuer(); err != nil {
		t.Fatalf("未启用 OAuth2 不校验: %v", err)
	}
}

// 数据库连接安全（生产就绪第 20 项）：release 拒绝非强制加密 sslmode、
// verify-* 缺 CA、弱默认库口令；dev 保持宽松
func TestValidateDatabaseSecurity(t *testing.T) {
	base := func() *Config {
		return &Config{
			Server:   ServerConfig{Mode: "release"},
			Database: DatabaseConfig{SSLMode: "require", Password: "S3cure-db-pass-9f1c"},
		}
	}
	if err := base().ValidateDatabaseSecurity(); err != nil {
		t.Fatalf("require + 强口令应放行: %v", err)
	}
	for _, mode := range []string{"disable", "allow", "prefer", "", "bogus"} {
		cfg := base()
		cfg.Database.SSLMode = mode
		if err := cfg.ValidateDatabaseSecurity(); err == nil {
			t.Errorf("release 下 DB_SSLMODE=%q 应拒绝", mode)
		}
	}
	cfg := base()
	cfg.Database.SSLMode = "verify-full"
	if err := cfg.ValidateDatabaseSecurity(); err == nil || !strings.Contains(err.Error(), "DB_SSLROOT_CERT") {
		t.Fatalf("verify-full 缺 CA 应拒绝并提示 DB_SSLROOT_CERT，实际: %v", err)
	}
	cfg.Database.SSLRootCert = "/etc/ssl/db-ca.crt"
	if err := cfg.ValidateDatabaseSecurity(); err != nil {
		t.Fatalf("verify-full + CA 应放行: %v", err)
	}
	for _, pw := range []string{"", "unideploy", "change-me-strong-password", "<placeholder-postgres-password>"} {
		cfg := base()
		cfg.Database.Password = pw
		if err := cfg.ValidateDatabaseSecurity(); err == nil {
			t.Errorf("release 下弱/占位 DB_PASSWORD %q 应拒绝", pw)
		}
	}
	dev := base()
	dev.Server.Mode = "debug"
	dev.Database.SSLMode = "disable"
	dev.Database.Password = "unideploy"
	if err := dev.ValidateDatabaseSecurity(); err != nil {
		t.Fatalf("dev 模式应放行: %v", err)
	}
}

// S3 凭据（生产就绪第 20 项）：release 启用对象存储时拒绝默认/占位值
func TestValidateS3Credentials(t *testing.T) {
	base := func() *Config {
		return &Config{
			Server:   ServerConfig{Mode: "release"},
			Artifact: ArtifactConfig{StorageBackend: "s3"},
			S3:       S3Config{Endpoint: "minio:9000", AccessKey: "AKIA-uuid-7f3a", SecretKey: "9f2c8e1d4a6b0c3e5f7a"},
		}
	}
	if err := base().ValidateS3Credentials(); err != nil {
		t.Fatalf("强凭据应放行: %v", err)
	}
	for _, weak := range []struct{ key, secret string }{
		{"unideploy", "9f2c8e1d4a6b0c3e5f7a"},
		{"AKIA-uuid-7f3a", "minioadmin"},
		{"", "9f2c8e1d4a6b0c3e5f7a"},
		{"<placeholder-access-key>", "9f2c8e1d4a6b0c3e5f7a"},
	} {
		cfg := base()
		cfg.S3.AccessKey, cfg.S3.SecretKey = weak.key, weak.secret
		if err := cfg.ValidateS3Credentials(); err == nil {
			t.Errorf("release 下 S3 弱凭据 %+v 应拒绝", weak)
		}
	}
	local := base()
	local.Artifact.StorageBackend = "local"
	local.S3 = S3Config{}
	if err := local.ValidateS3Credentials(); err != nil {
		t.Fatalf("未启用 S3 应跳过: %v", err)
	}
	workspaceOnly := base()
	workspaceOnly.Artifact.StorageBackend = "local"
	workspaceOnly.S3.AccessKey = "unideploy"
	if err := workspaceOnly.ValidateS3Credentials(); err == nil {
		t.Fatal("仅工作区使用 S3（配置了 endpoint）时弱凭据也应拒绝")
	}
	dev := base()
	dev.Server.Mode = "debug"
	dev.S3.AccessKey = "unideploy"
	if err := dev.ValidateS3Credentials(); err != nil {
		t.Fatalf("dev 模式应放行: %v", err)
	}
}

// JWT_SECRET 占位符回归：文档示例 change-me-... 43 字节可过 HS256 长度门槛，
// release 模式必须被 checkStrongSecret 拒绝（validate() 接线覆盖）
func TestCheckStrongSecretJWTPlaceholder(t *testing.T) {
	placeholder := "change-me-generate-with-openssl-rand-hex-32"
	if len(placeholder) < MinJWTSecretBytes {
		t.Fatalf("占位符样例应长于最小门槛，否则用例失真")
	}
	if err := checkStrongSecret("JWT_SECRET", placeholder); err == nil {
		t.Fatalf("占位符应被拒绝")
	}
	if err := checkStrongSecret("JWT_SECRET", "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"); err != nil {
		t.Fatalf("强随机密钥不应被拒绝: %v", err)
	}
}

func TestRegistryAllowPrivateEndpointsDefault(t *testing.T) {
	t.Setenv("REGISTRY_ALLOW_PRIVATE_ENDPOINTS", "")
	t.Setenv("APP_MODE", "debug")
	if !Load().Registry.AllowPrivateEndpoints {
		t.Fatal("debug 模式默认应放行内网仓库端点")
	}
	// release 模式 Load 会执行完整启动校验，先补齐必需强凭据
	t.Setenv("JWT_SECRET", strings.Repeat("a1", 32))
	t.Setenv("INIT_ADMIN_PASSWORD", "Str0ng-Adm1n-Pass!")
	t.Setenv("DB_PASSWORD", "Str0ng-Db-Pass!")
	t.Setenv("METRICS_TOKEN", strings.Repeat("b2", 16))
	t.Setenv("SECRET_ENCRYPT_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("APP_MODE", "release")
	if Load().Registry.AllowPrivateEndpoints {
		t.Fatal("release 模式默认应拒绝内网仓库端点（SSRF 防线）")
	}
	t.Setenv("REGISTRY_ALLOW_PRIVATE_ENDPOINTS", "1")
	if !Load().Registry.AllowPrivateEndpoints {
		t.Fatal("显式 REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1 应放行")
	}
}

func TestTrustedProxiesConfig(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("TRUSTED_PROXIES", "")
	if got := Load().Server.TrustedProxies; len(got) != 0 {
		t.Fatalf("默认不应信任任何代理头: %v", got)
	}
	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8, 172.16.1.5")
	got := Load().Server.TrustedProxies
	if len(got) != 2 || got[0] != "10.0.0.0/8" || got[1] != "172.16.1.5" {
		t.Fatalf("TRUSTED_PROXIES 解析不符: %v", got)
	}
}

func TestExternalMiddlewareConfigFields(t *testing.T) {
	t.Setenv("APP_MODE", "debug")
	t.Setenv("S3_REGION", "")
	t.Setenv("S3_BUCKET_LOOKUP", "")
	t.Setenv("S3_EXTERNAL", "")
	t.Setenv("S3_SKIP_MAKE_BUCKET", "")
	t.Setenv("REDIS_USERNAME", "")
	t.Setenv("REDIS_TLS_ENABLED", "")
	t.Setenv("DB_EXTERNAL", "")
	t.Setenv("DB_ALLOW_INSECURE_SSL", "")

	def := Load()
	if def.S3.Region != "us-east-1" || def.S3.BucketLookup != "auto" || def.S3.External || def.S3.SkipMakeBucket {
		t.Fatalf("S3 默认配置不符: %+v", def.S3)
	}
	if def.Redis.Username != "" || def.Redis.TLSEnabled {
		t.Fatalf("Redis 默认配置不符: %+v", def.Redis)
	}
	if def.Database.External || def.Database.AllowInsecureSSL {
		t.Fatalf("DB 默认配置不符: %+v", def.Database)
	}

	t.Setenv("S3_REGION", "cn-hangzhou")
	t.Setenv("S3_BUCKET_LOOKUP", "DNS")
	t.Setenv("S3_EXTERNAL", "true")
	t.Setenv("REDIS_USERNAME", "acl-user")
	t.Setenv("REDIS_TLS_ENABLED", "true")
	t.Setenv("DB_EXTERNAL", "true")
	t.Setenv("DB_ALLOW_INSECURE_SSL", "true")

	ext := Load()
	if ext.S3.Region != "cn-hangzhou" || ext.S3.BucketLookup != "dns" || !ext.S3.External || !ext.S3.SkipMakeBucket {
		t.Fatalf("S3 外置配置解析不符: %+v", ext.S3)
	}
	if ext.Redis.Username != "acl-user" || !ext.Redis.TLSEnabled {
		t.Fatalf("Redis 外置配置解析不符: %+v", ext.Redis)
	}
	if !ext.Database.External || !ext.Database.AllowInsecureSSL {
		t.Fatalf("DB 外置配置解析不符: %+v", ext.Database)
	}

	t.Setenv("S3_SKIP_MAKE_BUCKET", "false")
	if Load().S3.SkipMakeBucket {
		t.Fatal("显式 S3_SKIP_MAKE_BUCKET=false 应优先于 S3_EXTERNAL 默认值")
	}

	badLookup := &Config{S3: S3Config{BucketLookup: "invalid-style"}}
	if err := badLookup.ValidateS3BucketLookup(); err == nil {
		t.Fatal("非法 S3_BUCKET_LOOKUP 应返回校验错误")
	}

	builtinInsecure := &Config{
		Server:   ServerConfig{Mode: "release"},
		Database: DatabaseConfig{SSLMode: "disable", External: false, AllowInsecureSSL: true, Password: "strong-random-db-password-123"},
	}
	if err := builtinInsecure.ValidateDatabaseSecurity(); err == nil {
		t.Fatal("内置数据库在 release 模式下绝不允许 sslmode=disable")
	}

	extInsecure := &Config{
		Server:   ServerConfig{Mode: "release"},
		Database: DatabaseConfig{SSLMode: "disable", External: true, AllowInsecureSSL: true, Password: "strong-random-db-password-123"},
	}
	if err := extInsecure.ValidateDatabaseSecurity(); err != nil {
		t.Fatalf("外置数据库显式 AllowInsecureSSL=true 应放行: %v", err)
	}
	extWeakPass := *extInsecure
	extWeakPass.Database.Password = "unideploy"
	if err := extWeakPass.ValidateDatabaseSecurity(); err == nil {
		t.Fatal("外置数据库放行非 TLS 时仍须拦截弱默认密码")
	}
}

func TestCookieSecureConfig(t *testing.T) {
	t.Setenv("APP_MODE", "debug")

	t.Setenv("COOKIE_SECURE", "")
	if cfg := Load(); cfg.Server.CookieSecure != nil {
		t.Fatalf("未设置 COOKIE_SECURE 时应为 nil（交由请求动态判定），实际 %v", *cfg.Server.CookieSecure)
	}

	t.Setenv("COOKIE_SECURE", "true")
	if cfg := Load(); cfg.Server.CookieSecure == nil || !*cfg.Server.CookieSecure {
		t.Fatalf("COOKIE_SECURE=true 应解析为 true，实际 %v", cfg.Server.CookieSecure)
	}

	t.Setenv("COOKIE_SECURE", "false")
	if cfg := Load(); cfg.Server.CookieSecure == nil || *cfg.Server.CookieSecure {
		t.Fatalf("COOKIE_SECURE=false 应解析为 false，实际 %v", cfg.Server.CookieSecure)
	}
}
