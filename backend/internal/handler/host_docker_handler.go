package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type HostDockerHandler struct {
	svc     *service.HostDockerService
	members *service.ApplicationMemberService
	guard   *middleware.PermissionGuard
}

func NewHostDockerHandler(svc *service.HostDockerService, members *service.ApplicationMemberService, guard ...*middleware.PermissionGuard) *HostDockerHandler {
	var g *middleware.PermissionGuard
	if len(guard) > 0 {
		g = guard[0]
	}
	return &HostDockerHandler{svc: svc, members: members, guard: g}
}

func (h *HostDockerHandler) requireProdPerm(c *gin.Context, envID, permCode, msg string) bool {
	if h.guard == nil {
		return true
	}
	isProd, err := h.svc.IsProductionEnv(c.Request.Context(), envID)
	if err != nil || !isProd {
		return true
	}
	if !h.guard.Has(c, permCode) {
		response.Fail(c, errx.Forbidden(msg))
		return false
	}
	return true
}

func (h *HostDockerHandler) requireVisible(c *gin.Context, appID string) bool {
	if h.members == nil {
		return true
	}
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), appID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

func (h *HostDockerHandler) ListContainers(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	envID := c.Query("environment_id")
	res, err := h.svc.ListContainers(c.Request.Context(), appID, envID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *HostDockerHandler) ContainerLogs(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	envID := c.Query("environment_id")
	if !h.requireProdPerm(c, envID, model.PermPodsLogs, "生产环境查看主机容器日志需要 pods:logs 权限") {
		return
	}
	tail := 200
	if raw := c.Query("tail"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			tail = n
		}
	}
	logs, _, err := h.svc.GetContainerLogs(
		c.Request.Context(),
		appID,
		envID,
		c.Query("host_id"),
		c.Query("container"),
		tail,
	)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"logs": logs})
}

type restartDockerContainerRequest struct {
	EnvironmentID string `json:"environment_id" binding:"required"`
	HostID        string `json:"host_id" binding:"required"`
	Container     string `json:"container" binding:"required"`
}

func (h *HostDockerHandler) RestartContainer(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	var req restartDockerContainerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if !h.requireProdPerm(c, req.EnvironmentID, model.PermPodsExec, "生产环境重启主机容器需要 pods:exec 权限") {
		return
	}
	if err := h.svc.RestartContainer(c.Request.Context(), appID, req.EnvironmentID, req.HostID, req.Container); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"restarted": true})
}
