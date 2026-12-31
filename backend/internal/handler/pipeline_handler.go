package handler

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/unideploy/unideploy/internal/jenkins"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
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
	// replay webhook 投递一次性消费判定（评测 P1-1 重放防护）
	replay *webhook.ReplayGuard
	// guard 权限断言（WS 日志流内的自洽校验用）
	guard *middleware.PermissionGuard
	// wsUpgrader 构建日志 WebSocket 升级器（SetWSUpgrader 注入，未注入时 WS 路由不可用）
	wsUpgrader websocket.Upgrader
	// nativeLogs native 构建日志数据面（SetNativeClient 注入；nil 时 native 构建也降级）
	nativeLogs nativeLogSource
	// nativeResolver 按 ExternalRef 环境前缀回源构建集群的解析器（SetNativeResolver 注入，
	// 优先于 nativeLogs）
	nativeResolver *native.Resolver
	// onGitWebhookEvent 可选钩子：收到 Git push / tag_push 事件后通知 GitOps 配置仓同步监听（即时刷新外部 Git 变更）
	onGitWebhookEvent func(event *webhook.GitPushEvent) bool
}

func NewPipelineHandler(svc *service.PipelineService, members *service.ApplicationMemberService, gitWebhookSecret string, jenkinsWebhookToken string, openCallbackToken string) *PipelineHandler {
	h := &PipelineHandler{svc: svc, members: members, replay: webhook.NewReplayGuard(webhook.DefaultReplayTTL)}
	h.gitSecret = gitWebhookSecret
	h.jenkinsToken = jenkinsWebhookToken
	h.openCallbackToken = openCallbackToken
	return h
}

// SetGuard 注入权限守卫（router 组装时调用）
func (h *PipelineHandler) SetGuard(guard *middleware.PermissionGuard) { h.guard = guard }

// SetNativeClient 注入 native 构建日志数据面（router 组装时调用）
func (h *PipelineHandler) SetNativeClient(client *native.Client) {
	if client != nil {
		h.nativeLogs = client
	}
}

// SetNativeResolver 注入构建集群按环境解析器（router 组装时调用）：
// WS 日志流据 ExternalRef 前缀回源对应集群
func (h *PipelineHandler) SetNativeResolver(r *native.Resolver) {
	h.nativeResolver = r
}

// SetWSUpgrader 注入带跨域白名单的 WebSocket 升级器（router 组装时调用）
func (h *PipelineHandler) SetWSUpgrader(upgrader websocket.Upgrader) { h.wsUpgrader = upgrader }

// SetOnGitWebhookEvent 注入 Git Webhook 扩展钩子（用于配置仓推送即时触发部署快照与漂移刷新）。
func (h *PipelineHandler) SetOnGitWebhookEvent(fn func(event *webhook.GitPushEvent) bool) {
	h.onGitWebhookEvent = fn
}

type UpsertPipelineRequest struct {
	// EnvironmentID 流水线归属环境 ID（按应用 × 环境隔离，缺省兼容历史调用）
	EnvironmentID string            `json:"environment_id"`
	JenkinsJob    string            `json:"jenkins_job_name" binding:"-" example:"user-service/build"`
	JenkinsParams map[string]string `json:"jenkins_params" example:"BRANCH:main"`
	// Provider 构建引擎：空视为 jenkins（向后兼容）
	Provider string `json:"provider" example:"native"`
	// NativeDockerfilePath native 引擎的 Dockerfile 路径（仓库内绝对路径），
	// 空时回退应用的 dockerfile_path 配置
	NativeDockerfilePath string `json:"native_dockerfile_path" example:"/Dockerfile"`
	// NativeBaseImage native 引擎的平台指定基础镜像：注入 build-arg BUILD_BASE_IMAGE，
	// 要求 Dockerfile 首行为 FROM ${BUILD_BASE_IMAGE}；空则不注入
	NativeBaseImage string `json:"native_base_image" example:"harbor.example.com/base/jdk:17"`
	// NativeBuildCredentialIDs 绑定的构建凭证 ID 列表（Maven/NPM/Git 私仓），
	// 触发构建时渲染为 deps Secret 挂载；空则不挂载（向后兼容）
	NativeBuildCredentialIDs []string `json:"native_build_credential_ids"`
	AutoTrigger              bool     `json:"auto_trigger" example:"true"`
	AutoTriggerTag           bool     `json:"auto_trigger_tag" example:"false"`
	TagFilter                string   `json:"tag_filter" example:"v*,RC_*"`
	WatchPaths               []string `json:"watch_paths"`
	// Variables 流水线全局变量（节点 config 中以 ${KEY} 插值，触发参数优先级更高）；
	// 字段缺省表示不修改存量变量（向后兼容），传 {} 即清空
	Variables map[string]string `json:"variables" example:"IMAGE_REF:harbor.local/app:v1"`
}

// requireAppVisible 应用流水线接口的归属判定（R01）：应用不存在或无归属统一 404
func (h *PipelineHandler) requireAppVisible(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), applicationID, user.ID, user.IsAdmin()); err != nil {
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
	nativeConfig := model.ParamMap{}
	if strings.TrimSpace(req.NativeDockerfilePath) != "" {
		nativeConfig["dockerfile_path"] = strings.TrimSpace(req.NativeDockerfilePath)
	}
	if strings.TrimSpace(req.NativeBaseImage) != "" {
		nativeConfig["base_image"] = strings.TrimSpace(req.NativeBaseImage)
	}
	// 凭证 ID 串行化：ParamMap 值仅支持 string，逗号连接（去空去重保序）
	seenIDs := make(map[string]struct{}, len(req.NativeBuildCredentialIDs))
	credIDs := make([]string, 0, len(req.NativeBuildCredentialIDs))
	for _, id := range req.NativeBuildCredentialIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seenIDs[id]; dup {
			continue
		}
		seenIDs[id] = struct{}{}
		credIDs = append(credIDs, id)
	}
	if len(credIDs) > 0 {
		nativeConfig["build_credential_ids"] = strings.Join(credIDs, ",")
	}
	// 变量：JSON 字段缺省（nil map）→ service nil 指针语义（保留存量）；携带即全量覆盖
	var inputVariables *model.ParamMap
	if req.Variables != nil {
		pm := model.ParamMap(req.Variables)
		inputVariables = &pm
	}
	envID := strings.TrimSpace(req.EnvironmentID)
	if envID == "" {
		envID = strings.TrimSpace(c.Query("environment_id"))
	}
	pipeline, created, err := h.svc.UpsertForApplication(c.Request.Context(), c.Param("id"), service.UpsertPipelineInput{
		EnvironmentID:  envID,
		Provider:       req.Provider,
		JenkinsJob:     req.JenkinsJob,
		JenkinsParams:  req.JenkinsParams,
		NativeConfig:   nativeConfig,
		AutoTrigger:    req.AutoTrigger,
		AutoTriggerTag: req.AutoTriggerTag,
		TagFilter:      req.TagFilter,
		WatchPaths:     req.WatchPaths,
		Variables:      inputVariables,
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
	pipeline, err := h.svc.GetForApplicationEnv(c.Request.Context(), c.Param("id"), c.Query("environment_id"))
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
	if err := h.members.RequirePipelineVisible(c.Request.Context(), pipelineID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// requirePipelineRunVisible 校验当前用户可见该 pipeline run（R01 应用成员归属，
// 非成员 404）。两个 handler 共用（批次4 复核收敛重复谓词）。
func requirePipelineRunVisible(c *gin.Context, members *service.ApplicationMemberService, runID string) bool {
	user := middleware.GetUser(c)
	if err := members.RequirePipelineRunVisible(c.Request.Context(), runID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// requirePipelineRunVisible 按构建记录 ID 操作接口的归属判定（R01）：run→pipeline→应用无归属统一 404
func (h *PipelineHandler) requirePipelineRunVisible(c *gin.Context, runID string) bool {
	return requirePipelineRunVisible(c, h.members, runID)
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
	run, err := h.svc.TriggerBuildForUser(c.Request.Context(), c.Param("id"), req.Parameters, user, c.ClientIP())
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
//	@Failure		404	{object}	response.ErrorEnvelope	"应用不存在或无归属"
//	@Router			/api/v1/applications/{id}/git-refs [get]
func (h *PipelineHandler) GetGitRefs(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	refs, err := h.svc.ListGitRefs(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, refs)
}

// GetGitRefsForPipeline
//
//	@Summary		流水线源码仓分支/Tag 列表
//	@Description	按流水线定位其应用源码仓库后返回分支与 Tag 列表（DAG 编排编辑器的 git_clone 节点数据源），需流水线可见
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"流水线 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=service.GitRefs}	"成功"
//	@Router			/api/v1/pipelines/{id}/git-refs [get]
func (h *PipelineHandler) GetGitRefsForPipeline(c *gin.Context) {
	if !h.requirePipelineVisible(c, c.Param("id")) {
		return
	}
	refs, err := h.svc.ListGitRefsForPipeline(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, refs)
}

// ListRuns
//
//	@Summary		构建历史列表
//	@Description	分页返回流水线构建记录；/pipelines/{id}/runs 返回单条流水线的构建，/pipeline-runs 聚合返回全部（可按 pipeline_id/status 筛选）。聚合路由按用户可见应用集合过滤（admin 全量，非成员不可见）
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			query		string													false	"按流水线 ID 筛选（UUID，聚合路由使用）"
//	@Param			status		query		string													false	"按状态筛选"
//	@Param			page		query		int														false	"页码"	default(1)
//	@Param			page_size	query		int														false	"每页数量（1-100）"	default(10)
//	@Success		200			{object}	response.Envelope{data=repository.PipelineRunListResult}	"成功"
//	@Router			/api/v1/pipeline-runs [get]
func (h *PipelineHandler) ListRuns(c *gin.Context) {
	page, pageSize := parsePagination(c, 10)
	pipelineID := c.Query("pipeline_id")
	// 单流水线构建历史（?pipeline_id=）：按 pipeline→应用归属校验；
	// 聚合路由（/pipeline-runs 无 pipeline_id）按用户可见应用集合过滤（R01
	// 资源级隔离，与 SSE 可见性同口径 VisibleApplicationIDs），防止持
	// pipelines:view 的用户翻页枚举全部应用的 run 元数据
	envIDStr := strings.TrimSpace(c.Query("environment_id"))
	// B9 environment_id 非法值返回 400（原实现返回空列表让前端无法区分"无构建"与"参数非法"）
	if envIDStr != "" {
		if _, err := uuid.Parse(envIDStr); err != nil {
			response.Fail(c, errx.Validation("environment_id 必须是合法 UUID"))
			return
		}
	}
	appIDStr := strings.TrimSpace(c.Query("application_id"))
	if appIDStr != "" {
		if _, err := uuid.Parse(appIDStr); err != nil {
			response.Fail(c, errx.Validation("application_id 必须是合法 UUID"))
			return
		}
	}
	filter := repository.PipelineRunListFilter{
		PipelineID:    pipelineID,
		Status:        c.Query("status"),
		EnvironmentID: envIDStr,
		Search:        strings.TrimSpace(c.Query("search")),
		Page:          page,
		PageSize:      pageSize,
	}
	if pipelineID == "" {
		user := middleware.GetUser(c)
		if !user.IsAdmin() {
			visible, err := h.members.VisibleApplicationIDs(c.Request.Context(), user.ID)
			if err != nil {
				response.Fail(c, errx.Internal("加载应用可见性失败"))
				return
			}
			if appIDStr != "" {
				if _, ok := visible[appIDStr]; ok {
					filter.ApplicationIDs = []string{appIDStr}
				} else {
					filter.ApplicationIDs = []string{}
				}
			} else {
				ids := make([]string, 0, len(visible))
				for id := range visible {
					ids = append(ids, id)
				}
				// 非 nil 即开启过滤：空集由 repo 层返回空列表（列表语义，不 404）
				filter.ApplicationIDs = ids
			}
		} else if appIDStr != "" {
			filter.ApplicationIDs = []string{appIDStr}
		}
	} else if !h.requirePipelineVisible(c, pipelineID) {
		return
	}
	if v := c.Query("created_after"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.Fail(c, errx.Validation("created_after 需为 RFC3339 格式"))
			return
		}
		filter.CreatedAfter = &t
	}
	if v := c.Query("created_before"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.Fail(c, errx.Validation("created_before 需为 RFC3339 格式"))
			return
		}
		filter.CreatedBefore = &t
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
	// 自研回调方可选投递去重（评测 P1-1）：Jenkins Notification 插件无法自定义
	// 头，重放防线由回调幂等语义兜底（只推进在途构建）；模板化回调方携带
	// X-UniDeploy-Delivery 时窗口内二次投递直接忽略
	if id := webhook.DeliveryID(c.Request.Header); id != "" && h.replay.Seen(id) {
		c.JSON(200, gin.H{"code": 0, "message": "duplicate delivery ignored"})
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
	// 可选投递去重（评测 P1-1）：携带 X-UniDeploy-Delivery 的回调窗口内二次投递直接忽略；
	// 未携带头部的存量调用方行为不变（重放由"只推进在途构建"的幂等语义兜底）
	if id := webhook.DeliveryID(c.Request.Header); id != "" && h.replay.Seen(id) {
		c.JSON(200, gin.H{"code": 0, "message": "duplicate delivery ignored"})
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
	// 投递一次性消费（评测 P1-1）：GitHub/GitLab 投递 ID 窗口内二次消费即拒绝
	if id := webhook.DeliveryID(c.Request.Header); id != "" && h.replay.Seen(id) {
		c.JSON(200, gin.H{"code": 0, "message": "duplicate delivery ignored", "data": gin.H{"triggered": 0}})
		return
	}
	event, err := webhook.ParseGitPushPayload(body)
	if err != nil {
		c.AbortWithStatusJSON(400, gin.H{"code": 40001, "message": err.Error()})
		return
	}
	triggered := 0
	gitopsSynced := false
	if event != nil {
		runs, err := h.svc.HandleGitWebhook(c.Request.Context(), *event)
		if err != nil {
			logger.L.Warn("处理 Git Webhook 失败", zap.Strings("repos", event.RepoURLs), zap.Error(err))
		}
		triggered = len(runs)
		if h.onGitWebhookEvent != nil {
			gitopsSynced = h.onGitWebhookEvent(event)
		}
	}
	c.JSON(200, gin.H{"code": 0, "message": "accepted", "data": gin.H{"triggered": triggered, "gitops_synced": gitopsSynced}})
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

// ListNodes
//
//	@Summary		流水线编排节点列表
//	@Description	返回 DAG 编排的全部节点定义（类型、config、依赖、画布坐标）
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"流水线 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=[]model.PipelineNode}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"流水线不存在"
//	@Router			/api/v1/pipelines/{id}/nodes [get]
func (h *PipelineHandler) ListNodes(c *gin.Context) {
	if !h.requirePipelineVisible(c, c.Param("id")) {
		return
	}
	nodes, err := h.svc.ListPipelineNodes(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nodes)
}

// SaveNodes
//
//	@Summary		全量保存流水线编排
//	@Description	以请求体为唯一事实源保存画布节点（坐标、依赖、config）；
//	@Description	保存前做拓扑校验（重名/幽灵依赖/成环），非法整体拒绝。
//	@Description	同名节点沿用原 ID 更新；被运行记录引用的删除节点转为归档。
//	@Description	乐观锁契约：expected_updated_at 为上次保存响应返回的 updated_at，
//	@Description	非空且不等于当前编排版本时返回 409（他人已保存）；空值跳过校验（兼容旧客户端）。
//	@Description	响应 data.nodes.config 中 password/private_key 恒为掩码 ******，
//	@Description	保存时回传掩码值表示保持原值；warnings 为 ${VAR} 不可达引用警告（非阻塞）
//	@Tags			流水线
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string												true	"流水线 ID（UUID）"
//	@Param			request	body		saveNodesRequest									true	"节点数组（wrapper.nodes）"
//	@Success		200		{object}	response.Envelope{data=service.SaveNodesResult}		"保存后的全量编排、新版本号与警告"
//	@Failure		400		{object}	response.ErrorEnvelope	"编排校验失败"
//	@Failure		404		{object}	response.ErrorEnvelope	"流水线不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"编排版本冲突（expected_updated_at 不匹配）"
//	@Router			/api/v1/pipelines/{id}/nodes [put]
func (h *PipelineHandler) SaveNodes(c *gin.Context) {
	var req saveNodesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requirePipelineVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.SavePipelineNodes(c.Request.Context(), c.Param("id"), req.Nodes, req.ExpectedUpdatedAt)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// saveNodesRequest 编排全量保存请求：nodes 即画布全部节点；
// expected_updated_at 乐观锁版本（上次保存响应的 updated_at，空值跳过校验）
type saveNodesRequest struct {
	Nodes             []service.SaveNodesInput `json:"nodes" binding:"required"`
	ExpectedUpdatedAt string                   `json:"expected_updated_at" example:"2026-01-01T00:00:00Z"`
}

// GetRunNodes
//
//	@Summary		运行节点视图
//	@Description	返回一次运行的全部节点状态与定义侧依赖/坐标，前端据此初始化运行画布
//	@Tags			流水线
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string										true	"运行记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=[]service.RunNodeView}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"运行记录不存在"
//	@Router			/api/v1/pipeline-runs/{id}/nodes [get]
func (h *PipelineHandler) GetRunNodes(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	views, err := h.svc.GetRunNodeViews(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, views)
}

// DownloadNodeSarif GET /api/v1/pipeline-run-nodes/:id/sarif
func (h *PipelineHandler) DownloadNodeSarif(c *gin.Context) {
	node, err := h.svc.GetRunNode(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	if !h.requirePipelineRunVisible(c, node.RunID) {
		return
	}
	reader, size, filename, err := h.svc.OpenRunNodeSarif(c.Request.Context(), node.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	defer reader.Close()
	c.Header("Content-Type", "application/sarif+json; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	if size > 0 {
		c.Header("Content-Length", strconv.FormatInt(size, 10))
	}
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, reader)
}
