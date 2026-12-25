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
)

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
