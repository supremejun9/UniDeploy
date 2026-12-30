package handler

import (
	"io"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type SettingHandler struct {
	svc  *service.SettingService
	ldap *service.LDAPService
}

func NewSettingHandler(svc *service.SettingService, ldapSvc *service.LDAPService) *SettingHandler {
	return &SettingHandler{svc: svc, ldap: ldapSvc}
}

type NotificationSettingsRequest struct {
	Enabled            bool   `json:"enabled" example:"true"`
	DingTalkWebhookURL string `json:"dingtalk_webhook_url" example:"https://oapi.dingtalk.com/robot/send?access_token=xxx"`
	DingTalkSecret     string `json:"dingtalk_secret" example:"SECxxx"`
	FeishuWebhookURL   string `json:"feishu_webhook_url" example:"https://open.feishu.cn/open-apis/bot/v2/hook/xxx"`
	FeishuSecret       string `json:"feishu_secret" example:"xxx"`
	WecomWebhookURL    string `json:"wecom_webhook_url" example:"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx"`
	ExternalURL        string `json:"external_url" example:"https://unideploy.example.com"`
}

type TestNotificationRequest struct {
	NotificationSettingsRequest
	Channel string `json:"channel"` // dingtalk | feishu | wecom | all
}

// GetNotifications
//
//	@Summary		通知配置
//	@Description	返回 IM 通知渠道配置（存库热更新，非环境变量）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=model.NotificationSettings}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/settings/notifications [get]
func (h *SettingHandler) GetNotifications(c *gin.Context) {
	settings, err := h.svc.GetNotificationSettings(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, settings)
}

// UpdateNotifications
//
//	@Summary		更新通知配置
//	@Description	保存通知渠道配置并立即生效（无需重启）；enabled=true 时至少配置一个渠道
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		NotificationSettingsRequest							true	"通知配置"
//	@Success		200		{object}	response.Envelope{data=model.NotificationSettings}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/notifications [put]
func (h *SettingHandler) UpdateNotifications(c *gin.Context) {
	var req NotificationSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdateNotificationSettings(c.Request.Context(), model.NotificationSettings{
		Enabled:            req.Enabled,
		DingTalkWebhookURL: req.DingTalkWebhookURL,
		DingTalkSecret:     req.DingTalkSecret,
		FeishuWebhookURL:   req.FeishuWebhookURL,
		FeishuSecret:       req.FeishuSecret,
		WecomWebhookURL:    req.WecomWebhookURL,
		ExternalURL:        req.ExternalURL,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// TestNotifications POST /api/v1/settings/notifications/test
func (h *SettingHandler) TestNotifications(c *gin.Context) {
	var req TestNotificationRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
			response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
			return
		}
	}
	results, err := h.svc.TestNotificationSettingsDetailed(c.Request.Context(), model.NotificationSettings{
		Enabled:            req.Enabled,
		DingTalkWebhookURL: req.DingTalkWebhookURL,
		DingTalkSecret:     req.DingTalkSecret,
		FeishuWebhookURL:   req.FeishuWebhookURL,
		FeishuSecret:       req.FeishuSecret,
		WecomWebhookURL:    req.WecomWebhookURL,
		ExternalURL:        req.ExternalURL,
	}, req.Channel)
	if err != nil {
		response.Fail(c, err)
		return
	}
	allOK := true
	for _, r := range results {
		if !r.OK {
			allOK = false
			break
		}
	}
	msg := "测试通知发送成功"
	if !allOK {
		msg = "部分通知渠道测试发送失败"
	}
	response.OK(c, gin.H{"ok": allOK, "message": msg, "results": results})
}

// ListExpiringCredentials GET /api/v1/settings/expiring-credentials?days=7
func (h *SettingHandler) ListExpiringCredentials(c *gin.Context) {
	days := 7
	if raw := c.Query("days"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			response.Fail(c, errx.Validation("days 必须为正整数"))
			return
		}
		days = parsed
	}
	res, err := h.svc.ListExpiringCredentials(c.Request.Context(), days)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// ---- Jenkins 全局配置 ----

type JenkinsSettingsRequest struct {
	URL      string `json:"url" example:"https://jenkins.example.com"`
	Username string `json:"username" example:"admin"`
	APIToken string `json:"api_token" example:"xxx"`
}

// GetJenkinsConfig
//
//	@Summary		Jenkins 全局配置
//	@Description	返回 Jenkins 对接配置（API Token 脱敏，仅返回 token_set 标记）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=model.JenkinsSettings}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/settings/jenkins [get]
func (h *SettingHandler) GetJenkinsConfig(c *gin.Context) {
	cfg, err := h.svc.GetJenkinsSettings(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cfg)
}

// UpdateJenkinsConfig
//
//	@Summary		更新 Jenkins 全局配置
//	@Description	保存 Jenkins URL/用户名/API Token（加密存储），保存后立即生效（热更新，无需重启）；api_token 留空表示沿用已保存值
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		JenkinsSettingsRequest									true	"Jenkins 配置"
//	@Success		200		{object}	response.Envelope{data=model.JenkinsSettings}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/jenkins [put]
func (h *SettingHandler) UpdateJenkinsConfig(c *gin.Context) {
	var req JenkinsSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdateJenkinsSettings(c.Request.Context(), service.UpdateJenkinsSettingsInput{
		URL:      req.URL,
		Username: req.Username,
		APIToken: req.APIToken,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// TestJenkinsConfig
//
//	@Summary		测试 Jenkins 连接
//	@Description	使用提交的配置（或已保存配置）调用 Jenkins API 验证连通性与认证
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		JenkinsSettingsRequest	false	"Jenkins 配置（可省略，省略时使用已保存配置）"
//	@Success		200		{object}	response.Envelope	"连接成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"连接失败或参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/jenkins/test [post]
func (h *SettingHandler) TestJenkinsConfig(c *gin.Context) {
	var req JenkinsSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.svc.TestJenkinsSettings(c.Request.Context(), service.UpdateJenkinsSettingsInput{
		URL:      req.URL,
		Username: req.Username,
		APIToken: req.APIToken,
	}); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "message": "Jenkins 连接成功"})
}

// GetWebhookSettings
//
//	@Summary		出站 Webhook 配置
//	@Description	返回平台事件出站 Webhook 配置（R27 事件总线；密钥脱敏）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=model.WebhookSettings}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/settings/webhooks [get]
func (h *SettingHandler) GetWebhookSettings(c *gin.Context) {
	settings, err := h.svc.GetWebhookSettings(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, settings)
}

// UpdateWebhookSettings
//
//	@Summary		更新出站 Webhook 配置
//	@Description	保存平台事件出站 Webhook 配置（URL 列表 + HMAC 签名密钥，保存即生效）
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		model.WebhookSettings							true	"Webhook 配置"
//	@Success		200		{object}	response.Envelope{data=model.WebhookSettings}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/webhooks [put]
func (h *SettingHandler) UpdateWebhookSettings(c *gin.Context) {
	var req model.WebhookSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdateWebhookSettings(c.Request.Context(), req)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// ---- 平台运行参数 ----

type PlatformSettingsRequest struct {
	MaxInflight         int `json:"max_inflight" example:"10"`
	ApprovalExpireHours int `json:"approval_expire_hours" example:"48"`
	BuildTimeoutMinutes int `json:"build_timeout_minutes" example:"30"`
	StaleActiveDays     int `json:"stale_active_days" example:"7"`
	// 交付健康分四维权重（%）：前端一直随保存提交，漏收会把已配置权重
	// 静默清零（全 0 归一化回各 25）
	HealthWeightBuild    int `json:"health_weight_build" example:"25"`
	HealthWeightDeploy   int `json:"health_weight_deploy" example:"25"`
	HealthWeightApproval int `json:"health_weight_approval" example:"25"`
	HealthWeightGitops   int `json:"health_weight_gitops" example:"25"`
}

// GetPlatformSettings
//
//	@Summary		平台运行参数
//	@Description	返回平台运行参数生效值与环境变量引导默认值（Defaults 供「恢复默认」回填）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=service.PlatformSettingsView}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope	"未认证"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/settings/platform [get]
func (h *SettingHandler) GetPlatformSettings(c *gin.Context) {
	view, err := h.svc.GetPlatformSettings(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, view)
}

// UpdatePlatformSettings
//
//	@Summary		更新平台运行参数
//	@Description	保存平台运行参数并立即热更新（并发上限调大即时放行排队受理，调小不抢占在途执行；审批窗口对新建审批单生效；构建超时对新构建生效）
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		PlatformSettingsRequest								true	"平台运行参数"
//	@Success		200		{object}	response.Envelope{data=service.PlatformSettingsView}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Router			/api/v1/settings/platform [put]
func (h *SettingHandler) UpdatePlatformSettings(c *gin.Context) {
	var req PlatformSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdatePlatformSettings(c.Request.Context(), model.PlatformSettings{
		MaxInflight:          req.MaxInflight,
		ApprovalExpireHours:  req.ApprovalExpireHours,
		BuildTimeoutMinutes:  req.BuildTimeoutMinutes,
		StaleActiveDays:      req.StaleActiveDays,
		HealthWeightBuild:    req.HealthWeightBuild,
		HealthWeightDeploy:   req.HealthWeightDeploy,
		HealthWeightApproval: req.HealthWeightApproval,
		HealthWeightGitops:   req.HealthWeightGitops,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// ---- DevSecOps 安全扫描集成全局配置 ----

type TestSecurityScannerRequest struct {
	Target   string                          `json:"target"` // murphysec | sonarqube | monkeycode | obs
	Settings *model.SecurityScannersSettings `json:"settings,omitempty"`
}

// GetSecurityScanners GET /api/v1/settings/security-scanners
func (h *SettingHandler) GetSecurityScanners(c *gin.Context) {
	cfg, err := h.svc.GetSecurityScannersSettings(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cfg)
}

// UpdateSecurityScanners PUT /api/v1/settings/security-scanners
func (h *SettingHandler) UpdateSecurityScanners(c *gin.Context) {
	var req model.SecurityScannersSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	saved, err := h.svc.UpdateSecurityScannersSettings(c.Request.Context(), req)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, saved)
}

// TestSecurityScanner POST /api/v1/settings/security-scanners/test
func (h *SettingHandler) TestSecurityScanner(c *gin.Context) {
	var req TestSecurityScannerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	res, err := h.svc.TestSecurityScannerConnection(c.Request.Context(), req.Target, req.Settings)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// GetSecurityScannersSummary GET /api/v1/settings/security-scanners-summary
func (h *SettingHandler) GetSecurityScannersSummary(c *gin.Context) {
	res, err := h.svc.GetSecurityScannersSummary(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
