package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
	"net/http"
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
func (h *ApplicationHandler) SaveValues(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var in service.SaveApplicationValues
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("提交参数无效或内容过大"))
		return
	}
	commit, err := h.svc.SaveValues(c.Request.Context(), c.Param("id"), in, middleware.GetUser(c).Username, c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"commit_id": commit})
}

func (h *ApplicationHandler) SaveDeploymentConfig(c *gin.Context) {
	if !h.requireManageable(c, c.Param("id")) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var in service.UpdateDeploymentConfig
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Fail(c, errx.Validation("副本数或资源限制参数无效"))
		return
	}
	commit, err := h.svc.SaveDeploymentConfig(c.Request.Context(), c.Param("id"), in, middleware.GetUser(c).Username, c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"commit_id": commit})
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
