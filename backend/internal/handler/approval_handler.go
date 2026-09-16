package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type ApprovalHandler struct {
	svc *service.ApprovalService
}

func NewApprovalHandler(svc *service.ApprovalService) *ApprovalHandler {
	return &ApprovalHandler{svc: svc}
}

// GetApproval
//
//	@Summary		审批详情
//	@Description	返回部署关联的审批单：状态、审批人列表、审批/拒绝人与剩余时间
//	@Tags			审批
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string												true	"部署记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=model.DeploymentApproval}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"部署记录或审批单不存在"
//	@Router			/api/v1/deployments/{id}/approval [get]
func (h *ApprovalHandler) GetApproval(c *gin.Context) {
	approval, err := h.svc.GetApproval(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, approval)
}

type ApprovalActionRequest struct {
	Comment string `json:"comment" example:"LGTM"`
}

// Approve
//
//	@Summary		审批通过
//	@Description	审批人通过部署申请，自动执行部署（ArgoCD + 轮询）；仅审批人列表内的用户可操作
//	@Tags			审批
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string					true	"部署记录 ID（UUID）"
//	@Param			request	body		ApprovalActionRequest	false	"可选审批意见"
//	@Success		200		{object}	response.Envelope{data=model.DeploymentRecord}	"已通过并执行部署"
//	@Failure		403		{object}	response.ErrorEnvelope	"当前用户不在审批人列表中"
//	@Failure		404		{object}	response.ErrorEnvelope	"部署记录或审批单不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"审批已处理"
//	@Failure		503		{object}	response.ErrorEnvelope	"ArgoCD 调用失败"
//	@Router			/api/v1/deployments/{id}/approval/approve [post]
func (h *ApprovalHandler) Approve(c *gin.Context) {
	var req ApprovalActionRequest
	_ = c.ShouldBindJSON(&req) // 请求体可选
	user := middleware.GetUser(c)
	record, err := h.svc.Approve(c.Request.Context(), c.Param("id"), user.Username, req.Comment)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}

// Reject
//
//	@Summary		审批拒绝
//	@Description	审批人拒绝部署申请（必填拒绝原因）；部署记录置为 rejected 终态
//	@Tags			审批
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string					true	"部署记录 ID（UUID）"
//	@Param			request	body		ApprovalActionRequest	true	"拒绝原因"
//	@Success		200		{object}	response.Envelope{data=model.DeploymentRecord}	"已拒绝"
//	@Failure		400		{object}	response.ErrorEnvelope	"缺少拒绝原因"
//	@Failure		403		{object}	response.ErrorEnvelope	"当前用户不在审批人列表中"
//	@Failure		404		{object}	response.ErrorEnvelope	"部署记录或审批单不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"审批已处理"
//	@Router			/api/v1/deployments/{id}/approval/reject [post]
func (h *ApprovalHandler) Reject(c *gin.Context) {
	var req ApprovalActionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	record, err := h.svc.Reject(c.Request.Context(), c.Param("id"), user.Username, req.Comment)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}
