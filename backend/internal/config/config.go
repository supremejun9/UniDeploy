package config

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/unideploy/unideploy/pkg/crypto"
)

type Config struct {
	Server       ServerConfig
	Database     DatabaseConfig
	JWT          JWTConfig
	Admin        AdminConfig
	OAuth2       OAuth2Config
	Security     SecurityConfig
	Log          LogConfig
	ArgoCD       ArgoCDConfig
	Registry     RegistryConfig
	Jenkins      JenkinsConfig
	Build        BuildConfig
	GitHook      GitHookConfig
	OpenCallback OpenCallbackConfig
	Notify       NotifyConfig
	Pod          PodConfig
	Deployment   DeploymentConfig
	Retention    RetentionConfig
	Redis        RedisConfig
	GitOps       GitOpsConfig
	Leader       LeaderConfig
	S3           S3Config
	Artifact     ArtifactConfig
	Features     FeaturesConfig
}

// FeaturesConfig 平台实验性/按需模块特性开关（后端与前端通过 /api/v1/features 同源消费）
type FeaturesConfig struct {
	// SSHDeployEnabled 是否开启 DAG ssh_deploy 节点新建与 /ssh/test 探测（默认 false，历史只读保留）
	SSHDeployEnabled bool
	// ArtifactsEnabled 是否在前端展示「制品管理」导航与应用「制品」Tab（默认 false，后端保留）
	ArtifactsEnabled bool
}

type ServerConfig struct {
	Port        string
	Mode        string
	CORSOrigins []string
	DocsEnabled bool
	// CookieSecure 可选覆盖会话/OAuth2 Cookie 的 Secure 属性（COOKIE_SECURE）：
	// 未设置（nil）时按请求是否 HTTPS（TLS / X-Forwarded-Proto=https / FRONTEND_URL=https://）动态判定，
	// 既保障公网 HTTPS 自动携带 Secure，又避免内网明文 HTTP Compose 出现登录 401 循环。
	CookieSecure *bool
	// TrustedProxies 可信反向代理 IP/CIDR（TRUSTED_PROXIES，逗号分隔）：
	// 仅当 TCP 对端命中时才采信 X-Forwarded-For/真实 IP 头；默认空=不信任任何代理头，
	// 防止伪造 XFF 绕过登录限流、污染审计来源 IP。部署在 LB/Nginx 之后按实际入口地址配置。
	TrustedProxies []string
}

type DatabaseConfig struct {
	Host     string
	Port     string
	User     string
	Password string
	Name     string
	SSLMode  string
	// SSLRootCert CA 证书路径（DB_SSLROOT_CERT，默认空）：
	// sslmode=verify-full 时 libpq 据此校验服务器证书链与主机名；
	// require 模式加密但不校验证书，留空即可
	SSLRootCert string
	// External 是否使用外部 PostgreSQL（DB_EXTERNAL，默认 false）
	External bool
	// AllowInsecureSSL 外置数据库（DB_EXTERNAL=true）时是否允许 disable/allow/prefer 非 TLS 连接
	// （DB_ALLOW_INSECURE_SSL，默认 false；开启后输出安全告警，内置 PG 恒禁止非 TLS）
	AllowInsecureSSL bool
	AutoMigrate      bool
	// SQL 迁移默认启用；仅由外部管理 schema 时显式关闭。
	MigrateEnabled bool
}

type JWTConfig struct {
	Secret string
	Issuer string
	TTL    time.Duration
}

type AdminConfig struct {
	Username string
	Password string
}

type OAuth2Config struct {
	Enabled      bool
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
	UserInfoURL  string
	RedirectURL  string
	Scopes       []string
	AdminGroups  []string
	FrontendURL  string
	// JITEnabled 首次登录自动开通账号：默认关闭（开放注册的 IdP 等于平台开放注册）；
	// 开启后仍受 AllowedEmailDomains 白名单约束
	JITEnabled bool
	// AllowedEmailDomains JIT 邮箱域名白名单（逗号分隔）；为空表示不限制域名
	AllowedEmailDomains []string
	// Issuer OAUTH2_ISSUER：外部身份绑定 (issuer, subject) 的 issuer 标识；
	// 为空时取 AuthURL 的 scheme://host。更换后既有绑定全部失效（需重新绑定）
	Issuer string
}

// EffectiveIssuer 规范化后的 issuer：优先 OAUTH2_ISSUER，否则取 AuthURL 的
// scheme://host；scheme/host 小写、去尾斜杠。无法解析时返回空串（调用方拒绝登录/绑定）
func (o OAuth2Config) EffectiveIssuer() string {
	raw := strings.TrimSpace(o.Issuer)
	fromAuthURL := raw == ""
	if fromAuthURL {
		raw = strings.TrimSpace(o.AuthURL)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	path := ""
	if !fromAuthURL {
		path = strings.TrimRight(u.EscapedPath(), "/")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	if (scheme == "https" && u.Port() == "443") || (scheme == "http" && u.Port() == "80") {
		host = strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	return scheme + "://" + host + path
}

// ValidateOAuth2Issuer release 模式启用 OAuth2 时必须显式配置 OAUTH2_ISSUER：
// AuthURL 回退只取 scheme://host，同主机多 realm/tenant 会得到同一 issuer，
// 切换 realm 后旧绑定仍生效（不同租户的同值 subject 串号）
func (c *Config) ValidateOAuth2Issuer() error {
	if !c.OAuth2.Enabled {
		return nil
	}
	if c.IsRelease() && strings.TrimSpace(c.OAuth2.Issuer) == "" {
		return errors.New("OAUTH2_ISSUER 必须在 release 模式下显式配置（SSO 身份按 issuer+subject 绑定，取 IdP 的 issuer 值，如 https://sso.example.com/realms/corp）")
	}
	if c.OAuth2.EffectiveIssuer() == "" {
		return errors.New("OAuth2 已启用但无法确定 issuer：请配置合法的 OAUTH2_ISSUER 或 OAUTH2_AUTH_URL（需含 scheme://host）")
	}
	return nil
}

type SecurityConfig struct {
	EncryptKey string
	// MetricsToken METRICS_TOKEN：/metrics 抓取端点的可选共享令牌（Authorization: Bearer）。
	// 配置后无凭证请求一律 401（Prometheus bearer_token 原生支持）；
	// 未配置时端点不鉴权，依赖网络层隔离（集群 CNI 不支持 NetworkPolicy 时的兜底是配置本令牌）
	MetricsToken string
	// OutboundWebhookAllowlist OUTBOUND_WEBHOOK_ALLOWLIST：出站 Webhook（流水线通知节点、
	// 钉钉/飞书/企微通知渠道、平台事件 Webhook）SSRF 防护的显式放行清单，逗号分隔，
	// 元素为 CIDR（如 10.20.0.0/16）、单个 IP 或精确主机名（不支持通配符），默认空。
	// 内网/回环/链路本地/云元数据地址在所有运行模式下默认拒绝，确需通知内网目标时
	// 按最小范围放行，不提供全局开关
	OutboundWebhookAllowlist []string
}

type LogConfig struct {
	Level string
}

type ArgoCDConfig struct {
	WebhookToken string
}

type RegistryConfig struct {
	HarborUsername    string
	HarborPassword    string
	DockerHubUsername string
	DockerHubToken    string
	// AllowPrivateEndpoints 允许仓库端点指向内网/回环地址（SSRF 白名单开关）：
	// release 模式默认拒绝（防指向内网/云元数据），内网自建 Harbor 部署经
	// REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1 显式放行；debug 模式默认放行便于本地联调
	AllowPrivateEndpoints bool
}

type JenkinsConfig struct {
	URL      string
	Username string
	APIToken string
	// WebhookToken Jenkins 回调共享令牌（Header X-UniDeploy-Token）。
	// 未配置时回调路由仍注册但一律 401（fail-closed），防止伪造构建状态
	WebhookToken string
}

// BuildConfig Native Builder（内建构建引擎）配置。
// 构建集群固定为平台所在集群（in-cluster），不读取环境表 kubeconfig；
// 本地开发经 BUILDER_KUBECONFIG 指定 kubeconfig 文件（native.Client 直接消费该环境变量）
type BuildConfig struct {
	// Namespace 构建专用命名空间（BUILD_NAMESPACE，默认 unideploy-builds）
	Namespace string
	// BuildkitImage 构建镜像（BUILDKIT_IMAGE，默认 Harbor 镜像；原默认 moby/buildkit:buildx-stable-1-rootless）
	BuildkitImage string
	// AlpineImage Shell/SSH 任务镜像（ALPINE_IMAGE，默认 Harbor alpine-ssh 变体，
	// 预装 openssh-client/sshpass，SSH Job 免在线 apk add）
	AlpineImage string
	// GitCloneImage 代码克隆镜像（GIT_CLONE_IMAGE，默认 Harbor 镜像；
	// 原 Compose 默认 unideploy/git-curl:v1，原代码默认 alpine/git:latest）
	GitCloneImage string
	// BuildkitdToml buildkitd 守护进程配置（BUILDKITD_TOML 整段注入）：
	// 私有 registry 的 http/insecure 与 mirror 配置，空则使用默认配置
	BuildkitdToml string
	// TimeoutMinutes 构建超时（分钟，BUILD_TIMEOUT_MINUTES，默认 30）：
	// 同步约束 K8s Job activeDeadlineSeconds 与平台轮询超时。
	TimeoutMinutes int
	// ResourceProfile 默认构建资源档位（BUILD_RESOURCE_PROFILE：small | medium | large，默认 medium）
	ResourceProfile string
	// CacheEnabled 是否默认开启 BuildKit 自适应远端缓存（BUILD_CACHE_ENABLED，默认 true）
	CacheEnabled bool
	// BuildkitMode 平台默认 BuildKit 执行模式（BUILDKIT_MODE：job | daemon，默认 job）
	BuildkitMode string
	// BuildkitDaemonAddr 平台默认常驻 buildkitd 守护池地址（BUILDKIT_DAEMON_ADDR，如 tcp://buildkitd.unideploy-builds.svc.cluster.local:1234）
	BuildkitDaemonAddr string
}

type GitHookConfig struct {
	Secret string
}

type OpenCallbackConfig struct {
	// Token 通用 CI 回调共享令牌（Header X-UniDeploy-Token，POST /api/v1/open/pipelines/callback）。
	// 未配置时回调路由仍注册但一律 401（fail-closed），防止第三方伪造构建状态
	Token string
}

type PodConfig struct {
	// ProdOperationsEnabled 生产环境 Pod 运维操作（日志/终端/网络探测）全局开关：
	// 默认禁用，交付平台不应默认向登录用户暴露生产 Pod shell/日志
	ProdOperationsEnabled bool
}

type DeploymentConfig struct {
	// StaleActiveDays 在途部署清理阈值（天）：超过该天数仍停留在
	// pending/running/approved 的记录由 leader 扫描器强制收敛为 failed 并发终态通知。
	// 释放存量记录对 GitOpsImage 轮询匹配字段的依赖（0=关闭清理）
	StaleActiveDays int
	// MaxInflight 部署全局并发执行上限（DEPLOYMENT_MAX_INFLIGHT，默认 10，0=不限）：
	// 进程级信号量（单副本语义），超限的受理记录在后台链排队等待执行槽位
	MaxInflight int
}

type RetentionConfig struct {
	// AuditDays 审计日志保留天数（默认 180，合规下限）
	AuditDays int
	// OutboxDays 通知终态（sent/failed）记录保留天数（默认 30）
	OutboxDays int
	// ArtifactDays 制品记录保留天数（默认 0=关闭 TTL 清理）
	ArtifactDays int
	// RunDays 终态构建运行（success/failed/aborted）保留天数（默认 90，保守取值）：
	// pipeline_run_nodes 随 run 级联删除，节点日志快照最大 256K 字符/节点，
	// 是膨胀最快的业务表之一
	RunDays int
	// PlatformEventDays 已终态平台事件（sent/failed）保留天数（默认 30）：
	// 每次部署/审批/节点状态变更均写入，增长最快的表（默认保留期最短）
	PlatformEventDays int
	// DeploymentDays 终态部署记录（含关联审批单）保留天数（默认 180）：
	// 部署历史是运维回溯与审计依据，保留期取保守值
	DeploymentDays int
	// WorkspaceDays 终态运行工作区对象（runs/<id>/ws.tar.gz）保留天数（默认 7）：
	// 成功运行终态即时回收；失败/中止保留该窗口供重试复用（source=upstream 构建
	// 依赖已成功 git_clone 节点的产出），到期由补偿 GC 回收
	WorkspaceDays int
	// 0 = 关闭对应表的清理（各字段独立生效；WorkspaceDays=0 关闭工作区补偿 GC，
	// 此时仅有成功终态的即时回收）
}

type RedisConfig struct {
	// Addr REDIS_ADDR：非空时 WS 票据、登录限流与 GitOps 分布式锁迁 Redis（多副本共享）；
	// 为空保持进程内存实现（单副本模式）。多副本部署必须配置，否则 GitOps
	// 并发写入退化为单副本语义（跨副本互斥失效）
	Addr string
	// Username REDIS_USERNAME：Redis 6+ ACL 用户名（可选，外置企业云 Redis 常用）
	Username string
	// Password REDIS_PASSWORD：Redis 认证密码（可选）
	Password string
	// DB REDIS_DB：Redis 逻辑库编号（默认 0）
	DB int
	// TLSEnabled REDIS_TLS_ENABLED：是否启用 Redis TLS 传输加密（默认 false）
	TLSEnabled bool
}

type GitOpsConfig struct {
	// LockTTL GITOPS_LOCK_TIMEOUT：分布式锁 TTL（默认 30s，须大于单次提交耗时）
	LockTTL time.Duration
}

type LeaderConfig struct {
	// Mode LEADER_ELECTION：auto（默认）= 检测到 POD_NAMESPACE 即启用选主；off = 显式禁用
	Mode string
	// Namespace POD_NAMESPACE：K8s Lease 所在命名空间，同时是多副本启用的判定依据
	Namespace string
}

// S3Config 对象存储（S3 兼容，平台自带 MinIO）：
// DAG git_clone 节点的工作区中转（clone 打包上传 → 下游构建节点下载）。
// 全部缺省时对象存储关闭，平台其余功能不受影响（git_clone 节点执行时报配置缺失）
type S3Config struct {
	// Endpoint 服务地址（S3_ENDPOINT，如 minio:9000，允许 http(s):// 前缀）
	Endpoint string
	// PresignEndpoint 预签名 URL 独立端点（S3_PRESIGN_ENDPOINT，空=Endpoint）：
	// 工作区消费方（集群内 Job/Pod）与平台不在同一网络时指向消费方可达地址
	PresignEndpoint string
	// AccessKey 访问密钥（S3_ACCESS_KEY）
	AccessKey string
	// SecretKey 私有密钥（S3_SECRET_KEY）
	SecretKey string
	// BucketWorkspace 工作区桶名（S3_BUCKET_WORKSPACE，默认 unideploy-workspace）
	BucketWorkspace string
	// BucketArtifacts 制品库桶名（S3_BUCKET_ARTIFACTS，默认 unideploy-artifacts）：
	// 独立于工作区桶，仅 ARTIFACT_STORAGE_BACKEND=s3 时使用
	BucketArtifacts string
	// Secure 是否 TLS（S3_SECURE，默认 false——compose/集群内网明文；
	// endpoint 显式带 https:// 前缀时强制 true）
	Secure bool
	// Region 对象存储区域（S3_REGION，默认 us-east-1）
	Region string
	// BucketLookup 寻址风格（S3_BUCKET_LOOKUP：auto | dns | path，默认 auto；兼容 OSS/COS Virtual-Hosted）
	BucketLookup string
	// External 是否使用外部对象存储（S3_EXTERNAL，默认 false）
	External bool
	// SkipMakeBucket 启动时是否跳过账号级 MakeBucket（S3_SKIP_MAKE_BUCKET，未显式配置时默认跟随 S3_EXTERNAL）
	SkipMakeBucket bool
}

// ArtifactConfig 制品库配置
type ArtifactConfig struct {
	// StorageBackend 制品存储后端（ARTIFACT_STORAGE_BACKEND）：
	// "local"（默认，容器内文件系统）/ "s3"（S3 兼容对象存储，多副本共享一致视图）
	StorageBackend string
}

type NotifyConfig struct {
	Provider           string        // dingtalk / feishu / none
	DingTalkWebhookURL string        // 钉钉机器人 Webhook
	DingTalkSecret     string        // 钉钉加签密钥（可选）
	FeishuWebhookURL   string        // 飞书机器人 Webhook
	FeishuSecret       string        // 飞书加签密钥（可选）
	ApprovalExpire     time.Duration // 审批超时时长
}

const (
	devJWTSecret = "unideploy-dev-secret-change-me-0123456789"
)

// MinJWTSecretBytes JWT 签名密钥最小字节数：HS256 对称签名下短密钥（如 "abc"）
// 可被离线穷举爆破，爆破后任意伪造管理员 Token
const MinJWTSecretBytes = 32

// ResolveDBSSLMode DB SSL 模式解析：release 且用户未显式指定时强制 require，
// 防止生产库连接以明文传输；开发环境保持 disable（本地库通常无 TLS）
func ResolveDBSSLMode(explicit string, release bool) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if release {
		return "require"
	}
	return "disable"
}

// ValidateNotifyWebhookURLs 通知机器人回调必须 https：
// Webhook URL 携带 access_token/secret 凭证，明文 http 会把凭证暴露在传输路径。
// 两类值不算违规：通知关闭（provider=none）时 URL 不会被使用；未替换的清单
// 占位值（<placeholder-*> 等）按未配置处理——否则 k8s secrets.yaml 原样 apply
// 的生产清单会因自带占位 URL 在 release 模式启动即崩
func ValidateNotifyWebhookURLs(cfg *Config) error {
	if cfg.Notify.Provider == "none" {
		return nil
	}
	for _, item := range []struct{ label, value string }{
		{"DINGTALK_WEBHOOK_URL", cfg.Notify.DingTalkWebhookURL},
		{"FEISHU_WEBHOOK_URL", cfg.Notify.FeishuWebhookURL},
	} {
		if strings.TrimSpace(item.value) == "" || looksLikePlaceholder(item.value) {
			continue
		}
		if !strings.HasPrefix(item.value, "https://") {
			return fmt.Errorf("%s 必须以 https:// 开头（拒绝明文 http 机器人回调，防止凭证明文传输）", item.label)
		}
	}
	return nil
}

// ValidateJWTSecret 校验 JWT secret 强度：短于 MinJWTSecretBytes 时返回 error。
// 调用方按运行模式决定拒绝启动（release）或告警放行（dev）
func (c *Config) ValidateJWTSecret() error {
	if len(c.JWT.Secret) >= MinJWTSecretBytes {
		return nil
	}
	return fmt.Errorf("JWT_SECRET 强度不足：当前 %d 字节，HS256 签名密钥要求至少 %d 字节（防离线爆破）", len(c.JWT.Secret), MinJWTSecretBytes)
}

// ValidateEncryptKey 校验已配置的 SECRET_ENCRYPT_KEY 格式：
// 解析规则复用 crypto.ParseKey（base64 解码后 32 字节，或原文 32 字节），
// 与启动时 crypto.Init 的行为严格一致；格式非法在两种运行模式下都拒绝启动
func ValidateEncryptKey(key string) error {
	if _, err := crypto.ParseKey(key); err != nil {
		return fmt.Errorf("SECRET_ENCRYPT_KEY 格式非法（须为 base64 编码的 32 字节，或 32 字符原文）: %w", err)
	}
	return nil
}

// checkEncryptKey 环境加密密钥的组合校验：
// release 未配置直接拒绝（环境密钥/kubeconfig 将明文落库）；已配置则校验格式（两模式一致拒绝）
func (c *Config) checkEncryptKey() error {
	if c.Security.EncryptKey == "" {
		if c.IsRelease() {
			return errors.New("SECRET_ENCRYPT_KEY 必须在 release 模式下显式配置（用于 AES-GCM 加密落库）")
		}
		return nil
	}
	return ValidateEncryptKey(c.Security.EncryptKey)
}

func Load() *Config {
	mode := getEnvString("APP_MODE", "debug")
	release := mode == "release"
	dbExternal := getEnvBool("DB_EXTERNAL", false, release)
	dbAllowInsecureSSL := getEnvBool("DB_ALLOW_INSECURE_SSL", false, release)
	dbSSLMode := ResolveDBSSLMode(os.Getenv("DB_SSLMODE"), release)
	if strings.TrimSpace(os.Getenv("DB_SSLMODE")) == "" && dbExternal && dbAllowInsecureSSL {
		dbSSLMode = "disable"
	}
	s3External := getEnvBool("S3_EXTERNAL", false, release)
	s3SkipMakeBucket := getEnvBool("S3_SKIP_MAKE_BUCKET", s3External, release)
	cfg := &Config{
		Server: ServerConfig{
			Port:           getEnvString("SERVER_PORT", "8080"),
			Mode:           mode,
			CORSOrigins:    trimTrailingSlashes(splitCSV(getEnvString("CORS_ORIGINS", "http://localhost:5173"))),
			DocsEnabled:    getEnvBool("SWAGGER_ENABLED", mode != "release", release),
			CookieSecure:   getEnvOptionalBool("COOKIE_SECURE", release),
			TrustedProxies: splitCSV(getEnvString("TRUSTED_PROXIES", "")),
		},
		Features: FeaturesConfig{
			SSHDeployEnabled: getEnvBool("SSH_DEPLOY_ENABLED", true, release),
			ArtifactsEnabled: getEnvBool("ARTIFACTS_ENABLED", false, release),
		},
		Database: DatabaseConfig{
			Host:             getEnvString("DB_HOST", "localhost"),
			Port:             getEnvString("DB_PORT", "5432"),
			User:             getEnvString("DB_USER", "unideploy"),
			Password:         getEnvString("DB_PASSWORD", "unideploy"),
			Name:             getEnvString("DB_NAME", "unideploy"),
			SSLMode:          dbSSLMode,
			SSLRootCert:      getEnvString("DB_SSLROOT_CERT", ""),
			External:         dbExternal,
			AllowInsecureSSL: dbAllowInsecureSSL,
			AutoMigrate:      getEnvBool("DB_AUTO_MIGRATE", false, release),
			MigrateEnabled:   getEnvBool("DB_MIGRATE_ENABLED", true, release),
		},
		JWT: JWTConfig{
			Secret: getEnvString("JWT_SECRET", ""),
			Issuer: getEnvString("JWT_ISSUER", "unideploy"),
			TTL:    getEnvDuration("JWT_TTL", 8*time.Hour, release),
		},
		Admin: AdminConfig{
			Username: getEnvString("INIT_ADMIN_USERNAME", "admin"),
			Password: getEnvString("INIT_ADMIN_PASSWORD", "admin123"),
		},
		OAuth2: OAuth2Config{
			Enabled:             getEnvBool("OAUTH2_ENABLED", false, release),
			ClientID:            getEnvString("OAUTH2_CLIENT_ID", ""),
			ClientSecret:        getEnvString("OAUTH2_CLIENT_SECRET", ""),
			AuthURL:             getEnvString("OAUTH2_AUTH_URL", ""),
			TokenURL:            getEnvString("OAUTH2_TOKEN_URL", ""),
			UserInfoURL:         getEnvString("OAUTH2_USERINFO_URL", ""),
			RedirectURL:         getEnvString("OAUTH2_REDIRECT_URL", "http://localhost:8080/api/v1/auth/oauth2/callback"),
			Scopes:              splitCSV(getEnvString("OAUTH2_SCOPES", "openid,profile,email")),
			AdminGroups:         splitCSV(getEnvString("OAUTH2_ADMIN_GROUPS", "")),
			JITEnabled:          getEnvBool("OAUTH2_JIT_ENABLED", false, release),
			AllowedEmailDomains: splitCSV(getEnvString("OAUTH2_ALLOWED_EMAIL_DOMAINS", "")),
			Issuer:              getEnvString("OAUTH2_ISSUER", ""),
			FrontendURL:         strings.TrimRight(getEnvString("FRONTEND_URL", "http://localhost:5173"), "/"),
		},
		Security: SecurityConfig{
			EncryptKey:               getEnvString("SECRET_ENCRYPT_KEY", ""),
			MetricsToken:             getEnvString("METRICS_TOKEN", ""),
			OutboundWebhookAllowlist: splitCSV(getEnvString("OUTBOUND_WEBHOOK_ALLOWLIST", "")),
		},
		Log: LogConfig{
			Level: getEnvString("LOG_LEVEL", "info"),
		},
		ArgoCD: ArgoCDConfig{
			WebhookToken: getEnvString("ARGOCD_WEBHOOK_TOKEN", ""),
		},
		Registry: RegistryConfig{
			HarborUsername:        getEnvString("REGISTRY_HARBOR_USERNAME", ""),
			HarborPassword:        getEnvString("REGISTRY_HARBOR_PASSWORD", ""),
			DockerHubUsername:     getEnvString("REGISTRY_DOCKERHUB_USERNAME", ""),
			DockerHubToken:        getEnvString("REGISTRY_DOCKERHUB_TOKEN", ""),
			AllowPrivateEndpoints: getEnvBool("REGISTRY_ALLOW_PRIVATE_ENDPOINTS", !release, release),
		},
		Jenkins: JenkinsConfig{
			URL:          strings.TrimRight(getEnvString("JENKINS_URL", ""), "/"),
			Username:     getEnvString("JENKINS_USERNAME", ""),
			APIToken:     getEnvString("JENKINS_API_TOKEN", ""),
			WebhookToken: getEnvString("JENKINS_WEBHOOK_TOKEN", ""),
		},
		Build: BuildConfig{
			Namespace:          getEnvString("BUILD_NAMESPACE", "unideploy-builds"),
			BuildkitImage:      getEnvString("BUILDKIT_IMAGE", "moby/buildkit:buildx-stable-1-rootless"),
			AlpineImage:        getEnvString("ALPINE_IMAGE", "alpine:3.20"),
			GitCloneImage:      getEnvString("GIT_CLONE_IMAGE", "alpine/git:latest"),
			BuildkitdToml:      getEnvString("BUILDKITD_TOML", ""),
			TimeoutMinutes:     getEnvInt("BUILD_TIMEOUT_MINUTES", 30, release),
			ResourceProfile:    strings.ToLower(getEnvString("BUILD_RESOURCE_PROFILE", "medium")),
			CacheEnabled:       getEnvBool("BUILD_CACHE_ENABLED", true, release),
			BuildkitMode:       strings.ToLower(getEnvString("BUILDKIT_MODE", "job")),
			BuildkitDaemonAddr: getEnvString("BUILDKIT_DAEMON_ADDR", ""),
		},
		GitHook: GitHookConfig{
			Secret: getEnvString("GIT_WEBHOOK_SECRET", ""),
		},
		OpenCallback: OpenCallbackConfig{
			Token: getEnvString("OPEN_CI_CALLBACK_TOKEN", ""),
		},
		Notify: NotifyConfig{
			Provider:           strings.ToLower(getEnvString("NOTIFICATION_PROVIDER", "none")),
			DingTalkWebhookURL: getEnvString("DINGTALK_WEBHOOK_URL", ""),
			DingTalkSecret:     getEnvString("DINGTALK_SECRET", ""),
			FeishuWebhookURL:   getEnvString("FEISHU_WEBHOOK_URL", ""),
			FeishuSecret:       getEnvString("FEISHU_SECRET", ""),
			ApprovalExpire:     getEnvDuration("APPROVAL_EXPIRE_HOURS", 48*time.Hour, release),
		},
		Pod: PodConfig{
			ProdOperationsEnabled: getEnvBool("POD_PROD_OPERATIONS_ENABLED", false, release),
		},
		Deployment: DeploymentConfig{
			StaleActiveDays: getEnvInt("DEPLOYMENT_STALE_THRESHOLD_DAYS", 7, release),
			MaxInflight:     getEnvInt("DEPLOYMENT_MAX_INFLIGHT", 10, release),
		},
		Retention: RetentionConfig{
			AuditDays:         getEnvInt("AUDIT_RETENTION_DAYS", 180, release),
			OutboxDays:        getEnvInt("OUTBOX_RETENTION_DAYS", 30, release),
			ArtifactDays:      getEnvInt("ARTIFACT_RETENTION_DAYS", 0, release),
			RunDays:           getEnvInt("RETENTION_RUN_DAYS", 90, release),
			PlatformEventDays: getEnvInt("RETENTION_PLATFORM_EVENT_DAYS", 30, release),
			DeploymentDays:    getEnvInt("RETENTION_DEPLOYMENT_DAYS", 180, release),
			WorkspaceDays:     getEnvInt("RETENTION_WORKSPACE_DAYS", 7, release),
		},
		Redis: RedisConfig{
			Addr:       getEnvString("REDIS_ADDR", ""),
			Username:   getEnvString("REDIS_USERNAME", ""),
			Password:   getEnvString("REDIS_PASSWORD", ""),
			DB:         getEnvInt("REDIS_DB", 0, release),
			TLSEnabled: getEnvBool("REDIS_TLS_ENABLED", false, release),
		},
		GitOps: GitOpsConfig{
			LockTTL: getEnvDurationSeconds("GITOPS_LOCK_TIMEOUT", 30*time.Second, release),
		},
		Leader: LeaderConfig{
			Mode:      strings.ToLower(getEnvString("LEADER_ELECTION", "auto")),
			Namespace: getEnvString("POD_NAMESPACE", ""),
		},
		S3: S3Config{
			Endpoint:        strings.TrimRight(getEnvString("S3_ENDPOINT", ""), "/"),
			PresignEndpoint: strings.TrimRight(getEnvString("S3_PRESIGN_ENDPOINT", ""), "/"),
			AccessKey:       getEnvString("S3_ACCESS_KEY", ""),
			SecretKey:       getEnvString("S3_SECRET_KEY", ""),
			BucketWorkspace: getEnvString("S3_BUCKET_WORKSPACE", "unideploy-workspace"),
			BucketArtifacts: getEnvString("S3_BUCKET_ARTIFACTS", "unideploy-artifacts"),
			Secure:          getEnvBool("S3_SECURE", false, release),
			Region:          getEnvString("S3_REGION", "us-east-1"),
			BucketLookup:    strings.ToLower(getEnvString("S3_BUCKET_LOOKUP", "auto")),
			External:        s3External,
			SkipMakeBucket:  s3SkipMakeBucket,
		},
		Artifact: ArtifactConfig{
			StorageBackend: strings.ToLower(strings.TrimSpace(getEnvString("ARTIFACT_STORAGE_BACKEND", "local"))),
		},
	}
	cfg.validate()
	return cfg
}

func (c *Config) IsRelease() bool {
	return c.Server.Mode == "release"
}

// IsLeaderElectionEnabled 选主是否启用（与 cmd/server main.go:415 判定保持一致）：
// off 显式禁用；其余模式（auto 默认）检测到 POD_NAMESPACE 即启用
func (c *Config) IsLeaderElectionEnabled() bool {
	return c.Leader.Namespace != "" && c.Leader.Mode != "off"
}

// ValidateMetricsToken /metrics 共享令牌：release 模式强制配置——
// 指标含部署量/队列深度/存储字节数等业务面，端点默认无鉴权仅靠网络隔离，
// 端口误暴露即泄露（k8s 部署经 envFrom unideploy-secrets 注入，不受影响）
func (c *Config) ValidateMetricsToken() error {
	if c.IsRelease() && c.Security.MetricsToken == "" {
		return errors.New("METRICS_TOKEN 必须在 release 模式下显式配置（/metrics 抓取端点鉴权；Prometheus 侧同步配 bearer_token）")
	}
	return nil
}

// ValidateArtifactS3Backend release 模式选择 s3 制品存储后端时必须显式配置 S3 连接：
// 缺失时 storage.New 静默降级 Disabled，仅一条 Warn 症状（制品功能不可用），
// 生产环境应启动即失败而不是上线后才发现制品库瘫痪；backend=local 不校验
func (c *Config) ValidateArtifactS3Backend() error {
	if !strings.EqualFold(strings.TrimSpace(c.Artifact.StorageBackend), "s3") {
		return nil
	}
	missing := make([]string, 0, 3)
	if strings.TrimSpace(c.S3.Endpoint) == "" {
		missing = append(missing, "S3_ENDPOINT")
	}
	if strings.TrimSpace(c.S3.AccessKey) == "" {
		missing = append(missing, "S3_ACCESS_KEY")
	}
	if strings.TrimSpace(c.S3.SecretKey) == "" {
		missing = append(missing, "S3_SECRET_KEY")
	}
	if len(missing) > 0 {
		return fmt.Errorf("ARTIFACT_STORAGE_BACKEND=s3 必须显式配置 S3 连接，缺少: %s", strings.Join(missing, ", "))
	}
	return nil
}

// ValidateRedisRequirement 多副本共享原语（WS 票据/登录限流/GitOps 分布式锁）依赖 Redis：
// release 模式下启用选主的多副本部署未配置 REDIS_ADDR 直接拒绝启动——
// 静默降级进程内存会让登录限流阈值、跨副本 WS 票据、并发写仓互斥全部失效
// 且无任何运行时症状（平台照常工作，防线已被抽空）
func (c *Config) ValidateRedisRequirement() error {
	if !c.IsRelease() || c.Redis.Addr != "" {
		return nil
	}
	if c.IsLeaderElectionEnabled() {
		return errors.New("多副本部署（POD_NAMESPACE 已配置）必须配置 REDIS_ADDR：" +
			"WS 票据/登录限流/GitOps 分布式锁需 Redis 共享，缺失将静默降级为进程内存（跨副本互斥失效）")
	}
	return nil
}

// weakSecretValues release 模式拒绝的已知默认凭据（本地开发 compose/.env.example
// 与文档示例值）：这些值随仓库与镜像公开，等同无凭据
var weakSecretValues = map[string]struct{}{
	"unideploy":                 {},
	"minioadmin":                {},
	"change-me-strong-password": {},
	"admin123":                  {},
	"changeme":                  {},
	"password":                  {},
}

// looksLikePlaceholder 占位符识别：k8s secrets.yaml / 文档模板中的 <...>、
// change-me-*、replace-with-*、your-* 等未替换值必须在启动时暴露，而不是带病上线
func looksLikePlaceholder(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return false
	}
	return strings.HasPrefix(s, "<") || strings.HasSuffix(s, ">") ||
		strings.Contains(s, "change-me") || strings.Contains(s, "placeholder") ||
		strings.Contains(s, "replace-with") || strings.Contains(s, "your-")
}

// checkStrongSecret 关键凭据在 release 模式必须显式配置且非默认/占位值
func checkStrongSecret(name, value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return fmt.Errorf("%s 必须在 release 模式下显式配置（禁止空凭据启动）", name)
	}
	if _, weak := weakSecretValues[strings.ToLower(v)]; weak || looksLikePlaceholder(v) {
		return fmt.Errorf("%s 为已知默认值/占位符，禁止在 release 模式启动；请生成强随机凭据", name)
	}
	return nil
}

// ValidateDatabaseSecurity release 模式数据库连接安全：
//   - 默认 sslmode 仅接受 require/verify-ca/verify-full；
//   - 仅当外置数据库（DB_EXTERNAL=true）且显式声明 DB_ALLOW_INSECURE_SSL=true 时，允许 disable/allow/prefer 兼容内网非 SSL 存量库并打印安全告警；
//   - verify-ca/verify-full 必须配置 DB_SSLROOT_CERT，否则 libpq 无法校验证书链；
//   - DB_PASSWORD 非空且非默认/占位值
func (c *Config) ValidateDatabaseSecurity() error {
	if !c.IsRelease() {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(c.Database.SSLMode))
	switch mode {
	case "require", "verify-ca", "verify-full":
	case "disable", "allow", "prefer":
		if c.Database.External && c.Database.AllowInsecureSSL {
			log.Printf("安全告警: 外置数据库（DB_EXTERNAL=true）已显式开启 DB_ALLOW_INSECURE_SSL=true（DB_SSLMODE=%s），数据库连接未强制 TLS 加密，请确保处于受控内网", mode)
		} else {
			return fmt.Errorf("DB_SSLMODE=%s 禁止在 release 模式使用：连接可能明文传输或明文回退；"+
				"请配置 require（强制加密）或 verify-full（加密+证书/主机名校验，需 DB_SSLROOT_CERT）；若为内网非 TLS 外置库需同时显式配置 DB_EXTERNAL=true 与 DB_ALLOW_INSECURE_SSL=true", mode)
		}
	default:
		return fmt.Errorf("DB_SSLMODE=%q 非法：release 模式仅接受 require/verify-ca/verify-full", c.Database.SSLMode)
	}
	if (mode == "verify-ca" || mode == "verify-full") && strings.TrimSpace(c.Database.SSLRootCert) == "" {
		return fmt.Errorf("DB_SSLMODE=%s 必须配置 DB_SSLROOT_CERT（CA 证书路径），否则无法校验服务端证书", mode)
	}
	return checkStrongSecret("DB_PASSWORD", c.Database.Password)
}

// ValidateS3BucketLookup 校验 S3 寻址风格枚举（auto / dns / path）
func (c *Config) ValidateS3BucketLookup() error {
	switch strings.ToLower(strings.TrimSpace(c.S3.BucketLookup)) {
	case "", "auto", "dns", "path":
		return nil
	default:
		return fmt.Errorf("S3_BUCKET_LOOKUP=%q 非法（仅支持 auto / dns / path）", c.S3.BucketLookup)
	}
}

// ValidateBuildkitMode 校验平台默认 BuildKit 执行模式（job / daemon）
func (c *Config) ValidateBuildkitMode() error {
	switch strings.ToLower(strings.TrimSpace(c.Build.BuildkitMode)) {
	case "", "job", "daemon":
		return nil
	default:
		return fmt.Errorf("BUILDKIT_MODE=%q 非法（仅支持 job / daemon）", c.Build.BuildkitMode)
	}
}

// ValidateS3Credentials release 模式 S3 凭据非默认/占位值：
// 未启用 S3 时跳过；启用（制品后端 s3 或配置了工作区桶端点）时弱凭据直接拒绝启动
func (c *Config) ValidateS3Credentials() error {
	if !c.IsRelease() {
		return nil
	}
	enabled := strings.EqualFold(strings.TrimSpace(c.Artifact.StorageBackend), "s3") ||
		strings.TrimSpace(c.S3.Endpoint) != ""
	if !enabled {
		return nil
	}
	for name, value := range map[string]string{
		"S3_ACCESS_KEY": c.S3.AccessKey,
		"S3_SECRET_KEY": c.S3.SecretKey,
	} {
		if err := checkStrongSecret(name, value); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) ValidateDatabaseMigration() error {
	if c.Database.AutoMigrate {
		return fmt.Errorf("DB_AUTO_MIGRATE=true 不再支持服务启动；请设置 DB_AUTO_MIGRATE=false、DB_MIGRATE_ENABLED=true 使用 SQL 迁移")
	}
	return nil
}

func (c *Config) validate() {
	if err := c.ValidateDatabaseMigration(); err != nil {
		log.Fatal(err)
	}
	if c.JWT.Secret == "" {
		if c.IsRelease() {
			log.Fatal("JWT_SECRET 必须在 release 模式下显式配置")
		}
		c.JWT.Secret = devJWTSecret
		log.Println("警告: 未配置 JWT_SECRET，开发环境使用默认值，生产环境务必配置")
	}
	// 签名密钥强度：release 模式拒绝短密钥启动，dev 模式告警放行
	if err := c.ValidateJWTSecret(); err != nil {
		if c.IsRelease() {
			log.Fatal(err)
		}
		log.Println("警告: " + err.Error() + "（开发环境放行）")
	}
	// 占位/已知默认值（如文档示例 change-me-... 43 字节可过长度门槛）release 直接拒绝
	if c.IsRelease() {
		if err := checkStrongSecret("JWT_SECRET", c.JWT.Secret); err != nil {
			log.Fatal(err)
		}
	}
	// 弱默认管理员口令/占位符在 release 模式直接拒绝启动（防弱口令上线）
	if c.IsRelease() {
		if err := checkStrongSecret("INIT_ADMIN_PASSWORD", c.Admin.Password); err != nil {
			log.Fatal(err)
		}
	}
	// 数据库连接安全：release 拒绝不强制加密的 sslmode、缺 CA 的 verify-*、弱默认库口令
	if err := c.ValidateDatabaseSecurity(); err != nil {
		log.Fatal(err)
	}
	// S3 凭据与寻址风格：release 启用对象存储时拒绝默认/占位凭据与非法 BucketLookup
	if err := c.ValidateS3BucketLookup(); err != nil {
		if c.IsRelease() {
			log.Fatal(err)
		}
		log.Println("警告: " + err.Error() + "，已回退 auto")
		c.S3.BucketLookup = "auto"
	}
	if err := c.ValidateBuildkitMode(); err != nil {
		if c.IsRelease() {
			log.Fatal(err)
		}
		log.Println("警告: " + err.Error() + "，已回退 job")
		c.Build.BuildkitMode = "job"
	}
	if err := c.ValidateS3Credentials(); err != nil {
		log.Fatal(err)
	}
	// 制品存储 s3 后端：release 连接配置缺失直接拒绝启动；
	// dev 模式不调用（保持 Warn 降级，本地开发不配 S3 是合法形态）
	if c.IsRelease() {
		if err := c.ValidateArtifactS3Backend(); err != nil {
			log.Fatal(err)
		}
	}
	// 加密密钥：release 缺失直接拒绝启动（环境密钥/kubeconfig 将明文落库）；
	// 格式非法两种模式都拒绝（与 main 启动时 crypto.Init 的校验同规则）
	if err := c.checkEncryptKey(); err != nil {
		log.Fatal(err)
	}
	// 通知 Webhook 必须 https：release 拒绝启动，开发环境告警放行
	if err := ValidateNotifyWebhookURLs(c); err != nil {
		if c.IsRelease() {
			log.Fatal(err)
		}
		log.Println("警告: " + err.Error() + "（开发环境放行）")
	}
	// /metrics 鉴权令牌：release 强制配置（指标含部署量/队列深度等业务面，
	// 端点误暴露即泄露；无监控部署应显式生成随机令牌而非裸奔）
	if err := c.ValidateMetricsToken(); err != nil {
		log.Fatal(err)
	}
	// 弱/占位令牌在 release 同样拒绝：仅查非空挡不住 "123" 这类值
	if c.IsRelease() {
		if err := checkStrongSecret("METRICS_TOKEN", c.Security.MetricsToken); err != nil {
			log.Fatal(err)
		}
		if c.Redis.Addr != "" {
			if err := checkStrongSecret("REDIS_PASSWORD", c.Redis.Password); err != nil {
				log.Fatal(err)
			}
		}
	}
	// JWT 有效期上限：吊销名单（logout/改密）按 RevokedSessionTTL=24h 兜底，
	// TTL 超过 24h 的 Token 登出后到期会复活，release 直接拒绝
	if c.IsRelease() && c.JWT.TTL > 24*time.Hour {
		log.Fatalf("JWT_TTL=%s 超过 24h 上限：登出吊销记录最长保留 24h，超长 Token 会吊销到期后复活", c.JWT.TTL)
	}
	// 多副本共享原语校验：release + 选主多副本未配 Redis 直接拒绝启动
	if err := c.ValidateRedisRequirement(); err != nil {
		log.Fatal(err)
	}
	if c.OAuth2.Enabled {
		missing := make([]string, 0)
		for k, v := range map[string]string{
			"OAUTH2_CLIENT_ID":     c.OAuth2.ClientID,
			"OAUTH2_CLIENT_SECRET": c.OAuth2.ClientSecret,
			"OAUTH2_AUTH_URL":      c.OAuth2.AuthURL,
			"OAUTH2_TOKEN_URL":     c.OAuth2.TokenURL,
			"OAUTH2_USERINFO_URL":  c.OAuth2.UserInfoURL,
		} {
			if v == "" {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			log.Fatalf("OAuth2 已启用但缺少配置: %s", strings.Join(missing, ", "))
		}
		if err := c.ValidateOAuth2Issuer(); err != nil {
			log.Fatal(err)
		}
		if c.OAuth2.JITEnabled {
			log.Println("提示: OAuth2 JIT 自动开通已开启" + func() string {
				if len(c.OAuth2.AllowedEmailDomains) > 0 {
					return "（邮箱域名白名单: " + strings.Join(c.OAuth2.AllowedEmailDomains, ",") + "）"
				}
				return "（未配置邮箱域名白名单，任何 IdP 用户均可开通账号）"
			}())
		}
	}
	if c.JWT.TTL <= 0 {
		c.JWT.TTL = 24 * time.Hour
	}
}

func DSN(c *Config) string {
	// 密码与 sslrootcert 同样需要引号+转义：DSN 是空格分隔 key=value，
	// 含空格/引号/反斜杠的密码既解析失败，也可借"值内空格 + 重复 key 后者生效"
	// 注入 sslmode=disable 之类的参数降级 TLS
	password := c.Database.Password
	password = strings.ReplaceAll(password, `\`, `\\`)
	password = strings.ReplaceAll(password, `'`, `\'`)
	dsn := fmt.Sprintf(
		"host=%s port=%s user=%s password='%s' dbname=%s sslmode=%s TimeZone=UTC",
		c.Database.Host, c.Database.Port, c.Database.User, password, c.Database.Name, c.Database.SSLMode,
	)
	// verify-full 通路：显式 CA 时 libpq 据此校验服务器证书链与主机名（CN/SAN）。
	// DSN 是空格分隔的 key=value：路径必须单引号包裹并转义内嵌反斜杠/单引号，
	// 否则含空格路径既解析失败，也可借"值内空格 + 重复 key 后者生效"注入
	// sslmode=disable 之类的参数降级 TLS
	if root := strings.TrimSpace(c.Database.SSLRootCert); root != "" {
		quoted := strings.ReplaceAll(root, `\`, `\\`)
		quoted = strings.ReplaceAll(quoted, `'`, `\'`)
		dsn += fmt.Sprintf(" sslrootcert='%s'", quoted)
	}
	return dsn
}

func getEnvString(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// getEnvBool 解析布尔环境变量：debug 模式解析失败告警后回退默认值；
// release 模式直接拒绝启动——静默回退会吞掉拼写错误（如 true 写成 ture），
// 生产环境带着错误预期上线比启动失败更危险
func getEnvBool(key string, def bool, release bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		if release {
			log.Fatalf("环境变量 %s=%q 不是合法布尔值（1/t/T/true/0/f/F/false），release 模式拒绝启动", key, v)
		}
		log.Printf("警告: 环境变量 %s=%q 不是合法布尔值（1/t/T/true/0/f/F/false），已使用默认值 %v", key, v, def)
		return def
	}
	return b
}

// getEnvOptionalBool 解析可选三态布尔环境变量：未设置返回 nil；
// 已设置时与 getEnvBool 相同执行严格解析（release 非法即中止启动）。
func getEnvOptionalBool(key string, release bool) *bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		if release {
			log.Fatalf("环境变量 %s=%q 不是合法布尔值（1/t/T/true/0/f/F/false），release 模式拒绝启动", key, v)
		}
		log.Printf("警告: 环境变量 %s=%q 不是合法布尔值（1/t/T/true/0/f/F/false），已忽略并回退动态判定", key, v)
		return nil
	}
	return &b
}

// getEnvDuration 解析时长环境变量（支持 "24h"/"30m"/"48" 小时数字）：fail-fast 策略同 getEnvBool
func getEnvDuration(key string, def time.Duration, release bool) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if h, err := strconv.Atoi(v); err == nil {
		return time.Duration(h) * time.Hour
	}
	if release {
		log.Fatalf("环境变量 %s=%q 不是合法时长（如 24h / 30m / 48），release 模式拒绝启动", key, v)
	}
	log.Printf("警告: 环境变量 %s=%q 不是合法时长（如 24h / 30m / 48），已使用默认值 %s", key, v, def)
	return def
}

// getEnvDurationSeconds 解析秒级尺度时长环境变量（锁 TTL 等短时长配置）：
// 裸数字按秒解释（"30" = 30s），与 getEnvDuration 的"裸数字按小时"语义区分——
// 秒级配置沿用小时语义时，"5"（意图 5 秒）会被放大 3600 倍。fail-fast 同上
func getEnvDurationSeconds(key string, def time.Duration, release bool) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if s, err := strconv.Atoi(v); err == nil {
		return time.Duration(s) * time.Second
	}
	if release {
		log.Fatalf("环境变量 %s=%q 不是合法时长（如 30s / 5m / 30），release 模式拒绝启动", key, v)
	}
	log.Printf("警告: 环境变量 %s=%q 不是合法时长（如 30s / 5m / 30），已使用默认值 %s", key, v, def)
	return def
}

// getEnvInt 解析整数环境变量：fail-fast 策略同 getEnvBool
func getEnvInt(key string, def int, release bool) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		if release {
			log.Fatalf("环境变量 %s=%q 不是合法整数，release 模式拒绝启动", key, v)
		}
		log.Printf("警告: 环境变量 %s=%q 不是合法整数，已使用默认值 %d", key, v, def)
		return def
	}
	return n
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func trimTrailingSlashes(items []string) []string {
	if len(items) == 0 {
		return items
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if v := strings.TrimRight(strings.TrimSpace(item), "/"); v != "" {
			out = append(out, v)
		}
	}
	return out
}
