package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type ApprovalHandler struct {
	svc     *service.ApprovalService
	members *service.ApplicationMemberService
}

func NewApprovalHandler(svc *service.ApprovalService, members *service.ApplicationMemberService) *ApprovalHandler {
	return &ApprovalHandler{svc: svc, members: members}
}

// requireDeploymentVisible 审批写接口（Approve/Reject）的归属判定（R01）：
// 部署记录不存在或对应应用无归属统一 404（先于审批人列表判定）；
// 非成员但被指派为该待审批单审批人（按用户名或有效角色并集）时放行，仅限审批接口
func (h *ApprovalHandler) requireDeploymentVisible(c *gin.Context, deploymentID string) bool {
	user := middleware.GetUser(c)
	err := h.members.RequireDeploymentVisible(c.Request.Context(), deploymentID, user.ID, user.IsAdmin())
	if err == nil {
		return true
	}
	var appErr *errx.AppError
	if errors.As(err, &appErr) && appErr.HTTPStatus == http.StatusNotFound {
		ok, lookupErr := h.svc.IsPendingApprover(c.Request.Context(), deploymentID, user.Username, user.Roles...)
		if lookupErr != nil {
			response.Fail(c, lookupErr)
			return false
		}
		if ok {
			return true
		}
	}
	response.Fail(c, err)
	return false
}

// requireApprovalReadable 审批只读详情接口（GetApproval）的归属判定：
// 成员/admin 放行；非成员若曾被指派或裁决过该审批单（含历史终态），亦允许只读回看
func (h *ApprovalHandler) requireApprovalReadable(c *gin.Context, deploymentID string) bool {
	user := middleware.GetUser(c)
	err := h.members.RequireDeploymentVisible(c.Request.Context(), deploymentID, user.ID, user.IsAdmin())
	if err == nil {
		return true
	}
	var appErr *errx.AppError
	if errors.As(err, &appErr) && appErr.HTTPStatus == http.StatusNotFound {
		ok, lookupErr := h.svc.CanViewApproval(c.Request.Context(), deploymentID, user.Username, user.Roles)
		if lookupErr != nil {
			response.Fail(c, lookupErr)
			return false
		}
		if ok {
			return true
		}
	}
	response.Fail(c, err)
	return false
}

// ApprovalDetail 审批详情：平铺审批单字段 + 链步骤（无链时 steps 为空数组）
type ApprovalDetail struct {
	model.DeploymentApproval
	Steps []model.ApprovalStep `json:"steps"`
}

// GetApproval
//
//	@Summary		审批详情
//	@Description	返回部署关联的审批单：状态、审批人列表、审批/拒绝人与剩余时间；链模式附带步骤进度
//	@Tags			审批
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string												true	"部署记录 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=handler.ApprovalDetail}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"部署记录或审批单不存在"
//	@Router			/api/v1/deployments/{id}/approval [get]
func (h *ApprovalHandler) GetApproval(c *gin.Context) {
	if !h.requireApprovalReadable(c, c.Param("id")) {
		return
	}
	approval, err := h.svc.GetApproval(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	steps, err := h.svc.GetApprovalSteps(c.Request.Context(), approval.ID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	if steps == nil {
		steps = []model.ApprovalStep{}
	}
	response.OK(c, ApprovalDetail{DeploymentApproval: *approval, Steps: steps})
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
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	var req ApprovalActionRequest
	_ = c.ShouldBindJSON(&req) // 请求体可选
	user := middleware.GetUser(c)
	record, err := h.svc.Approve(c.Request.Context(), c.Param("id"), user, req.Comment)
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
	if !h.requireDeploymentVisible(c, c.Param("id")) {
		return
	}
	var req ApprovalActionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	record, err := h.svc.Reject(c.Request.Context(), c.Param("id"), user, req.Comment)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, record)
}
