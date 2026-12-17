package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model" // Swagger response types
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// PipelineApprovalHandler DAG approval/notify 节点的运行期接口：
// 审批单详情与通过/拒绝（权限复用 approvals:*），通知节点测试发送
type PipelineApprovalHandler struct {
	svc     *service.PipelineApprovalService
	members *service.ApplicationMemberService
}

func NewPipelineApprovalHandler(svc *service.PipelineApprovalService, members *service.ApplicationMemberService) *PipelineApprovalHandler {
	return &PipelineApprovalHandler{svc: svc, members: members}
}

// requirePipelineRunVisible 审批接口的归属判定（R01）：
// 运行记录不存在或对应应用无归属统一 404（先于审批人判定）
func (h *PipelineApprovalHandler) requirePipelineRunVisible(c *gin.Context, runID string) bool {
	return requirePipelineRunVisible(c, h.members, runID)
}

// List
//
//	@Summary		流水线审批单列表
//	@Description	分页返回当前用户可见的 DAG approval 节点审批单（支持按 pending/approved/rejected/expired 筛选，用于统一待审批中心与角标计数）
//	@Tags			流水线审批
//	@Produce		json
//	@Security		BearerAuth
//	@Param			status		query		string											false	"审批状态（pending/approved/rejected/expired）"
//	@Param			page		query		int												false	"页码"	default(1)
//	@Param			page_size	query		int												false	"每页条数"	default(20)
//	@Success		200			{object}	response.Envelope{data=repository.PipelineApprovalPage}	"成功"
//	@Router			/api/v1/pipeline-approvals [get]
func (h *PipelineApprovalHandler) List(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	user := middleware.GetUser(c)
	result, err := h.svc.ListApprovals(c.Request.Context(), repository.PipelineApprovalFilter{
		Status:        c.Query("status"),
		MemberUserID:  user.ID,
		MemberIsAdmin: user.IsAdmin(),
		Page:          page,
		PageSize:      pageSize,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// GetNodeApproval
//
//	@Summary		流水线节点审批单详情
//	@Description	返回 DAG approval 节点的审批单：状态、审批人列表、审批/拒绝人与截止时间
//	@Tags			流水线审批
//	@Produce		json
//	@Security		BearerAuth
//	@Param			runId		path		string										true	"运行记录 ID（UUID）"
//	@Param			nodeRunId	path		string										true	"运行节点 ID（UUID）"
//	@Success		200			{object}	response.Envelope{data=model.PipelineApproval}	"成功"
//	@Failure		404			{object}	response.ErrorEnvelope	"运行节点或审批单不存在"
//	@Router			/api/v1/pipeline-runs/{runId}/nodes/{nodeRunId}/approval [get]
func (h *PipelineApprovalHandler) GetNodeApproval(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	approval, err := h.svc.GetNodeApproval(c.Request.Context(), c.Param("id"), c.Param("nodeRunId"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, approval)
}

type PipelineApprovalActionRequest struct {
	Attempt *int   `json:"attempt" binding:"required,gte=0" example:"0"`
	Comment string `json:"comment" example:"LGTM"`
}

// ApproveNode
//
//	@Summary		流水线节点审批通过
//	@Description	审批人通过 DAG approval 节点，流水线继续执行；仅审批人列表内的用户可操作
//	@Tags			流水线审批
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			runId		path		string											true	"运行记录 ID（UUID）"
//	@Param			nodeRunId	path		string											true	"运行节点 ID（UUID）"
//	@Param			body		body		handler.PipelineApprovalActionRequest			true	"审批轮次与意见"
//	@Failure		400			{object}	response.ErrorEnvelope	"审批轮次无效"
//	@Success		200			{object}	response.Envelope{data=model.PipelineApproval}	"成功"
//	@Failure		403			{object}	response.ErrorEnvelope	"当前用户不在审批人列表中"
//	@Failure		404			{object}	response.ErrorEnvelope	"运行节点或审批单不存在"
//	@Failure		409			{object}	response.ErrorEnvelope	"审批轮次、运行状态或截止时间已变化"
//	@Router			/api/v1/pipeline-runs/{runId}/nodes/{nodeRunId}/approval/approve [post]
func (h *PipelineApprovalHandler) ApproveNode(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	var req PipelineApprovalActionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("审批请求必须包含有效的审批轮次，请刷新后重试"))
		return
	}
	approval, err := h.svc.ApproveNode(c.Request.Context(), c.Param("id"), c.Param("nodeRunId"), middleware.GetUser(c), *req.Attempt, req.Comment)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, approval)
}

// RejectNode
//
//	@Summary		流水线节点审批拒绝
//	@Description	审批人拒绝 DAG approval 节点，节点转 failed；意见必填
//	@Tags			流水线审批
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			runId		path		string											true	"运行记录 ID（UUID）"
//	@Param			nodeRunId	path		string											true	"运行节点 ID（UUID）"
//	@Param			body		body		handler.PipelineApprovalActionRequest			true	"审批轮次与拒绝原因"
//	@Success		200			{object}	response.Envelope{data=model.PipelineApproval}	"成功"
//	@Failure		400			{object}	response.ErrorEnvelope	"拒绝时必须填写原因"
//	@Failure		403			{object}	response.ErrorEnvelope	"当前用户不在审批人列表中"
//	@Failure		404			{object}	response.ErrorEnvelope	"运行节点或审批单不存在"
//	@Failure		409			{object}	response.ErrorEnvelope	"审批轮次、运行状态或截止时间已变化"
//	@Router			/api/v1/pipeline-runs/{runId}/nodes/{nodeRunId}/approval/reject [post]
func (h *PipelineApprovalHandler) RejectNode(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	var req PipelineApprovalActionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("审批请求必须包含有效的审批轮次，请刷新后重试"))
		return
	}
	approval, err := h.svc.RejectNode(c.Request.Context(), c.Param("id"), c.Param("nodeRunId"), middleware.GetUser(c), *req.Attempt, req.Comment)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, approval)
}

// TestNotify
//
//	@Summary		通知节点测试发送
//	@Description	编辑器配置通知节点时直发一次文本消息验证 Webhook 可达性
//	@Tags			流水线审批
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		service.TestNotifyRequest		true	"Webhook 地址 / 格式 / 消息内容"
//	@Success		200		{object}	response.Envelope				"发送成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数非法或发送失败"
//	@Router			/api/v1/pipelines/notify/test [post]
func (h *PipelineApprovalHandler) TestNotify(c *gin.Context) {
	var req service.TestNotifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, err)
		return
	}
	if err := h.svc.TestNotify(c.Request.Context(), req); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
