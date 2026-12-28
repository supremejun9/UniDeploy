package handler

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type DeploymentHandler struct {
	svc     *service.DeploymentService
	members *service.ApplicationMemberService
}

func NewDeploymentHandler(svc *service.DeploymentService, members *service.ApplicationMemberService) *DeploymentHandler {
	return &DeploymentHandler{svc: svc, members: members}
}

type CreateDeploymentRequest struct {
	ApplicationID  string `json:"application_id" binding:"required" example:"<uuid>"`
	EnvironmentID  string `json:"environment_id" binding:"required" example:"<uuid>"`
	ImageTag       string `json:"image_tag" binding:"required" example:"v1.2.3"`
	TargetRevision string `json:"target_revision" example:"main"`
	Path           string `json:"path" example:"k8s/dev"`
	Description    string `json:"description" example:"修复登录超时问题"`
	// Force 用户确认接管应用迁移首部署的工作负载差异（40901 确认后重提交）
	Force bool `json:"force" example:"false"`
	// Canary 为 true 时先发 1 台轻量金丝雀验证 Pod
	Canary bool `json:"canary" example:"false"`
}

// requireAppVisible deployments:create 的归属判定（R01）：目标应用不存在或无归属统一 404
func (h *DeploymentHandler) requireAppVisible(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), applicationID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// Create
//
//	@Summary		发起部署
//	@Description	受理部署请求：立即返回 pending 记录（started_at 为空表示排队/待执行），ArgoCD 写入后台执行；失败自动收敛 failed 并推送事件。生产环境对 developer 关闭
//	@Tags			部署
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateDeploymentRequest								true	"部署请求"
//	@Success		201		{object}	response.Envelope{data=model.DeploymentRecord}	"部署已创建"
//	@Failure		400		{object}	response.ErrorEnvelope							"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope							"生产环境需 ops/admin"
//	@Failure		404		{object}	response.ErrorEnvelope							"应用或环境不存在"
//	@Failure		503		{object}	response.ErrorEnvelope							"ArgoCD 调用失败"
//	@Router			/api/v1/deployments [post]
func (h *DeploymentHandler) Create(c *gin.Context) {
	var req CreateDeploymentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requireAppVisible(c, req.ApplicationID) {
		return
	}
	record, err := h.svc.CreateDeployment(c.Request.Context(), service.CreateDeploymentInput{
		ApplicationID:  req.ApplicationID,
		EnvironmentID:  req.EnvironmentID,
		ImageTag:       req.ImageTag,
		TargetRevision: req.TargetRevision,
		Path:           req.Path,
		Description:    req.Description,
		Force:          req.Force,
		Canary:         req.Canary,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, record)
}

// requireDeploymentVisible 按部署记录 ID 操作接口的归属判定（R01）：
// 记录不存在或对应应用无归属统一 404
func (h *DeploymentHandler) requireDeploymentVisible(c *gin.Context, deploymentID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireDeploymentVisible(c.Request.Context(), deploymentID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// Sync
//
//	@Summary		触发同步
//	@Description	对部署记录对应的 ArgoCD Application 触发 sync，并将记录置为 running 继续轮询
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string											true	"部署记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.DeploymentRecord}	"已触发同步"
//	@Failure		403	{object}	response.ErrorEnvelope							"生产环境需 ops/admin"
//	@Failure		404	{object}	response.ErrorEnvelope							"部署记录不存在"
//	@Failure		409	{object}	response.ErrorEnvelope							"部署已处于终态"
//	@Failure		503	{object}	response.ErrorEnvelope							"ArgoCD 同步失败"
//	@Router			/api/v1/deployments/{id}/sync [post]
func (h *DeploymentHandler) Sync(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	record, err := h.svc.SyncDeployment(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}

// List
//
//	@Summary		部署历史列表
//	@Description	分页返回部署记录，支持按应用 / 环境 / 状态 / 时间范围筛选，按创建时间倒序
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			application_id	query		string								false	"按应用 ID 筛选（UUID）"
//	@Param			environment_id	query		string								false	"按环境 ID 筛选（UUID）"
//	@Param			status			query		string								false	"按状态筛选（pending/running/success/failed/rollback）"
//	@Param			start_time		query		string								false	"开始时间（RFC3339）"	example("2026-08-01T00:00:00Z")
//	@Param			end_time		query		string								false	"结束时间（RFC3339）"	example("2026-08-31T23:59:59Z")
//	@Param			page			query		int									false	"页码"	default(1)
//	@Param			page_size		query		int									false	"每页数量（1-100）"	default(10)
//	@Success		200				{object}	response.Envelope{data=repository.DeploymentListResult}	"成功"
//	@Failure		400				{object}	response.ErrorEnvelope	"参数不合法"
//	@Failure		401				{object}	response.ErrorEnvelope	"未认证"
//	@Router			/api/v1/deployments [get]
func (h *DeploymentHandler) List(c *gin.Context) {
	page, pageSize := parsePagination(c, 10)
	approvalStatus := c.Query("approval_status")
	if approvalStatus != "" {
		switch approvalStatus {
		case model.ApprovalStatusPending, model.ApprovalStatusApproved, model.ApprovalStatusRejected, model.ApprovalStatusExpired:
		default:
			response.Fail(c, errx.Validation("approval_status 仅支持 pending/approved/rejected/expired"))
			return
		}
	}
	user := middleware.GetUser(c)
	filter := repository.DeploymentListFilter{
		ApplicationID:    c.Query("application_id"),
		EnvironmentID:    c.Query("environment_id"),
		Status:           c.Query("status"),
		ApprovalStatus:   approvalStatus,
		Search:           c.Query("search"),
		Page:             page,
		PageSize:         pageSize,
		MemberUserID:     user.ID,
		MemberIsAdmin:    user.IsAdmin(),
		ApproverUsername: user.Username,
		ApproverRole:     user.Role,
		ApproverRoles:    user.Roles,
	}
	if v := c.Query("start_time"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.Fail(c, errx.Validation("start_time 需为 RFC3339 格式，如 2026-08-01T00:00:00Z"))
			return
		}
		filter.StartTime = &t
	}
	if v := c.Query("end_time"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.Fail(c, errx.Validation("end_time 需为 RFC3339 格式，如 2026-08-31T23:59:59Z"))
			return
		}
		filter.EndTime = &t
	}
	result, err := h.svc.ListDeployments(c.Request.Context(), filter)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

type RollbackDeploymentRequest struct {
	Reason        string `json:"reason" binding:"required" example:"新版本存在内存泄漏，回退到上一稳定版本"`
	Mode          string `json:"mode" example:"image_only"`
	RestoreValues bool   `json:"restore_values" example:"false"`
}

type PromoteDeploymentRequest struct {
	TargetEnvironmentID string `json:"target_environment_id" binding:"required" example:"<uuid>"`
	Description         string `json:"description" example:"UAT 验证通过，晋升到生产环境"`
	Force               bool   `json:"force" example:"false"`
	AutoSyncImage       *bool  `json:"auto_sync_image"`
}

// Rollback
//
//	@Summary		回滚部署
//	@Description	核对历史发布快照与当前 ArgoCD Application UID，仅回滚原对象的镜像参数，不重放历史 spec；生成 rollback_from 指向原记录的新部署记录，按环境设置审批或执行，异步跟踪工作负载状态。
//	@Tags			部署
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"被回滚的部署记录 ID（UUID）"
//	@Param			request	body		RollbackDeploymentRequest						true	"回滚原因"
//	@Success		201		{object}	response.Envelope{data=model.DeploymentRecord}	"回滚已发起"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数不合法 / ArgoCD 历史中找不到该镜像版本"
//	@Failure		403		{object}	response.ErrorEnvelope	"生产环境需 ops/admin"
//	@Failure		404		{object}	response.ErrorEnvelope	"部署记录不存在"
//	@Failure		409	{object}	response.ErrorEnvelope	"部署正在进行中，不能回滚"
//	@Failure		503	{object}	response.ErrorEnvelope	"ArgoCD 调用失败"
//	@Router			/api/v1/deployments/{id}/rollback [post]
func (h *DeploymentHandler) Rollback(c *gin.Context) {
	var req RollbackDeploymentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	// deployments:rollback 归属判定（R01）：由部署记录定位应用，非成员统一 404
	user := middleware.GetUser(c)
	if err := h.members.RequireDeploymentVisible(c.Request.Context(), c.Param("id"), user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return
	}
	record, err := h.svc.RollbackDeployment(c.Request.Context(), c.Param("id"), service.RollbackInput{
		Reason:        req.Reason,
		Mode:          req.Mode,
		RestoreValues: req.RestoreValues,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, record)
}

// PreviewRollback GET /api/v1/deployments/:id/rollback-preview?mode=image_only|full_directory
func (h *DeploymentHandler) PreviewRollback(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.PreviewRollback(c.Request.Context(), c.Param("id"), c.Query("mode"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// PreviewPromote GET /api/v1/deployments/:id/promote-preview?target_environment_id=<envId>
func (h *DeploymentHandler) PreviewPromote(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.PreviewPromote(c.Request.Context(), c.Param("id"), c.Query("target_environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Promote
//
//	@Summary		环境晋升
//	@Description	将已成功上线的部署记录携带相同镜像版本与 Digest 晋升至另一 GitOps 环境，完整遵循目标环境审批与权限门禁
//	@Tags			部署
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"来源部署记录 ID（UUID）"
//	@Param			request	body		PromoteDeploymentRequest						true	"晋升目标环境与备注"
//	@Success		201		{object}	response.Envelope{data=model.DeploymentRecord}	"晋升部署已创建"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数不合法"
//	@Failure		403		{object}	response.ErrorEnvelope	"无目标环境发布权限"
//	@Failure		404		{object}	response.ErrorEnvelope	"部署记录或环境不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"来源未成功或目标环境已有在途部署"
//	@Router			/api/v1/deployments/{id}/promote [post]
func (h *DeploymentHandler) Promote(c *gin.Context) {
	var req PromoteDeploymentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	record, err := h.svc.PromoteDeployment(c.Request.Context(), c.Param("id"), service.PromoteInput{
		TargetEnvironmentID: req.TargetEnvironmentID,
		Description:         req.Description,
		Force:               req.Force,
		AutoSyncImage:       req.AutoSyncImage,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, record)
}

// Cancel
//
//	@Summary		取消/中止部署
//	@Description	取消或手动中止在途部署（pending_approval → rejected；approved/pending/running → failed），释放应用×环境互斥锁
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"部署记录 ID（UUID）"
//	@Success		200		{object}	response.Envelope{data=model.DeploymentRecord}	"已取消"
//	@Failure		404		{object}	response.ErrorEnvelope	"部署记录不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"部署已处于终态，不可取消"
//	@Router			/api/v1/deployments/{id}/cancel [post]
func (h *DeploymentHandler) Cancel(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	record, err := h.svc.CancelDeployment(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}

// GetStatus
//
//	@Summary		部署状态
//	@Description	返回部署记录 + ArgoCD 实时健康/同步状态 + 资源树概览
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string												true	"部署记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=service.DeploymentStatusResult}	"成功"
//	@Failure		401	{object}	response.ErrorEnvelope								"未认证"
//	@Failure		404	{object}	response.ErrorEnvelope								"部署记录不存在"
//	@Router			/api/v1/deployments/{id}/status [get]
func (h *DeploymentHandler) GetStatus(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.GetDeploymentStatusForUser(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

type ConfirmArgoReceiptRequest struct {
	Reason string `json:"reason" binding:"required"`
}

// ConfirmWrite
//
//	@Summary		核对发布写入回执
//	@Description	仅管理员。重新读取原 ArgoCD 对象，核对本次请求证据并审计；不重发、不变更发布终态。
//	@Tags			部署
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path	string	true	"部署记录 ID"
//	@Param			request	body	ConfirmArgoReceiptRequest	true	"核验依据"
//	@Success		200	{object}	response.Envelope{data=model.DeploymentRecord}
//	@Failure		400	{object}	response.ErrorEnvelope
//	@Failure		403	{object}	response.ErrorEnvelope
//	@Failure		409	{object}	response.ErrorEnvelope
//	@Router			/api/v1/deployments/{id}/confirm-argo-write [post]
func (h *DeploymentHandler) ConfirmWrite(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	var req ConfirmArgoReceiptRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("请填写核验依据"))
		return
	}
	record, err := h.svc.ConfirmDeploymentWrite(c.Request.Context(), c.Param("id"), middleware.GetUser(c), req.Reason, c.ClientIP())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}

// Resources
//
//	@Summary		部署运行时资源树
//	@Description	实时返回该应用工作负载的 Deployment → Pod → Container 层级与状态（client-go 实时查询，仅本应用）
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"部署记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=[]k8s.WorkloadDeployment}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"部署记录不存在"
//	@Failure		503	{object}	response.ErrorEnvelope	"环境已删除或集群不可达"
//	@Router			/api/v1/deployments/{id}/resources [get]
func (h *DeploymentHandler) Resources(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.LoadWorkloadTree(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Events
//
//	@Summary		部署环境 Pod 事件
//	@Description	返回部署应用工作负载的事件（时间倒序，仅本应用 Deployment 与 Pod），可用 pod 参数过滤指定 Pod
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"部署记录 ID（UUID）"
//	@Param			pod	query		string	false	"按 Pod 名称过滤"
//	@Success		200	{object}	response.Envelope{data=[]k8s.PodEvent}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"部署记录不存在"
//	@Failure		503	{object}	response.ErrorEnvelope	"环境已删除或集群不可达"
//	@Router			/api/v1/deployments/{id}/events [get]
func (h *DeploymentHandler) Events(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	result, err := h.svc.LoadPodEvents(c.Request.Context(), c.Param("id"), c.Query("pod"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// PodLogs
//
//	@Summary		Pod 实时日志（轮询）
//	@Description	返回指定 Pod 容器最近 tailLines 行日志；前端活动期 3s 轮询 + SSE 事件推送实现准实时
//	@Tags			部署
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path		string	true	"部署记录 ID（UUID）"
//	@Param			pod			query		string	true	"Pod 名称"
//	@Param			container	query		string	false	"容器名（默认取第一个）"
//	@Param			tail		query		int		false	"尾部行数（默认 1000，最大 5000）"	default(1000)
//	@Param			previous	query		bool	false	"true 时读崩溃前的上一次容器实例日志（CrashLoopBackOff 排障）"	default(false)
//	@Success		200			{object}	response.Envelope{data=handler.PodLogResponse}	"成功"
//	@Failure		400			{object}	response.ErrorEnvelope	"缺少 pod 参数"
//	@Failure		404			{object}	response.ErrorEnvelope	"部署记录不存在"
//	@Failure		503			{object}	response.ErrorEnvelope	"环境已删除或集群不可达"
//	@Router			/api/v1/deployments/{id}/pod-logs [get]
func (h *DeploymentHandler) PodLogs(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	pod := c.Query("pod")
	if pod == "" {
		response.Fail(c, errx.Validation("缺少 pod 参数"))
		return
	}
	tail, _ := strconv.ParseInt(c.DefaultQuery("tail", "1000"), 10, 64)
	previous := c.Query("previous") == "true"
	text, err := h.svc.LoadPodLog(c.Request.Context(), c.Param("id"), pod, c.Query("container"), tail, previous, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, PodLogResponse{
		Pod:       pod,
		Container: c.Query("container"),
		FetchedAt: time.Now().UTC(),
		Log:       text,
	})
}

// PodLogResponse Pod 日志响应
type PodLogResponse struct {
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	FetchedAt time.Time `json:"fetched_at"`
	Log       string    `json:"log"`
}

// GetDiagnosis GET /api/v1/deployments/:id/diagnosis
func (h *DeploymentHandler) GetDiagnosis(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	diag, err := h.svc.GetDeploymentDiagnosis(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, diag)
}

// PromoteCanary POST /api/v1/deployments/:id/canary/promote
func (h *DeploymentHandler) PromoteCanary(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	res, err := h.svc.PromoteCanary(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// AbortCanary POST /api/v1/deployments/:id/canary/abort
func (h *DeploymentHandler) AbortCanary(c *gin.Context) {
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	res, err := h.svc.AbortCanary(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
