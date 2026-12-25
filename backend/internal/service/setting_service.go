package service

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

// NotificationTester 通知测试发送函数签名（与 Track B1 notification.SendTestNotification 解耦；
// 未注入时内置轻量 Webhook 文本测试兜底）。
type NotificationTester func(ctx context.Context, cfg model.NotificationSettings, channel string) error

// SettingService 系统设置：通知配置、Jenkins 配置等（存库，支持在线热更新）
type SettingService struct {
	settings *repository.SystemSettingRepository
	notifier *notification.DynamicNotifier
	jenkins  *jenkins.Client
	// notificationTester 可选通知测试发送钩子（主控合并 Track B1 后注入）
	notificationTester NotificationTester
	// 凭证到期预警汇总所需仓储（可选装配）
	regCreds    *repository.RegistryCredentialRepository
	gitlabRepos *repository.GitLabRepoRepository
	buildCreds  *repository.BuildCredentialRepository
	envs        *repository.EnvironmentRepository
	// platformDefaults 平台运行参数的环境变量引导值（main 装配）：
	// 库中无 platform 记录时作为当前生效值返回
	platformDefaults model.PlatformSettings
	// platformApply 平台运行参数保存后的热更新回调（main 装配，可选）：
	// 把生效值推送到各消费服务（并发信号量/审批窗口/构建超时/清理阈值）
	platformApply func(model.PlatformSettings)
}

func NewSettingService(settings *repository.SystemSettingRepository, notifier *notification.DynamicNotifier, jenkinsClient *jenkins.Client) *SettingService {
	return &SettingService{settings: settings, notifier: notifier, jenkins: jenkinsClient}
}

// SetNotificationTester 注入通知测试发送器（与 Track B1 解耦）。
func (s *SettingService) SetNotificationTester(fn NotificationTester) {
	s.notificationTester = fn
}

// loadNotificationSettings 内部读取：密钥/URL 解密为明文（发送通知与热更新使用）
func (s *SettingService) loadNotificationSettings(ctx context.Context) (*model.NotificationSettings, error) {
	result := &model.NotificationSettings{Enabled: false}
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyNotifications)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return result, nil
	}
	if err := setting.Decode(result); err != nil {
		return nil, errx.InternalDetail("解析通知配置失败: ", err)
	}
	// 兼容历史明文数据：仅当值是密文形态才解密；解密失败明确报错而非静默吞掉
	if result.DingTalkSecret, err = crypto.DecryptIfEncrypted(result.DingTalkSecret); err != nil {
		return nil, errx.InternalDetail("解密钉钉密钥失败: ", err)
	}
	if result.FeishuSecret, err = crypto.DecryptIfEncrypted(result.FeishuSecret); err != nil {
		return nil, errx.InternalDetail("解密飞书密钥失败: ", err)
	}
	if result.DingTalkWebhookURL, err = crypto.DecryptIfEncrypted(result.DingTalkWebhookURL); err != nil {
		return nil, errx.InternalDetail("解密钉钉 Webhook 失败: ", err)
	}
	if result.FeishuWebhookURL, err = crypto.DecryptIfEncrypted(result.FeishuWebhookURL); err != nil {
		return nil, errx.InternalDetail("解密飞书 Webhook 失败: ", err)
	}
	if result.WecomWebhookURL, err = crypto.DecryptIfEncrypted(result.WecomWebhookURL); err != nil {
		return nil, errx.InternalDetail("解密企业微信 Webhook 失败: ", err)
	}
	return result, nil
}

// GetNotificationSettings 返回通知配置（加签密钥不回传，Webhook URL 中的
// token/key/secret 参数值掩码，仅返回 *_set 标记与掩码形态 URL）
func (s *SettingService) GetNotificationSettings(ctx context.Context) (*model.NotificationSettings, error) {
	result, err := s.loadNotificationSettings(ctx)
	if err != nil {
		return nil, err
	}
	result.DingTalkSecretSet = result.DingTalkSecret != ""
	result.DingTalkSecret = ""
	result.FeishuSecretSet = result.FeishuSecret != ""
	result.FeishuSecret = ""
	result.DingTalkWebhookURL = MaskWebhookURL(result.DingTalkWebhookURL)
	result.FeishuWebhookURL = MaskWebhookURL(result.FeishuWebhookURL)
	result.WecomWebhookURL = MaskWebhookURL(result.WecomWebhookURL)
	return result, nil
}

const webhookSecretMask = "******"

// MaskWebhookURL 掩码 Webhook URL 中的敏感参数值（access_token/key/secret/sign 等），
// 保留 URL 结构供前端展示与配置回填；非敏感 URL 原样返回
func MaskWebhookURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return webhookSecretMask
	}
	q := u.Query()
	changed := false
	for key, vals := range q {
		if !sensitiveQueryParam(key) {
			continue
		}
		for i := range vals {
			vals[i] = webhookSecretMask
		}
		changed = true
	}
	if !changed {
		return trimmed
	}
	u.RawQuery = q.Encode()
	// Encode 会把 * 转义为 %2A，还原为字面掩码：前端可直接识别并原样提交回传
	return strings.ReplaceAll(u.String(), strings.Repeat("%2A", len(webhookSecretMask)), webhookSecretMask)
}

// sensitiveQueryParam 判断 query 参数名是否承载凭证（钉钉 access_token、
// 企业微信 key、飞书/自定义机器人的 secret/sign 等）
func sensitiveQueryParam(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "token") || strings.Contains(k, "key") ||
		strings.Contains(k, "secret") || strings.Contains(k, "sign")
}

// isMaskedWebhookURL 判断提交的 URL 是否为掩码回显形态（保存时还原为已保存值）
func isMaskedWebhookURL(raw string) bool {
	return strings.Contains(raw, webhookSecretMask)
}

// UpdateNotificationSettings 保存通知配置并立即生效（热更新通知渠道）。
// 密钥字段留空表示沿用已保存值；Webhook URL 提交掩码形态或留空时保持原配置不变；
// 落库前对密钥与 Webhook URL 做 AES-GCM 加密。
// 通知机器人回调必须 https（URL 携带 access_token/secret，明文 http 拒绝保存）
func (s *SettingService) UpdateNotificationSettings(ctx context.Context, in model.NotificationSettings) (*model.NotificationSettings, error) {
	in.DingTalkWebhookURL = strings.TrimSpace(in.DingTalkWebhookURL)
	in.FeishuWebhookURL = strings.TrimSpace(in.FeishuWebhookURL)
	in.WecomWebhookURL = strings.TrimSpace(in.WecomWebhookURL)
	in.ExternalURL = strings.TrimRight(strings.TrimSpace(in.ExternalURL), "/")
	if err := validateWebhookURL("平台访问地址（external_url）", in.ExternalURL); err != nil {
		return nil, err
	}

	// 先加载已保存配置：掩码回显值需还原为原配置后再做校验与沿用判断
	existing, err := s.loadNotificationSettings(ctx)
	if err != nil {
		return nil, err
	}
	if isMaskedWebhookURL(in.DingTalkWebhookURL) {
		in.DingTalkWebhookURL = existing.DingTalkWebhookURL
	}
	if isMaskedWebhookURL(in.FeishuWebhookURL) {
		in.FeishuWebhookURL = existing.FeishuWebhookURL
	}
	if isMaskedWebhookURL(in.WecomWebhookURL) {
		in.WecomWebhookURL = existing.WecomWebhookURL
	}
	if err := validateNotifyWebhookURL("钉钉 Webhook", in.DingTalkWebhookURL); err != nil {
		return nil, err
	}
	if err := validateNotifyWebhookURL("飞书 Webhook", in.FeishuWebhookURL); err != nil {
		return nil, err
	}
	if err := validateNotifyWebhookURL("企业微信 Webhook", in.WecomWebhookURL); err != nil {
		return nil, err
	}
	if in.Enabled && in.DingTalkWebhookURL == "" && in.FeishuWebhookURL == "" && in.WecomWebhookURL == "" {
		return nil, errx.Validation("启用通知时至少配置一个渠道的 Webhook URL")
	}

	// URL 留空 = 清空该渠道（掩码回显值仍还原为原配置；要保留请原样提交掩码）。
	// 此前的「空值沿用旧值」语义会导致配置错误后无法通过 API/UI 清除
	if in.DingTalkSecret == "" && in.DingTalkWebhookURL != "" && existing.DingTalkWebhookURL == in.DingTalkWebhookURL {
		in.DingTalkSecret = existing.DingTalkSecret
	}
	if in.FeishuSecret == "" && in.FeishuWebhookURL != "" && existing.FeishuWebhookURL == in.FeishuWebhookURL {
		in.FeishuSecret = existing.FeishuSecret
	}

	// 热更新须用加密前的明文：渠道直接以 URL/密钥发起请求
	channels := notification.ChannelConfig{
		Enabled:            in.Enabled,
		DingTalkWebhookURL: in.DingTalkWebhookURL,
		DingTalkSecret:     in.DingTalkSecret,
		FeishuWebhookURL:   in.FeishuWebhookURL,
		FeishuSecret:       in.FeishuSecret,
		WecomWebhookURL:    in.WecomWebhookURL,
	}

	// 敏感字段加密落库
	if in.DingTalkSecret, err = crypto.EncryptIfPlain(in.DingTalkSecret); err != nil {
		return nil, errx.InternalDetail("加密钉钉密钥失败: ", err)
	}
	if in.FeishuSecret, err = crypto.EncryptIfPlain(in.FeishuSecret); err != nil {
		return nil, errx.InternalDetail("加密飞书密钥失败: ", err)
	}
	if in.DingTalkWebhookURL, err = crypto.EncryptIfPlain(in.DingTalkWebhookURL); err != nil {
		return nil, errx.InternalDetail("加密钉钉 Webhook 失败: ", err)
	}
	if in.FeishuWebhookURL, err = crypto.EncryptIfPlain(in.FeishuWebhookURL); err != nil {
		return nil, errx.InternalDetail("加密飞书 Webhook 失败: ", err)
	}
	if in.WecomWebhookURL, err = crypto.EncryptIfPlain(in.WecomWebhookURL); err != nil {
		return nil, errx.InternalDetail("加密企业微信 Webhook 失败: ", err)
	}

	value, err := model.FromStruct(in)
	if err != nil {
		return nil, err
	}
	setting := &model.SystemSetting{
		Key:   model.SettingKeyNotifications,
		Value: value,
	}
	if err := s.settings.Upsert(ctx, setting); err != nil {
		return nil, err
	}

	s.notifier.Reload(notification.Build(channels))

	return s.GetNotificationSettings(ctx)
}

// TestNotificationSettings 发送测试通知（校验 SSRF + 脱敏回填已保存凭据）：
// 若外部注入了 notificationTester（如 Track B1 的 SendTestNotification），优先调用；
// 否则使用内置轻量 notification.SendWebhookText 对目标渠道发起真实探测。
func (s *SettingService) TestNotificationSettings(ctx context.Context, in model.NotificationSettings, channel string) error {
	existing, err := s.loadNotificationSettings(ctx)
	if err != nil {
		return err
	}
	in.DingTalkWebhookURL = strings.TrimSpace(in.DingTalkWebhookURL)
	in.FeishuWebhookURL = strings.TrimSpace(in.FeishuWebhookURL)
	in.WecomWebhookURL = strings.TrimSpace(in.WecomWebhookURL)
	in.ExternalURL = strings.TrimRight(strings.TrimSpace(in.ExternalURL), "/")

	if in.DingTalkWebhookURL == "" || isMaskedWebhookURL(in.DingTalkWebhookURL) {
		in.DingTalkWebhookURL = existing.DingTalkWebhookURL
	}
	if in.FeishuWebhookURL == "" || isMaskedWebhookURL(in.FeishuWebhookURL) {
		in.FeishuWebhookURL = existing.FeishuWebhookURL
	}
	if in.WecomWebhookURL == "" || isMaskedWebhookURL(in.WecomWebhookURL) {
		in.WecomWebhookURL = existing.WecomWebhookURL
	}
	if in.ExternalURL == "" {
		in.ExternalURL = existing.ExternalURL
	}
	if in.DingTalkSecret == "" && in.DingTalkWebhookURL == existing.DingTalkWebhookURL {
		in.DingTalkSecret = existing.DingTalkSecret
	}
	if in.FeishuSecret == "" && in.FeishuWebhookURL == existing.FeishuWebhookURL {
		in.FeishuSecret = existing.FeishuSecret
	}
	if err := validateNotifyWebhookURL("钉钉 Webhook", in.DingTalkWebhookURL); err != nil {
		return err
	}
	if err := validateNotifyWebhookURL("飞书 Webhook", in.FeishuWebhookURL); err != nil {
		return err
	}
	if err := validateNotifyWebhookURL("企业微信 Webhook", in.WecomWebhookURL); err != nil {
		return err
	}

	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch != "" && ch != "dingtalk" && ch != "feishu" && ch != "wecom" && ch != "all" {
		return errx.Validation("channel 仅支持 dingtalk / feishu / wecom / all")
	}
	if s.notificationTester != nil {
		return s.notificationTester(ctx, in, ch)
	}

	msg := "[UniDeploy 测试通知] 通知渠道连通性测试成功"
	if in.ExternalURL != "" {
		msg += "\n平台地址: " + in.ExternalURL
	}
	type target struct {
		format string
		url    string
	}
	targets := make([]target, 0, 3)
	if (ch == "" || ch == "all" || ch == "dingtalk") && in.DingTalkWebhookURL != "" {
		targets = append(targets, target{format: notification.WebhookFormatDingTalk, url: in.DingTalkWebhookURL})
	}
	if (ch == "" || ch == "all" || ch == "feishu") && in.FeishuWebhookURL != "" {
		targets = append(targets, target{format: notification.WebhookFormatFeishu, url: in.FeishuWebhookURL})
	}
	if (ch == "" || ch == "all" || ch == "wecom") && in.WecomWebhookURL != "" {
		targets = append(targets, target{format: notification.WebhookFormatWecom, url: in.WecomWebhookURL})
	}
	if len(targets) == 0 {
		return errx.Validation("未配置可用的通知渠道 Webhook URL")
	}
	for _, tgt := range targets {
		if err := notification.SendWebhookText(ctx, tgt.format, tgt.url, msg); err != nil {
			return errx.Validation(fmt.Sprintf("%s 测试发送失败: %v", tgt.format, err))
		}
	}
	return nil
}

// RefreshNotificationSettings 多副本收敛：非保存副本周期读库热更新通知渠道
// （保存副本保存即 Reload，其余副本经此感知；库中无配置行时保持当前值不回退 env）
func (s *SettingService) RefreshNotificationSettings(ctx context.Context) {
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyNotifications)
	if err != nil || setting == nil {
		return
	}
	saved, err := s.loadNotificationSettings(ctx)
	if err != nil {
		return
	}
	s.notifier.Reload(notification.Build(notification.ChannelConfig{
		Enabled:            saved.Enabled,
		DingTalkWebhookURL: saved.DingTalkWebhookURL,
		DingTalkSecret:     saved.DingTalkSecret,
		FeishuWebhookURL:   saved.FeishuWebhookURL,
		FeishuSecret:       saved.FeishuSecret,
		WecomWebhookURL:    saved.WecomWebhookURL,
	}))
}

// RefreshJenkinsSettings 多副本收敛：非保存副本周期读库热更新 Jenkins 客户端
func (s *SettingService) RefreshJenkinsSettings(ctx context.Context) {
	saved, err := s.loadJenkinsSettings(ctx)
	if err != nil || saved == nil || saved.URL == "" {
		return
	}
	s.jenkins.Update(saved.URL, saved.Username, saved.APIToken)
}

// LoadNotificationSettingsOnStartup 服务启动时从数据库加载通知配置（库中无配置时保持 env 初始值）
func (s *SettingService) LoadNotificationSettingsOnStartup(ctx context.Context) error {
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyNotifications)
	if err != nil {
		return err
	}
	if setting == nil {
		return nil // 库中无配置，保持 env 初始值
	}
	saved, err := s.loadNotificationSettings(ctx)
	if err != nil {
		return err
	}
	if saved == nil || (!saved.Enabled && saved.DingTalkWebhookURL == "" && saved.FeishuWebhookURL == "" && saved.WecomWebhookURL == "") {
		return nil
	}
	s.notifier.Reload(notification.Build(notification.ChannelConfig{
		Enabled:            saved.Enabled,
		DingTalkWebhookURL: saved.DingTalkWebhookURL,
		DingTalkSecret:     saved.DingTalkSecret,
		FeishuWebhookURL:   saved.FeishuWebhookURL,
		FeishuSecret:       saved.FeishuSecret,
		WecomWebhookURL:    saved.WecomWebhookURL,
	}))
	return nil
}

// validateNotifyWebhookURL 通知机器人回调 URL 校验：必须 https（明文 http
// 会把 URL 中的 access_token/secret 暴露在传输路径），且不得指向内网/回环/
// 云元数据（SSRF）；空值合法（未启用该渠道）
func validateNotifyWebhookURL(label string, value string) error {
	if value == "" {
		return nil
	}
	if !strings.HasPrefix(value, "https://") {
		return errx.Validation(fmt.Sprintf("%s 必须以 https:// 开头（拒绝明文 http 机器人回调）", label))
	}
	return validateOutboundTarget(label, value)
}

// validateOutboundTarget 出站 Webhook 目标 SSRF 校验，失败转为 400 并带可读原因
func validateOutboundTarget(label string, value string) error {
	if err := netguard.ValidateURL(value); err != nil {
		return errx.Validation(fmt.Sprintf("%s 不可用：%v", label, err))
	}
	return nil
}

// validateWebhookURL 通用 URL 校验（Jenkins 等内网服务允许 http）
func validateWebhookURL(label string, value string) error {
	if value == "" {
		return nil
	}
	if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
		return errx.Validation(fmt.Sprintf("%s 必须以 http:// 或 https:// 开头", label))
	}
	return nil
}

// ---- Jenkins 全局配置 ----

// loadJenkinsSettings 读取库中配置并解密 Token（内部使用，字段完整）
func (s *SettingService) loadJenkinsSettings(ctx context.Context) (*model.JenkinsSettings, error) {
	cfg := &model.JenkinsSettings{}
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyJenkins)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return cfg, nil
	}
	if err := setting.Decode(cfg); err != nil {
		return nil, errx.InternalDetail("解析 Jenkins 配置失败: ", err)
	}
	token, err := crypto.DecryptIfEncrypted(cfg.APIToken)
	if err != nil {
		return nil, errx.InternalDetail("解密 Jenkins Token 失败: ", err)
	}
	cfg.APIToken = token
	return cfg, nil
}

// maskJenkinsSettings 对外回显：Token 不回传，仅返回 token_set 标记
func maskJenkinsSettings(cfg *model.JenkinsSettings) *model.JenkinsSettings {
	cfg.TokenSet = cfg.APIToken != ""
	cfg.APIToken = ""
	return cfg
}

// GetJenkinsSettings 返回 Jenkins 配置（Token 脱敏）
func (s *SettingService) GetJenkinsSettings(ctx context.Context) (*model.JenkinsSettings, error) {
	cfg, err := s.loadJenkinsSettings(ctx)
	if err != nil {
		return nil, err
	}
	return maskJenkinsSettings(cfg), nil
}

// GetRuntimeJenkinsSettings 返回库中完整的（未脱敏）Jenkins 配置，
// 供服务启动时回填运行时客户端：库中配置优先于环境变量引导值
func (s *SettingService) GetRuntimeJenkinsSettings(ctx context.Context) (*model.JenkinsSettings, error) {
	return s.loadJenkinsSettings(ctx)
}

type UpdateJenkinsSettingsInput struct {
	URL      string
	Username string
	APIToken string
}

// UpdateJenkinsSettings 保存 Jenkins 配置并热更新（Token 留空表示沿用已保存值）
func (s *SettingService) UpdateJenkinsSettings(ctx context.Context, in UpdateJenkinsSettingsInput) (*model.JenkinsSettings, error) {
	in.URL = strings.TrimSpace(in.URL)
	in.Username = strings.TrimSpace(in.Username)
	if err := validateWebhookURL("Jenkins URL", in.URL); err != nil {
		return nil, err
	}
	existing, err := s.loadJenkinsSettings(ctx)
	if err != nil {
		return nil, err
	}
	if in.APIToken == "" && existing.URL == in.URL && existing.Username == in.Username {
		// Token 留空且地址未变：沿用已保存 Token
		in.APIToken = existing.APIToken
	}
	token, err := crypto.EncryptIfPlain(in.APIToken)
	if err != nil {
		return nil, errx.InternalDetail("加密 Jenkins Token 失败: ", err)
	}
	value, err := model.FromStruct(&model.JenkinsSettings{URL: in.URL, Username: in.Username, APIToken: token})
	if err != nil {
		return nil, err
	}
	setting := &model.SystemSetting{Key: model.SettingKeyJenkins, Value: value}
	if err := s.settings.Upsert(ctx, setting); err != nil {
		return nil, err
	}
	// 热更新 Jenkins 客户端（流水线服务共享同一实例，无需重启）
	s.jenkins.Update(in.URL, in.Username, in.APIToken)
	return s.GetJenkinsSettings(ctx)
}

// TestJenkinsSettings 测试 Jenkins 连接：仅在地址与用户名均未变化时沿用已保存 Token，
// 防止修改 URL 指向攻击者服务器时将已存明文 Token 透传外泄（SSRF 凭据窃取防护）
func (s *SettingService) TestJenkinsSettings(ctx context.Context, in UpdateJenkinsSettingsInput) error {
	in.URL = strings.TrimSpace(in.URL)
	in.Username = strings.TrimSpace(in.Username)
	if in.URL == "" || in.Username == "" || in.APIToken == "" {
		existing, err := s.loadJenkinsSettings(ctx)
		if err != nil {
			return err
		}
		sameURL := in.URL == "" || in.URL == existing.URL
		sameUsername := in.Username == "" || in.Username == existing.Username
		if in.URL == "" {
			in.URL = existing.URL
		}
		if in.Username == "" {
			in.Username = existing.Username
		}
		if in.APIToken == "" {
			if !sameURL || !sameUsername {
				return errx.Validation("修改 Jenkins 地址或用户名测试连接时必须重新填写 API Token")
			}
			in.APIToken = existing.APIToken
		}
	}
	if in.URL == "" {
		return errx.Validation("Jenkins URL 不能为空")
	}
	if err := validateWebhookURL("Jenkins URL", in.URL); err != nil {
		return err
	}
	client := jenkins.NewClient(in.URL, in.Username, in.APIToken)
	if err := client.Ping(ctx); err != nil {
		return errx.Validation(err.Error())
	}
	return nil
}

// LoadJenkinsSettingsOnStartup 启动时优先加载库中的 Jenkins 配置（覆盖 env 初始值）
func (s *SettingService) LoadJenkinsSettingsOnStartup(ctx context.Context) error {
	saved, err := s.loadJenkinsSettings(ctx)
	if err != nil {
		return err
	}
	if saved == nil || saved.URL == "" {
		return nil // 库中无配置，保持 env 初始值
	}
	s.jenkins.Update(saved.URL, saved.Username, saved.APIToken)
	return nil
}

// ---- 出站 Webhook 配置（R27 事件总线） ----

// loadWebhookSettings 读取库中配置并解密 Secret（内部使用，字段完整）
func (s *SettingService) loadWebhookSettings(ctx context.Context) (*model.WebhookSettings, error) {
	cfg := &model.WebhookSettings{}
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyPlatformWebhooks)
	if err != nil {
		return nil, err
	}
	if setting == nil {
		return cfg, nil
	}
	if err := setting.Decode(cfg); err != nil {
		return nil, errx.InternalDetail("解析出站 Webhook 配置失败: ", err)
	}
	secret, err := crypto.DecryptIfEncrypted(cfg.Secret)
	if err != nil {
		return nil, errx.InternalDetail("解密出站 Webhook 密钥失败: ", err)
	}
	cfg.Secret = secret
	return cfg, nil
}

// GetWebhookSettings 返回出站 Webhook 配置（Secret 脱敏）
func (s *SettingService) GetWebhookSettings(ctx context.Context) (*model.WebhookSettings, error) {
	cfg, err := s.loadWebhookSettings(ctx)
	if err != nil {
		return nil, err
	}
	cfg.SecretSet = cfg.Secret != ""
	cfg.Secret = ""
	return cfg, nil
}

// UpdateWebhookSettings 保存出站 Webhook 配置：
// URL 列表逐条校验 http(s) 与 SSRF（内网/回环/云元数据拒绝）；Secret 留空表示沿用已保存值（掩码回显语义）；
// Secret 加密落库。订阅者每次投递前读库，保存即生效
func (s *SettingService) UpdateWebhookSettings(ctx context.Context, in model.WebhookSettings) (*model.WebhookSettings, error) {
	urls := make([]string, 0, len(in.URLs))
	for _, raw := range in.URLs {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return nil, errx.Validation(fmt.Sprintf("Webhook URL 必须以 http:// 或 https:// 开头: %s", u))
		}
		if _, err := url.Parse(u); err != nil {
			return nil, errx.Validation(fmt.Sprintf("Webhook URL 不合法: %s", u))
		}
		if err := validateOutboundTarget("Webhook URL", u); err != nil {
			return nil, err
		}
		urls = append(urls, u)
	}
	in.URLs = urls

	existing, err := s.loadWebhookSettings(ctx)
	if err != nil {
		return nil, err
	}
	if in.Secret == "" && existing.Secret != "" {
		in.Secret = existing.Secret
	}
	if in.Secret, err = crypto.EncryptIfPlain(in.Secret); err != nil {
		return nil, errx.InternalDetail("加密出站 Webhook 密钥失败: ", err)
	}
	value, err := model.FromStruct(in)
	if err != nil {
		return nil, err
	}
	if err := s.settings.Upsert(ctx, &model.SystemSetting{
		Key:   model.SettingKeyPlatformWebhooks,
		Value: value,
	}); err != nil {
		return nil, err
	}
	return s.GetWebhookSettings(ctx)
}

// ---- 平台运行参数 ----

// PlatformSettingsView 平台运行参数响应：生效值 + 环境变量引导默认值
// （Defaults 供前端「恢复默认」回填；Overridden 标记库中是否存在覆盖配置）
type PlatformSettingsView struct {
	Effective  model.PlatformSettings `json:"effective"`
	Defaults   model.PlatformSettings `json:"defaults"`
	Overridden bool                   `json:"overridden"`
}

// SetPlatformRuntime 装配平台运行参数：defaults 为环境变量引导值（库中无
// platform 记录时的生效值），apply 为保存/加载后的热更新回调（可空，测试场景）
func (s *SettingService) SetPlatformRuntime(defaults model.PlatformSettings, apply func(model.PlatformSettings)) {
	s.platformDefaults = defaults
	s.platformApply = apply
}

// PlatformDefaultsFromConfig 从环境变量配置提取平台运行参数引导值；
// 健康分权重无环境变量，固定引导默认各 25
func PlatformDefaultsFromConfig(cfg *config.Config) model.PlatformSettings {
	return model.PlatformSettings{
		MaxInflight:          cfg.Deployment.MaxInflight,
		ApprovalExpireHours:  int(cfg.Notify.ApprovalExpire.Hours()),
		BuildTimeoutMinutes:  cfg.Build.TimeoutMinutes,
		StaleActiveDays:      cfg.Deployment.StaleActiveDays,
		HealthWeightBuild:    25,
		HealthWeightDeploy:   25,
		HealthWeightApproval: 25,
		HealthWeightGitops:   25,
	}
}

// loadPlatformSettings 读取库中覆盖配置：overridden=false 表示库中无记录
func (s *SettingService) loadPlatformSettings(ctx context.Context) (model.PlatformSettings, bool, error) {
	saved := model.PlatformSettings{}
	setting, err := s.settings.FindByKey(ctx, model.SettingKeyPlatform)
	if err != nil {
		return saved, false, err
	}
	if setting == nil {
		return saved, false, nil
	}
	if err := setting.Decode(&saved); err != nil {
		return saved, false, errx.InternalDetail("解析平台运行参数失败: ", err)
	}
	// 历史库记录缺健康分权重字段（解码为全 0）时归一化为默认，回显与生效同口径
	saved.NormalizeHealthWeights()
	return saved, true, nil
}

// GetPlatformSettings 返回平台运行参数生效值（库中覆盖优先，缺省回退引导值）
func (s *SettingService) GetPlatformSettings(ctx context.Context) (*PlatformSettingsView, error) {
	saved, overridden, err := s.loadPlatformSettings(ctx)
	if err != nil {
		return nil, err
	}
	effective := saved
	if !overridden {
		effective = s.platformDefaults
	}
	return &PlatformSettingsView{Effective: effective, Defaults: s.platformDefaults, Overridden: overridden}, nil
}

// validatePlatformSettings 平台运行参数范围校验：上限防误输入（如把并发设成
// 99999 瞬间打满集群）；下限排除无意义值（构建超时低于 5 分钟无实际意义）
func validatePlatformSettings(in model.PlatformSettings) error {
	if in.MaxInflight < 0 || in.MaxInflight > 100 {
		return errx.Validation("发布并发上限须在 0~100 之间（0=不限）")
	}
	if in.ApprovalExpireHours < 1 || in.ApprovalExpireHours > 720 {
		return errx.Validation("审批超时须在 1~720 小时之间")
	}
	if in.BuildTimeoutMinutes < 5 || in.BuildTimeoutMinutes > 480 {
		return errx.Validation("构建超时须在 5~480 分钟之间")
	}
	if in.StaleActiveDays < 0 || in.StaleActiveDays > 365 {
		return errx.Validation("在途部署清理阈值须在 0~365 天之间（0=关闭）")
	}
	// 健康分权重：单项 0~100，可全 0（历史表单/库记录缺字段形态，加载时
	// NormalizeHealthWeights 归一化为各 25）；合成时按实际权重和归一，无求和约束
	weights := []int{in.HealthWeightBuild, in.HealthWeightDeploy, in.HealthWeightApproval, in.HealthWeightGitops}
	for _, w := range weights {
		if w < 0 || w > 100 {
			return errx.Validation("健康分权重每项须在 0~100 之间")
		}
	}
	return nil
}

// UpdatePlatformSettings 保存平台运行参数并立即热更新（并发上限调大即时生效，
// 调小不抢占在途执行只挡新受理；审批窗口对新建审批单生效；构建超时对
// 新构建生效）。库值覆盖环境变量，环境变量不再参与生效链
func (s *SettingService) UpdatePlatformSettings(ctx context.Context, in model.PlatformSettings) (*PlatformSettingsView, error) {
	if err := validatePlatformSettings(in); err != nil {
		return nil, err
	}
	in.NormalizeHealthWeights()
	value, err := model.FromStruct(in)
	if err != nil {
		return nil, err
	}
	if err := s.settings.Upsert(ctx, &model.SystemSetting{
		Key:   model.SettingKeyPlatform,
		Value: value,
	}); err != nil {
		return nil, err
	}
	if s.platformApply != nil {
		s.platformApply(in)
	}
	return &PlatformSettingsView{Effective: in, Defaults: s.platformDefaults, Overridden: true}, nil
}

// LoadPlatformSettingsOnStartup 启动时应用库中的平台运行参数（无记录时应用
// 引导默认值，与各服务构造初始值一致，等效空操作；统一走 apply 保持单一路径）
func (s *SettingService) LoadPlatformSettingsOnStartup(ctx context.Context) error {
	saved, overridden, err := s.loadPlatformSettings(ctx)
	if err != nil {
		return err
	}
	effective := saved
	if !overridden {
		effective = s.platformDefaults
	}
	if s.platformApply != nil {
		s.platformApply(effective)
	}
	return nil
}

// RefreshPlatformSettings 多副本收敛：周期读库，存在覆盖记录时应用到本副本
// （保存副本即时生效，其余副本最迟一个刷新周期收敛）。无覆盖记录时不动作，
// 保持当前运行值——避免旁路副本把已热更新的值拉回引导默认
func (s *SettingService) RefreshPlatformSettings(ctx context.Context) {
	saved, overridden, err := s.loadPlatformSettings(ctx)
	if err != nil {
		return
	}
	if overridden && s.platformApply != nil {
		s.platformApply(saved)
	}
}
