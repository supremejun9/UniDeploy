package handler

import (
	"crypto/subtle"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/webhook"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

type PipelineHandler struct {
	svc          *service.PipelineService
	members      *service.ApplicationMemberService
	gitSecret    string
	jenkinsToken string
	// openCallbackToken 通用 CI 回调共享令牌（Header X-UniDeploy-Token）
	openCallbackToken string
}

func NewPipelineHandler(svc *service.PipelineService, members *service.ApplicationMemberService, gitWebhookSecret string, jenkinsWebhookToken string, openCallbackToken string) *PipelineHandler {
	h := &PipelineHandler{svc: svc, members: members}
	h.gitSecret = gitWebhookSecret
	h.jenkinsToken = jenkinsWebhookToken
	h.openCallbackToken = openCallbackToken
	return h
}

type UpsertPipelineRequest struct {
	JenkinsJob    string            `json:"jenkins_job_name" binding:"required" example:"user-service/build"`
	JenkinsParams map[string]string `json:"jenkins_params" example:"BRANCH:main"`
	AutoTrigger   bool              `json:"auto_trigger" example:"true"`
}

// requireAppVisible 应用流水线接口的归属判定（R01）：应用不存在或无归属统一 404
func (h *PipelineHandler) requireAppVisible(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), applicationID, user.ID, user.Role == model.RoleAdmin); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// UpsertForApplication
//
//	@Summary		配置应用流水线
//	@Description	为应用关联 Jenkins Job（同一应用重复提交即更新），仅 admin/ops 可操作
//	@Tags			流水线
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"应用 ID（UUID）"
//	@Param			request	body		UpsertPipelineRequest						true	"流水线配置"
//	@Success		200		{object}	response.Envelope{data=model.Pipeline}		"更新成功"
//	@Success		201		{object}	response.Envelope{data=model.Pipeline}		"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		404		{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/pipeline [post]
func (h *PipelineHandler) UpsertForApplication(c *gin.Context) {
	var req UpsertPipelineRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	pipeline, created, err := h.svc.UpsertForApplication(c.Request.Context(), c.Param("id"), service.UpsertPipelineInput{
		JenkinsJob:    req.JenkinsJob,
		JenkinsParams: req.JenkinsParams,
		AutoTrigger:   req.AutoTrigger,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	if created {
		response.Created(c, pipeline)
		return
	}
	response.OK(c, pipeline)
}

// GetForApplication
//
//	@Summary		获取应用流水线配置
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string									true	"应用 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.Pipeline}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"应用或流水线不存在"
//	@Router			/api/v1/applications/{id}/pipeline [get]
func (h *PipelineHandler) GetForApplication(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	pipeline, err := h.svc.GetForApplication(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, pipeline)
}

type TriggerBuildRequest struct {
	Parameters map[string]string `json:"parameters" example:"BRANCH:feature/login"`
}

// requirePipelineVisible 按流水线 ID 操作接口的归属判定（R01）：pipeline→应用无归属统一 404
func (h *PipelineHandler) requirePipelineVisible(c *gin.Context, pipelineID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequirePipelineVisible(c.Request.Context(), pipelineID, user.ID, user.Role == model.RoleAdmin); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// requirePipelineRunVisible 按构建记录 ID 操作接口的归属判定（R01）：run→pipeline→应用无归属统一 404
func (h *PipelineHandler) requirePipelineRunVisible(c *gin.Context, runID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequirePipelineRunVisible(c.Request.Context(), runID, user.ID, user.Role == model.RoleAdmin); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// TriggerBuild
//
//	@Summary		手动触发构建
//	@Description	触发 Jenkins 构建（parameters 覆盖流水线默认参数），返回 pending 运行记录并异步跟踪
//	@Tags			流水线
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"流水线 ID（UUID）"
//	@Param			request	body		TriggerBuildRequest								false	"构建参数覆盖"
//	@Success		201		{object}	response.Envelope{data=model.PipelineRun}		"构建已触发"
//	@Failure		400		{object}	response.ErrorEnvelope	"Jenkins 凭证或权限错误（保留平台登录）"
//	@Failure		404		{object}	response.ErrorEnvelope	"流水线或 Jenkins Job 不存在"
//	@Failure		503		{object}	response.ErrorEnvelope	"Jenkins 未配置或调用失败；data 携带 run_id/request_id/failure_detail（脱敏失败诊断）"
//	@Router			/api/v1/pipelines/{id}/build [post]
func (h *PipelineHandler) TriggerBuild(c *gin.Context) {
	var req TriggerBuildRequest
	if err := c.ShouldBindJSON(&req); err != nil && err.Error() != "EOF" {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requirePipelineVisible(c, c.Param("id")) {
		return
	}
	user := middleware.GetUser(c)
	run, err := h.svc.TriggerBuild(c.Request.Context(), c.Param("id"), req.Parameters, user.Username)
	if err != nil {
		// 触发失败：返回安全的失败诊断与追踪编号（已脱敏），
		// 前端凭 run_id 直接打开对应失败记录，无需从列表猜“最新一条”
		var terr *service.PipelineTriggerError
		if errors.As(err, &terr) {
			response.FailWithData(c, err, gin.H{
				"run_id":         terr.RunID,
				"request_id":     terr.RequestID,
				"failure_detail": terr.Detail,
			})
			return
		}
		response.Fail(c, err)
		return
	}
	response.Created(c, run)
}

// GetGitRefs
//
//	@Summary		应用源码仓分支/Tag 列表
//	@Description	读取应用源码仓库的分支与 Tag 列表（触发构建的 TAG 下拉数据源），需平台配置对应 GitLab 接入
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string											true	"应用 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=service.GitRefs}	"成功"
//	@Failure		400	{object}	response.ErrorEnvelope	"无法读取（未配置仓库地址或 GitLab 接入）"
//	@Router			/api/v1/applications/{id}/git-refs [get]
func (h *PipelineHandler) GetGitRefs(c *gin.Context) {
	refs, err := h.svc.ListGitRefs(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, refs)
}

// ListRuns
//
//	@Summary		构建历史列表
//	@Description	分页返回流水线构建记录；/pipelines/{id}/runs 返回单条流水线的构建，/pipeline-runs 聚合返回全部（可按 pipeline_id/status 筛选）
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			query		string													false	"按流水线 ID 筛选（UUID，聚合路由使用）"
//	@Param			status		query		string													false	"按状态筛选"
//	@Param			page		query		int														false	"页码"	default(1)
//	@Param			page_size	query		int														false	"每页数量（1-100）"	default(10)
//	@Success		200			{object}	response.Envelope{data=repository.PipelineRunListResult}	"成功"
//	@Router			/api/v1/pipelines/{id}/runs [get]
//	@Router			/api/v1/pipeline-runs [get]
func (h *PipelineHandler) ListRuns(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "10"))
	pipelineID := c.Param("id")
	if pipelineID == "" {
		pipelineID = c.Query("pipeline_id")
	}
	// 单流水线构建历史（/pipelines/:id/runs）：按 pipeline→应用归属校验；
	// 聚合路由（/pipeline-runs 无 pipeline_id）维持 pipelines:view 权限语义
	if pipelineID != "" && !h.requirePipelineVisible(c, pipelineID) {
		return
	}
	filter := repository.PipelineRunListFilter{
		PipelineID: pipelineID,
		Status:     c.Query("status"),
		Page:       page,
		PageSize:   pageSize,
	}
	if v := c.Query("created_after"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.Fail(c, errx.Validation("created_after 需为 RFC3339 格式"))
			return
		}
		filter.CreatedAfter = &t
	}
	result, err := h.svc.ListRuns(c.Request.Context(), filter)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// GetRunStatus
//
//	@Summary		构建状态
//	@Description	返回构建运行记录；pending/running 时同步刷新一次 Jenkins 状态
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string										true	"运行记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.PipelineRun}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"运行记录不存在"
//	@Router			/api/v1/pipeline-runs/{id}/status [get]
func (h *PipelineHandler) GetRunStatus(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	run, err := h.svc.GetRunStatus(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, run)
}

// GetRunLogs
//
//	@Summary		构建日志（增量）
//	@Description	按 since 偏移增量返回构建日志行；前端轮询时透传上一次返回的 next
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"运行记录 ID（UUID）"
//	@Param			since	query		int											false	"日志起始偏移（上次返回的 next）"	default(0)
//	@Success		200		{object}	response.Envelope{data=service.RunLogsResult}	"成功"
//	@Failure		404		{object}	response.ErrorEnvelope	"运行记录不存在"
//	@Router			/api/v1/pipeline-runs/{id}/logs [get]
func (h *PipelineHandler) GetRunLogs(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	since, _ := strconv.Atoi(c.DefaultQuery("since", "0"))
	result, err := h.svc.GetRunLogs(c.Request.Context(), c.Param("id"), since)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// JenkinsCallback
//
//	@Summary		Jenkins 构建回调
//	@Description	接收 Jenkins Notification 插件回调，更新对应运行记录状态
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	response.Envelope	"已处理"
//	@Failure		400	{object}	response.ErrorEnvelope	"Payload 无法解析"
//	@Router			/api/v1/webhooks/jenkins [post]
func (h *PipelineHandler) JenkinsCallback(c *gin.Context) {
	// 共享令牌校验（fail-closed）：未配置 JENKINS_WEBHOOK_TOKEN 时一律拒绝，
	// 防止任意第三方伪造构建状态（污染交付记录，甚至绕过未来的构建门禁）
	if h.jenkinsToken == "" {
		c.AbortWithStatusJSON(401, gin.H{"code": 40101, "message": "Jenkins 回调未配置令牌（服务端需设置 JENKINS_WEBHOOK_TOKEN）"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-UniDeploy-Token")), []byte(h.jenkinsToken)) != 1 {
		c.AbortWithStatusJSON(401, gin.H{"code": 40101, "message": "Jenkins 回调令牌无效"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": "读取请求体失败"})
		return
	}
	jobName, buildID, phase, status, err := jenkins.ParseNotificationPayload(body)
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	updated, err := h.svc.HandleJenkinsCallback(c.Request.Context(), jobName, buildID, phase, status)
	if err != nil {
		logger.L.Warn("处理 Jenkins 回调失败", zap.String("job", jobName), zap.Int("build", buildID), zap.Error(err))
	}
	if !updated {
		logger.L.Info("Jenkins 回调无匹配的进行中构建", zap.String("job", jobName), zap.Int("build", buildID))
	}
	c.JSON(200, gin.H{"code": 0, "message": "accepted"})
}

// OpenCICallbackRequest 通用 CI 构建回调请求：允许 GitLab CI、GitHub Actions、
// Tekton 等任意构建系统在构建结束后回调 UniDeploy 推进流水线状态
type OpenCICallbackRequest struct {
	// PipelineID UniDeploy 流水线 ID（UUID）
	PipelineID string `json:"pipeline_id" binding:"required"`
	// Status 构建结果：success / failed / running / aborted
	Status string `json:"status" binding:"required" example:"success"`
	// ImageTag 构建产出的镜像 Tag（可选，写入运行参数 IMAGE_TAG）
	ImageTag string `json:"image_tag" example:"v1.2.3"`
	// BuildLog 构建日志（可选，保存为日志快照，超长保留尾部）
	BuildLog string `json:"build_log"`
}

// OpenCallback
//
//	@Summary		通用 CI 构建回调
//	@Description	开放标准 JSON 回调接口：按 pipeline_id 推进最新进行中的构建记录状态，
//	@Description	与 Jenkins Notification 插件格式解耦。需携带 X-UniDeploy-Token（OPEN_CI_CALLBACK_TOKEN）
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Param			X-UniDeploy-Token	header	string					true	"回调共享令牌"
//	@Param			request				body	OpenCICallbackRequest	true	"回调载荷"
//	@Success		200					{object}	response.Envelope	"已处理"
//	@Failure		400					{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		401					{object}	response.ErrorEnvelope	"回调令牌缺失或无效"
//	@Router			/api/v1/open/pipelines/callback [post]
func (h *PipelineHandler) OpenCallback(c *gin.Context) {
	// 共享令牌校验（fail-closed）：未配置 OPEN_CI_CALLBACK_TOKEN 时一律拒绝，
	// 防止任意第三方伪造构建状态推进部署链条
	if h.openCallbackToken == "" {
		c.AbortWithStatusJSON(401, gin.H{"code": 40101, "message": "通用 CI 回调未配置令牌（服务端需设置 OPEN_CI_CALLBACK_TOKEN）"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-UniDeploy-Token")), []byte(h.openCallbackToken)) != 1 {
		c.AbortWithStatusJSON(401, gin.H{"code": 40101, "message": "通用 CI 回调令牌无效"})
		return
	}
	var req OpenCICallbackRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": "参数校验失败: " + err.Error()})
		return
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	switch status {
	case model.PipelineRunStatusPending, model.PipelineRunStatusRunning,
		model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted:
	default:
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": "status 仅支持 success/failed/running/aborted"})
		return
	}
	updated, err := h.svc.HandleCICallback(c.Request.Context(), req.PipelineID, status, strings.TrimSpace(req.ImageTag), req.BuildLog)
	if err != nil {
		logger.L.Warn("处理通用 CI 回调失败", zap.String("pipeline", req.PipelineID), zap.Error(err))
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	if !updated {
		logger.L.Info("通用 CI 回调无匹配的进行中构建", zap.String("pipeline", req.PipelineID), zap.String("status", status))
	}
	c.JSON(200, gin.H{"code": 0, "message": "accepted", "data": gin.H{"updated": updated}})
}

// GitWebhook
//
//	@Summary		Git Webhook
//	@Description	接收 GitHub / GitLab push 事件，按仓库匹配开启自动触发的流水线并触发构建
//	@Tags			Webhook
//	@Accept			json
//	@Produce		json
//	@Param			X-Hub-Signature-256	header	string	false	"GitHub 签名"
//	@Param			X-Gitlab-Token		header	string	false	"GitLab 令牌"
//	@Success		200	{object}	response.Envelope	"已处理"
//	@Failure		401	{object}	response.ErrorEnvelope	"签名校验失败"
//	@Failure		400	{object}	response.ErrorEnvelope	"Payload 无法解析"
//	@Router			/api/v1/webhooks/git [post]
func (h *PipelineHandler) GitWebhook(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": "读取请求体失败"})
		return
	}
	if err := webhook.ValidateGitWebhook(h.gitSecret, body, c.Request.Header); err != nil {
		c.AbortWithStatusJSON(401, gin.H{"code": 40101, "message": "Git Webhook 签名校验失败"})
		return
	}
	event, err := webhook.ParseGitPushPayload(body)
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	triggered := 0
	if event != nil {
		runs, err := h.svc.HandleGitPush(c.Request.Context(), event.RepoURLs, event.Branch)
		if err != nil {
			logger.L.Warn("处理 Git Webhook 失败", zap.Strings("repos", event.RepoURLs), zap.Error(err))
		}
		triggered = len(runs)
	}
	c.JSON(200, gin.H{"code": 0, "message": "accepted", "data": gin.H{"triggered": triggered}})
}

// GetRunStages and GetRunStageLog use the same application visibility checks as build logs.
func (h *PipelineHandler) GetRunStages(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.GetRunStages(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

func (h *PipelineHandler) GetRunStageLog(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.GetRunStageLog(c.Request.Context(), c.Param("id"), c.Param("stageID"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}
