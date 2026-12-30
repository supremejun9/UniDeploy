package handler

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

func (h *ApplicationHandler) GetValues(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	v, err := h.svc.GetValues(c.Request.Context(), c.Param("id"), c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, v)
}

func (h *ApplicationHandler) DiscoverNetworkCompanions(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	res, err := h.svc.DiscoverNetworkCompanions(c.Request.Context(), c.Param("id"), c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *ApplicationHandler) SaveValues(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	user := middleware.GetUser(c)
	envID := c.Query("environment_id")
	if err := h.svc.CheckEnvPermission(c.Request.Context(), c.Param("id"), envID, user, service.EnvActionEditConfig); err != nil {
		response.Fail(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var in service.SaveApplicationValues
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("提交参数无效或内容过大"))
		return
	}
	res, err := h.svc.SaveValues(c.Request.Context(), c.Param("id"), in, user.Username, envID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *ApplicationHandler) SaveDeploymentConfig(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	user := middleware.GetUser(c)
	envID := c.Query("environment_id")
	if err := h.svc.CheckEnvPermission(c.Request.Context(), c.Param("id"), envID, user, service.EnvActionEditConfig); err != nil {
		response.Fail(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var in service.UpdateDeploymentConfig
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("副本数或资源限制参数无效"))
		return
	}
	res, err := h.svc.SaveDeploymentConfig(c.Request.Context(), c.Param("id"), in, user.Username, envID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

type RestartApplicationRequest struct {
	EnvironmentID string `json:"environment_id"`
	Reason        string `json:"reason"`
}

func (h *ApplicationHandler) Restart(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var req RestartApplicationRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
			response.Fail(c, errx.Validation("滚动重启参数无效"))
			return
		}
	}
	envID := strings.TrimSpace(req.EnvironmentID)
	if envID == "" {
		envID = strings.TrimSpace(c.Query("environment_id"))
	}
	user := middleware.GetUser(c)
	if err := h.svc.CheckEnvPermission(c.Request.Context(), c.Param("id"), envID, user, service.EnvActionRestart); err != nil {
		response.Fail(c, err)
		return
	}
	res, err := h.svc.RestartApplication(c.Request.Context(), c.Param("id"), envID, req.Reason, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// GetPermissions GET /api/v1/applications/:id/permissions?environment_id=<envId>
func (h *ApplicationHandler) GetPermissions(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	matrix, err := h.svc.GetAppEnvPermissions(c.Request.Context(), c.Param("id"), c.Query("environment_id"), middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, matrix)
}

// Scale POST /api/v1/applications/:id/scale
func (h *ApplicationHandler) Scale(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var req service.ScaleApplicationInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("休眠/恢复参数无效: "+err.Error()))
		return
	}
	if strings.TrimSpace(req.EnvironmentID) == "" {
		req.EnvironmentID = strings.TrimSpace(c.Query("environment_id"))
	}
	res, err := h.svc.ScaleApplication(c.Request.Context(), c.Param("id"), req, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// UnbindEnvironment DELETE /api/v1/applications/:id/environments/:envId
func (h *ApplicationHandler) UnbindEnvironment(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	var in service.UnbindEnvironmentInput
	if c.Request.ContentLength != 0 {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		if err := c.ShouldBindJSON(&in); err != nil && err != io.EOF {
			response.Fail(c, errx.Validation("解绑参数无效"))
			return
		}
	}
	if v := strings.TrimSpace(c.Query("destroy_workload")); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			in.DestroyWorkload = parsed
		}
	}
	if in.ConfirmName == "" {
		in.ConfirmName = strings.TrimSpace(c.Query("confirm_name"))
	}
	if in.Reason == "" {
		in.Reason = strings.TrimSpace(c.Query("reason"))
	}
	res, err := h.svc.UnbindEnvironment(c.Request.Context(), c.Param("id"), c.Param("envId"), in, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

type UpdateGitOpsSyncPolicyRequest struct {
	EnvironmentID string `json:"environment_id"`
	AutoSync      *bool  `json:"auto_sync"`
	SelfHeal      *bool  `json:"self_heal"`
}

func (h *ApplicationHandler) UpdateGitOpsSyncPolicy(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var req UpdateGitOpsSyncPolicyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("同步策略参数无效"))
		return
	}
	envID := strings.TrimSpace(req.EnvironmentID)
	if envID == "" {
		envID = strings.TrimSpace(c.Query("environment_id"))
	}
	user := middleware.GetUser(c)
	if err := h.svc.CheckEnvPermission(c.Request.Context(), c.Param("id"), envID, user, service.EnvActionEditConfig); err != nil {
		response.Fail(c, err)
		return
	}
	binding, err := h.svc.UpdateGitOpsSyncPolicy(c.Request.Context(), c.Param("id"), envID, req.AutoSync, req.SelfHeal)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, binding)
}

func (h *ApplicationHandler) GetBuildConfig(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	cfg, err := h.svc.GetBuildConfig(c.Request.Context(), c.Param("id"), c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cfg)
}

func (h *ApplicationHandler) SaveBuildConfig(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	var in service.SaveApplicationBuildConfig
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("构建配置参数无效"))
		return
	}
	cfg, err := h.svc.SaveBuildConfig(c.Request.Context(), c.Param("id"), c.Query("environment_id"), in, middleware.GetUser(c).Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, cfg)
}

func (h *ApplicationHandler) PreflightEnvironmentOnboard(c *gin.Context) {
	if !h.requireVisible(c, c.Param("id")) {
		return
	}
	res, err := h.svc.PreflightEnvironmentOnboard(c.Request.Context(), c.Param("id"), c.Param("envId"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

func (h *ApplicationHandler) BindEnvironment(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var in service.BindEnvironmentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("环境接入参数无效"))
		return
	}
	binding, err := h.svc.BindEnvironment(c.Request.Context(), c.Param("id"), in, middleware.GetUser(c).Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, binding)
}
