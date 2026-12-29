package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/webhook"
	"github.com/unideploy/unideploy/pkg/logger"
	_ "github.com/unideploy/unideploy/pkg/response"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// WebhookHandler 接收 ArgoCD Webhook 与 GitOps 配置仓 Webhook：
//   - ArgoCD：快速更新部署记录状态（轮询保留为降级兜底），提取 unideploy.io/environment-id 与 spec.source.repoURL 消除同名应用日志歧义；
//   - GitOps：当推送仓库匹配已注册的 GitOps 配置仓或变更文件包含 envs/<env>/<app>/... 时，异步立即触发配置快照同步与漂移缓存失效。
type WebhookHandler struct {
	svc               *service.DeploymentService
	pipelineSvc       *service.PipelineService
	token             string
	gitSecret         string
	replay            *webhook.ReplayGuard
	gitOpsRepoMatcher func(ctx context.Context, repoURLs []string) bool
	onGitOpsRepoPush  func(ctx context.Context)
	onGitOpsPushEvent func(ctx context.Context, event *webhook.GitPushEvent)
}

func NewWebhookHandler(svc *service.DeploymentService, token string) *WebhookHandler {
	return &WebhookHandler{svc: svc, token: token, replay: webhook.NewReplayGuard(webhook.DefaultReplayTTL)}
}

// SetGitWebhookSecret 注入 Git Webhook 签名校验密钥（POST /api/v1/webhooks/gitops 使用）。
func (h *WebhookHandler) SetGitWebhookSecret(secret string) {
	h.gitSecret = secret
}

// SetPipelineService 可选注入流水线服务（使 /api/v1/webhooks/gitops 与 /api/v1/webhooks/git 行为对齐）。
func (h *WebhookHandler) SetPipelineService(svc *service.PipelineService) {
	h.pipelineSvc = svc
}

// SetGitOpsRepoMatcher 注入配置仓 URL 匹配器（命中平台已登记的 GitOps 配置仓或活跃绑定仓库）。
func (h *WebhookHandler) SetGitOpsRepoMatcher(fn func(ctx context.Context, repoURLs []string) bool) {
	h.gitOpsRepoMatcher = fn
}

// SetOnGitOpsRepoPush 注入配置仓推送后的异步即时同步回调（如 appSvc.SyncDeploymentConfigSnapshots + dashboardSvc.InvalidateDriftCache）。
func (h *WebhookHandler) SetOnGitOpsRepoPush(fn func(ctx context.Context)) {
	h.onGitOpsRepoPush = fn
}

// SetOnGitOpsPushEvent 注入携带完整推送事件的配置仓同步回调（可按变更路径精准重置受影响应用的快照刷新时间）。
func (h *WebhookHandler) SetOnGitOpsPushEvent(fn func(ctx context.Context, event *webhook.GitPushEvent)) {
	h.onGitOpsPushEvent = fn
}

// argoCDWebhookContextKey 承载 ArgoCD Webhook 提取的环境与仓库溯源元数据（§5.5 Guardrail ④）
type argoCDWebhookContextKey struct{}

// ArgoCDWebhookMeta 从 ArgoCD Application Webhook 载荷提取的附加消除歧义元数据。
type ArgoCDWebhookMeta struct {
	EnvironmentID  string
	RepoURL        string
	Path           string
	TargetRevision string
}

// ArgoCDWebhookMetaFromContext 从 context 读取 ArgoCD Webhook 附加的环境与仓库元数据。
func ArgoCDWebhookMetaFromContext(ctx context.Context) ArgoCDWebhookMeta {
	if ctx == nil {
		return ArgoCDWebhookMeta{}
	}
	if meta, ok := ctx.Value(argoCDWebhookContextKey{}).(ArgoCDWebhookMeta); ok {
		return meta
	}
	return ArgoCDWebhookMeta{}
}

func extractArgoCDWebhookMeta(body []byte) ArgoCDWebhookMeta {
	type sourceSpec struct {
		RepoURL        string `json:"repoURL"`
		Path           string `json:"path"`
		TargetRevision string `json:"targetRevision"`
	}
	type appEnvelope struct {
		Metadata struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Source  *sourceSpec  `json:"source"`
			Sources []sourceSpec `json:"sources"`
		} `json:"spec"`
	}
	var raw struct {
		Application *appEnvelope `json:"application"`
		App         *appEnvelope `json:"app"`
		Metadata    struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Source  *sourceSpec  `json:"source"`
			Sources []sourceSpec `json:"sources"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return ArgoCDWebhookMeta{}
	}
	target := &appEnvelope{
		Metadata: raw.Metadata,
		Spec:     raw.Spec,
	}
	if raw.Application != nil {
		target = raw.Application
	} else if raw.App != nil {
		target = raw.App
	}
	var meta ArgoCDWebhookMeta
	if target.Metadata.Labels != nil {
		meta.EnvironmentID = strings.TrimSpace(target.Metadata.Labels["unideploy.io/environment-id"])
	}
	if meta.EnvironmentID == "" && target.Metadata.Annotations != nil {
		meta.EnvironmentID = strings.TrimSpace(target.Metadata.Annotations["unideploy.io/environment-id"])
	}
	var src *sourceSpec
	if target.Spec.Source != nil {
		src = target.Spec.Source
	} else if len(target.Spec.Sources) > 0 {
		src = &target.Spec.Sources[0]
	}
	if src != nil {
		meta.RepoURL = strings.TrimSpace(src.RepoURL)
		meta.Path = strings.TrimSpace(src.Path)
		meta.TargetRevision = strings.TrimSpace(src.TargetRevision)
	}
	return meta
}

// HasGitOpsEnvPath 判断推送变更文件列表中是否包含标准 GitOps 环境目录文件（envs/<env>/<app>/...）。
func HasGitOpsEnvPath(changedFiles []string) bool {
	for _, raw := range changedFiles {
		clean := strings.Trim(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
		clean = strings.TrimPrefix(clean, "./")
		parts := strings.Split(clean, "/")
		// 标准布局至少包含 envs/<env>/<app>/<file> 4 段（且 env 与 app 非空）
		if len(parts) >= 4 && parts[0] == "envs" && parts[1] != "" && parts[2] != "" {
			return true
		}
	}
	return false
}

// MaybeTriggerGitOpsSync 若推送事件命中 GitOps 配置仓 URL 或包含 envs/<env>/<app>/... 变更，
// 异步触发部署配置快照同步与漂移缓存失效，返回是否已触发异步同步。
func (h *WebhookHandler) MaybeTriggerGitOpsSync(event *webhook.GitPushEvent) bool {
	if h == nil || event == nil || event.IsTag {
		return false
	}
	if h.onGitOpsRepoPush == nil && h.onGitOpsPushEvent == nil {
		return false
	}
	matched := HasGitOpsEnvPath(event.ChangedFiles)
	if !matched && h.gitOpsRepoMatcher != nil {
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		matched = h.gitOpsRepoMatcher(checkCtx, event.RepoURLs)
		cancel()
	}
	if !matched {
		return false
	}
	evCopy := *event
	safego.Go("webhook.gitopsConfigSync", func() {
		syncCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if h.onGitOpsPushEvent != nil {
			h.onGitOpsPushEvent(syncCtx, &evCopy)
		}
		if h.onGitOpsRepoPush != nil {
			h.onGitOpsRepoPush(syncCtx)
		}
	})
	return true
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
	meta := extractArgoCDWebhookMeta(body)
	ctx := context.WithValue(c.Request.Context(), argoCDWebhookContextKey{}, meta)

	rec, handled, err := h.svc.HandleArgoCDStatusChange(ctx, event.Application)
	resolvedEnvID := meta.EnvironmentID
	if resolvedEnvID == "" && rec != nil {
		resolvedEnvID = rec.EnvironmentID
	}
	if err != nil {
		logger.L.Warn("处理 ArgoCD Webhook 失败",
			zap.String("application", event.Application),
			zap.String("environment_id", resolvedEnvID),
			zap.String("repo_url", meta.RepoURL),
			zap.String("health", event.Health),
			zap.String("sync", event.Sync),
			zap.Error(err),
		)
		// ArgoCD 期望 2xx 表示已接收；内部处理失败时记录日志并返回 200，交由轮询兜底
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "accepted"})
		return
	}
	if !handled {
		logger.L.Info("ArgoCD Webhook 未推进部署状态",
			zap.String("application", event.Application),
			zap.String("environment_id", resolvedEnvID),
			zap.String("repo_url", meta.RepoURL),
			zap.String("health", event.Health),
			zap.String("sync", event.Sync),
		)
	} else {
		logger.L.Info("ArgoCD Webhook 已推进部署状态",
			zap.String("application", event.Application),
			zap.String("environment_id", resolvedEnvID),
			zap.String("repo_url", meta.RepoURL),
			zap.String("health", event.Health),
			zap.String("sync", event.Sync),
		)
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "message": "accepted"})
}

// GitOps
//
//	@Summary		GitOps 配置仓 Webhook
//	@Description	接收 GitLab / GitHub 配置仓 push 事件，即时异步同步外部 Git 变更快照并失效漂移缓存（同时兼容源码仓流水线触发）
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Router			/api/v1/webhooks/gitops [post]
func (h *WebhookHandler) GitOps(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": 40001, "message": "读取请求体失败"})
		return
	}
	if err := webhook.ValidateGitWebhook(h.gitSecret, body, c.Request.Header); err != nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 40101, "message": "Git Webhook 签名校验失败"})
		return
	}
	if id := webhook.DeliveryID(c.Request.Header); id != "" && h.replay.Seen(id) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "message": "duplicate delivery ignored", "data": gin.H{"triggered": 0, "gitops_synced": false}})
		return
	}
	event, err := webhook.ParseGitPushPayload(body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	triggered := 0
	gitopsSynced := false
	if event != nil {
		gitopsSynced = h.MaybeTriggerGitOpsSync(event)
		if h.pipelineSvc != nil {
			runs, perr := h.pipelineSvc.HandleGitWebhook(c.Request.Context(), *event)
			if perr != nil {
				logger.L.Warn("处理 GitOps Webhook 关联流水线触发失败", zap.Strings("repos", event.RepoURLs), zap.Error(perr))
			}
			triggered = len(runs)
		}
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "message": "accepted", "data": gin.H{"triggered": triggered, "gitops_synced": gitopsSynced}})
}
