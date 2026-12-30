package model

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// SettingKey 系统设置键
const (
	SettingKeyNotifications    = "notifications"
	SettingKeyJenkins          = "jenkins"
	SettingKeyPlatformWebhooks = "platform_webhooks"
	SettingKeyPlatform         = "platform"
	SettingKeySecurityScanners = "security_scanners"
)

// DefaultSecurityScannerImageDefaults 内网标准化扫描器镜像与平台默认参数
const (
	DefaultMurphySecURL          = "https://sca.bitv-ex.com"
	DefaultMurphySecProjectsName = "业务系统"
	DefaultMurphySecImage        = "zh-harbor.dev.bitv-ex.com/base/unideploy-scanner-murphysec:v1"
	DefaultSonarQubeURL          = "https://zh-sonar.dev.bitv-ex.com"
	DefaultSonarQubeImage        = "zh-harbor.dev.bitv-ex.com/base/unideploy-scanner-sonar:v1"
	DefaultCodeQLBundleImage     = "zh-harbor.dev.bitv-ex.com/base/unideploy-codeql-bundle:v2.25.6"
	DefaultCodeQLAnalyzerImage   = "zh-harbor.dev.bitv-ex.com/base/unideploy-scanner-codeql:v1"
	DefaultJavaMavenImage        = "zh-harbor.dev.bitv-ex.com/builder/ubuntu24.04/jdk17-corretto/maven:3.8.7hk-s"
	DefaultCodeQLQueriesPath     = "/opt/codeqlrules/java/ql/src/Security/"
	DefaultMonkeyCodeBaseURL     = "https://10.80.7.10"
	DefaultMonkeyCodeGitIdentity = "ba5e50cc-c3c2-11f1-8880-cad96a409c05"
	DefaultMonkeyCodeHostID      = "99ba5d28-2472-4b5a-b0e8-98048d038b77"
	DefaultMonkeyCodeImageID     = "43e3530b-03ea-4995-883e-c547677e440c"
	DefaultMonkeyCodeModelID     = "be4fd5ff-c2e4-43ec-8e4e-cf77b5540a20"
	DefaultMonkeyCodeOBSEndpoint = "https://obs.ap-southeast-1.myhuaweicloud.com"
	DefaultMonkeyCodeOBSBucket   = "codeql-result"
)

func DefaultMonkeyCodeSkillIDs() []string {
	return []string{
		"605c6516-a421-4b10-b7ba-8643441bf2e6",
		"c82f8e8b-e5d9-4511-8846-adfc0e46d79b",
		"7fc0218c-7ea5-4926-b58e-d5f563445c30",
		"1ef70959-ac63-4ffe-9bb3-aaf0b432902c",
	}
}

type MurphySecScannerConfig struct {
	Enabled             bool   `json:"enabled"`
	ServerURL           string `json:"server_url"`
	APIToken            string `json:"api_token"`
	TokenSet            bool   `json:"token_set"`
	DefaultProjectsName string `json:"default_projects_name"`
	ScannerImage        string `json:"scanner_image"`
	TimeoutMinutes      int    `json:"timeout_minutes"`
	AllowInsecureTLS    bool   `json:"allow_insecure_tls"`
}

type SonarQubeScannerConfig struct {
	Enabled          bool   `json:"enabled"`
	ServerURL        string `json:"server_url"`
	Token            string `json:"token"`
	TokenSet         bool   `json:"token_set"`
	ScannerImage     string `json:"scanner_image"`
	AllowInsecureTLS bool   `json:"allow_insecure_tls"`
}

type CodeQLScannerConfig struct {
	Enabled            bool   `json:"enabled"`
	BundleImage        string `json:"bundle_image"`
	AnalyzerImage      string `json:"analyzer_image"`
	DefaultMavenImage  string `json:"default_maven_image"`
	QueriesPath        string `json:"queries_path"`
	DefaultThreads     int    `json:"default_threads"`
	DefaultRAMMB       int    `json:"default_ram_mb"`
	MaxConcurrentJobs  int    `json:"max_concurrent_jobs"`
	MavenCacheHostPath string `json:"maven_cache_host_path,omitempty"`
}

type MonkeyCodeScannerConfig struct {
	Enabled           bool     `json:"enabled"`
	BaseURL           string   `json:"base_url"`
	AllowInsecureTLS  bool     `json:"allow_insecure_tls"`
	APIToken          string   `json:"api_token"`
	TokenSet          bool     `json:"token_set"`
	Email             string   `json:"email"`
	Password          string   `json:"password"`
	PasswordSet       bool     `json:"password_set"`
	GitIdentityID     string   `json:"git_identity_id"`
	HostID            string   `json:"host_id"`
	ImageID           string   `json:"image_id"`
	ModelID           string   `json:"model_id"`
	SkillIDs          []string `json:"skill_ids"`
	OBSEndpoint       string   `json:"obs_endpoint"`
	OBSBucket         string   `json:"obs_bucket"`
	OBSExpiresSeconds int      `json:"obs_expires_seconds"`
	OBSAccessKey      string   `json:"obs_access_key"`
	OBSSecretKey      string   `json:"obs_secret_key"`
	OBSSecretKeySet   bool     `json:"obs_secret_key_set"`
}

// SecurityScannersSettings 全局 DevSecOps 安全扫描集成配置（system_settings key=security_scanners，
// 所有敏感凭据落库前均经 AES-256-GCM 加密，接口仅回显 *_set 标记，支持在线热更新）
type SecurityScannersSettings struct {
	MurphySec  MurphySecScannerConfig  `json:"murphysec"`
	SonarQube  SonarQubeScannerConfig  `json:"sonarqube"`
	CodeQL     CodeQLScannerConfig     `json:"codeql"`
	MonkeyCode MonkeyCodeScannerConfig `json:"monkeycode"`
}

func (s *SecurityScannersSettings) ApplyDefaults() {
	if s.MurphySec.ServerURL == "" {
		s.MurphySec.ServerURL = DefaultMurphySecURL
	}
	if s.MurphySec.DefaultProjectsName == "" {
		s.MurphySec.DefaultProjectsName = DefaultMurphySecProjectsName
	}
	if s.MurphySec.ScannerImage == "" {
		s.MurphySec.ScannerImage = DefaultMurphySecImage
	}
	if s.MurphySec.TimeoutMinutes <= 0 {
		s.MurphySec.TimeoutMinutes = 15
	}
	if s.SonarQube.ServerURL == "" {
		s.SonarQube.ServerURL = DefaultSonarQubeURL
	}
	if s.SonarQube.ScannerImage == "" {
		s.SonarQube.ScannerImage = DefaultSonarQubeImage
	}
	if s.CodeQL.BundleImage == "" {
		s.CodeQL.BundleImage = DefaultCodeQLBundleImage
	}
	if s.CodeQL.AnalyzerImage == "" {
		s.CodeQL.AnalyzerImage = DefaultCodeQLAnalyzerImage
	}
	if s.CodeQL.DefaultMavenImage == "" {
		s.CodeQL.DefaultMavenImage = DefaultJavaMavenImage
	}
	if s.CodeQL.QueriesPath == "" {
		s.CodeQL.QueriesPath = DefaultCodeQLQueriesPath
	}
	if s.CodeQL.DefaultThreads <= 0 {
		s.CodeQL.DefaultThreads = 2
	}
	if s.CodeQL.DefaultRAMMB <= 0 {
		s.CodeQL.DefaultRAMMB = 4096
	}
	if s.CodeQL.MaxConcurrentJobs <= 0 {
		s.CodeQL.MaxConcurrentJobs = 2
	}
	if s.MonkeyCode.BaseURL == "" {
		s.MonkeyCode.BaseURL = DefaultMonkeyCodeBaseURL
	}
	if s.MonkeyCode.GitIdentityID == "" {
		s.MonkeyCode.GitIdentityID = DefaultMonkeyCodeGitIdentity
	}
	if s.MonkeyCode.HostID == "" {
		s.MonkeyCode.HostID = DefaultMonkeyCodeHostID
	}
	if s.MonkeyCode.ImageID == "" {
		s.MonkeyCode.ImageID = DefaultMonkeyCodeImageID
	}
	if s.MonkeyCode.ModelID == "" {
		s.MonkeyCode.ModelID = DefaultMonkeyCodeModelID
	}
	if len(s.MonkeyCode.SkillIDs) == 0 {
		s.MonkeyCode.SkillIDs = DefaultMonkeyCodeSkillIDs()
	}
	if s.MonkeyCode.OBSEndpoint == "" {
		s.MonkeyCode.OBSEndpoint = DefaultMonkeyCodeOBSEndpoint
	}
	if s.MonkeyCode.OBSBucket == "" {
		s.MonkeyCode.OBSBucket = DefaultMonkeyCodeOBSBucket
	}
	if s.MonkeyCode.OBSExpiresSeconds <= 0 {
		s.MonkeyCode.OBSExpiresSeconds = 6000
	}
}

// JenkinsSettings Jenkins 全局配置（存储于 system_settings，支持在线热更新）
type JenkinsSettings struct {
	URL      string `json:"url"`
	Username string `json:"username"`
	// APIToken API Token（保存前加密，回显时脱敏为空串 + token_set 标记）
	APIToken string `json:"api_token"`
	// TokenSet 标记服务端是否已存有 Token（仅查询响应使用，保存时忽略）
	TokenSet bool `json:"token_set"`
}

// NotificationSettings 通知渠道配置（存储于 system_settings，支持在线热更新）
type NotificationSettings struct {
	Enabled            bool   `json:"enabled"`
	DingTalkWebhookURL string `json:"dingtalk_webhook_url"`
	DingTalkSecret     string `json:"dingtalk_secret"`
	// DingTalkSecretSet 回显标记：密钥已配置（密钥本身不回传）
	DingTalkSecretSet bool   `json:"dingtalk_secret_set"`
	FeishuWebhookURL  string `json:"feishu_webhook_url"`
	FeishuSecret      string `json:"feishu_secret"`
	FeishuSecretSet   bool   `json:"feishu_secret_set"`
	WecomWebhookURL   string `json:"wecom_webhook_url"`
	// ExternalURL 平台对外访问地址前缀（如 https://unideploy.example.com），用于通知卡片深链直达
	ExternalURL string `json:"external_url"`
}

// WebhookSettings 出站 Webhook 配置（R27 事件总线，存储于 system_settings，
// key=platform_webhooks）：事件分发时 POST 到 URLs 并附 HMAC-SHA256 签名头。
// Secret 保存前 AES-GCM 加密，回显脱敏
type WebhookSettings struct {
	Enabled bool     `json:"enabled"`
	URLs    []string `json:"urls"`
	Secret  string   `json:"secret"`
	// SecretSet 回显标记：密钥已配置（密钥本身不回传）
	SecretSet bool `json:"secret_set"`
}

// PlatformSettings 平台运行参数（存储于 system_settings，key=platform，
// 支持在线热更新）：库中无记录时回退环境变量引导值，保存后立即生效。
// 多副本部署下并发上限为进程级语义（每副本各自生效）
type PlatformSettings struct {
	// MaxInflight 发布并发上限（DEPLOYMENT_MAX_INFLIGHT，默认 10，0=不限）：
	// 同时在执行（非排队）的部署记录数，超出的受理在后台链排队
	MaxInflight int `json:"max_inflight"`
	// ApprovalExpireHours 审批超时（APPROVAL_EXPIRE_HOURS，默认 48 小时）：
	// 新建审批单的过期窗口；已创建的审批单按创建时窗口判定
	ApprovalExpireHours int `json:"approval_expire_hours"`
	// BuildTimeoutMinutes 构建超时（BUILD_TIMEOUT_MINUTES，默认 30 分钟）：
	// Native 构建 Job 的 activeDeadlineSeconds；在途构建不追溯，新构建生效
	BuildTimeoutMinutes int `json:"build_timeout_minutes"`
	// StaleActiveDays 在途部署清理阈值（DEPLOYMENT_STALE_THRESHOLD_DAYS，
	// 默认 7 天，0=关闭）：超期停留在 pending/running/approved 的记录由
	// leader 扫描器强制收敛为 failed
	StaleActiveDays int `json:"stale_active_days"`
	// 交付健康分四维权重（%，全 0 视为未配置，归一化为各 25）：
	// score = Σ(维度值×权重)/Σ(权重)，仅计有样本维度
	HealthWeightBuild    int `json:"health_weight_build"`
	HealthWeightDeploy   int `json:"health_weight_deploy"`
	HealthWeightApproval int `json:"health_weight_approval"`
	HealthWeightGitops   int `json:"health_weight_gitops"`
}

// NormalizeHealthWeights 健康分权重归一化：四项全 0（历史库记录缺字段、
// 引导值未覆盖）时回退默认各 25，避免权重和为 0 导致健康分无法合成
func (p *PlatformSettings) NormalizeHealthWeights() {
	if p.HealthWeightBuild == 0 && p.HealthWeightDeploy == 0 &&
		p.HealthWeightApproval == 0 && p.HealthWeightGitops == 0 {
		p.HealthWeightBuild = 25
		p.HealthWeightDeploy = 25
		p.HealthWeightApproval = 25
		p.HealthWeightGitops = 25
	}
}

// JSONValue 以 JSONB 存储的任意 JSON 结构
type JSONValue map[string]any

func (j JSONValue) Value() (driver.Value, error) {
	if j == nil {
		return "null", nil
	}
	buf, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	return string(buf), nil
}

func (j *JSONValue) Scan(value any) error {
	if value == nil {
		*j = JSONValue{}
		return nil
	}
	var bytes []byte
	switch v := value.(type) {
	case []byte:
		bytes = v
	case string:
		bytes = []byte(v)
	default:
		return fmt.Errorf("无法将 %T 解析为 JSON", value)
	}
	if len(bytes) == 0 {
		*j = JSONValue{}
		return nil
	}
	return json.Unmarshal(bytes, j)
}

// SystemSetting 系统设置（key-value JSONB）
type SystemSetting struct {
	Key       string         `gorm:"primaryKey;size:100" json:"key"`
	Value     JSONValue      `gorm:"column:value;type:jsonb" json:"value"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

func (s *SystemSetting) BeforeCreate(tx *gorm.DB) error {
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = time.Now()
	}
	return nil
}

// Decode 将设置值解析到目标结构体
func (s *SystemSetting) Decode(target any) error {
	buf, err := json.Marshal(map[string]any(s.Value))
	if err != nil {
		return err
	}
	return json.Unmarshal(buf, target)
}

// FromStruct 将结构体编码为设置值
func FromStruct(v any) (JSONValue, error) {
	buf, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("编码设置值失败: %w", err)
	}
	out := JSONValue{}
	if err := json.Unmarshal(buf, &out); err != nil {
		return nil, err
	}
	return out, nil
}
