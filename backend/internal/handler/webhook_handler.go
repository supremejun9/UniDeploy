package handler

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/webhook"
	"github.com/unideploy/unideploy/pkg/logger"
	_ "github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

// WebhookHandler 接收 ArgoCD Webhook，快速更新部署记录状态；
// 轮询保留为降级方案：Webhook 未到达时由异步轮询兜底。
type WebhookHandler struct {
	svc    *service.DeploymentService
	token  string
	replay *webhook.ReplayGuard
}

func NewWebhookHandler(svc *service.DeploymentService, token string) *WebhookHandler {
	return &WebhookHandler{svc: svc, token: token, replay: webhook.NewReplayGuard(webhook.DefaultReplayTTL)}
}

// ArgoCD
//
//	@Summary		ArgoCD Webhook
//	@Description	接收 ArgoCD 应用状态变化事件，快速更新对应部署记录状态（需 X-ArgoCD-Webhook-Token 头）
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Param			X-ArgoCD-Webhook-Token	header	string	true	"Webhook 令牌"
//	@Success		200	{object}	response.Envelope	"已处理"
//	@Failure		401	{object}	response.ErrorEnvelope	"令牌校验失败"
//	@Failure		400	{object}	response.ErrorEnvelope	"Payload 无法解析"
//	@Router			/api/v1/webhooks/argocd [post]
func (h *WebhookHandler) ArgoCD(c *gin.Context) {
	if !argocd.ValidateWebhookToken(c.GetHeader("X-ArgoCD-Webhook-Token"), h.token) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 40101, "message": "Webhook 令牌校验失败"})
		return
	}
	// 投递一次性消费（评测 P1-1）：ArgoCD 转发上游 GitHub/GitLab 投递 ID，
	// 重放请求携带相同 ID，窗口内第二次消费直接拒绝
	if id := webhook.DeliveryID(c.Request.Header); id != "" && h.replay.Seen(id) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "duplicate delivery ignored"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": 40001, "message": "读取请求体失败"})
		return
	}
	event, err := argocd.ParseWebhookPayload(body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	_, handled, err := h.svc.HandleArgoCDStatusChange(c.Request.Context(), event.Application, event.Health, event.Sync)
	if err != nil {
		logger.L.Warn("处理 ArgoCD Webhook 失败",
			zap.String("application", event.Application),
			zap.String("health", event.Health),
			zap.String("sync", event.Sync),
			zap.Error(err),
		)
		// ArgoCD 期望 2xx 表示已接收；内部处理失败时记录日志并返回 200，交由轮询兜底
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "accepted"})
		return
	}
	if !handled {
		logger.L.Info("ArgoCD Webhook 无匹配的进行中部署",
			zap.String("application", event.Application),
			zap.String("health", event.Health),
			zap.String("sync", event.Sync),
		)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "message": "accepted"})
}
