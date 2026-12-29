package handler

import (
	"io"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// ReleaseTrainHandler 处理多服务组合发版单的创建、查询、启动、推进下一批次与联动回滚。
type ReleaseTrainHandler struct {
	svc *service.ReleaseTrainService
}

func NewReleaseTrainHandler(svc *service.ReleaseTrainService) *ReleaseTrainHandler {
	return &ReleaseTrainHandler{svc: svc}
}

// List GET /api/v1/release-trains
func (h *ReleaseTrainHandler) List(c *gin.Context) {
	page, pageSize := parsePagination(c, 20)
	res, err := h.svc.ListForUser(c.Request.Context(), repository.ReleaseTrainListFilter{
		EnvironmentID: c.Query("environment_id"),
		Status:        c.Query("status"),
		Page:          page,
		PageSize:      pageSize,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// Create POST /api/v1/release-trains
func (h *ReleaseTrainHandler) Create(c *gin.Context) {
	var req service.CreateReleaseTrainInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("组合发版单参数校验失败: "+err.Error()))
		return
	}
	train, err := h.svc.Create(c.Request.Context(), req, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, train)
}

// Get GET /api/v1/release-trains/:id
func (h *ReleaseTrainHandler) Get(c *gin.Context) {
	train, err := h.svc.GetForUser(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, train)
}

// Delete DELETE /api/v1/release-trains/:id
func (h *ReleaseTrainHandler) Delete(c *gin.Context) {
	if err := h.svc.DeleteForUser(c.Request.Context(), c.Param("id"), middleware.GetUser(c)); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"deleted": true})
}

// Start POST /api/v1/release-trains/:id/start
func (h *ReleaseTrainHandler) Start(c *gin.Context) {
	train, err := h.svc.Start(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, train)
}

// Advance POST /api/v1/release-trains/:id/advance
func (h *ReleaseTrainHandler) Advance(c *gin.Context) {
	train, err := h.svc.Advance(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, train)
}

// Pause POST /api/v1/release-trains/:id/pause
func (h *ReleaseTrainHandler) Pause(c *gin.Context) {
	train, err := h.svc.Pause(c.Request.Context(), c.Param("id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, train)
}

type RollbackReleaseTrainRequest struct {
	Reason string `json:"reason"`
}

// Rollback POST /api/v1/release-trains/:id/rollback
func (h *ReleaseTrainHandler) Rollback(c *gin.Context) {
	var req RollbackReleaseTrainRequest
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
			response.Fail(c, errx.Validation("回滚参数无效"))
			return
		}
	}
	train, err := h.svc.Rollback(c.Request.Context(), c.Param("id"), req.Reason, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, train)
}
