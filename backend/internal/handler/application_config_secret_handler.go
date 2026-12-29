package handler

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// ApplicationConfigSecretHandler 处理应用受管配置文件（configMapGenerator）、加密业务 Secret（零入仓）以及 CronJob 手动触发。
type ApplicationConfigSecretHandler struct {
	svc     *service.ApplicationConfigSecretService
	appSvc  *service.ApplicationService
	members *service.ApplicationMemberService
}

func NewApplicationConfigSecretHandler(
	svc *service.ApplicationConfigSecretService,
	appSvc *service.ApplicationService,
	members *service.ApplicationMemberService,
) *ApplicationConfigSecretHandler {
	return &ApplicationConfigSecretHandler{
		svc:     svc,
		appSvc:  appSvc,
		members: members,
	}
}

func (h *ApplicationConfigSecretHandler) requireVisible(c *gin.Context, appID string) bool {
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

func (h *ApplicationConfigSecretHandler) requireManageable(c *gin.Context, appID string) bool {
	if h.members == nil {
		return true
	}
	user := middleware.GetUser(c)
	if err := h.members.RequireManageable(c.Request.Context(), appID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// ---- Config Files (configMapGenerator) ----

// ListConfigFiles GET /api/v1/applications/:id/config-files?environment_id=<envId>
func (h *ApplicationConfigSecretHandler) ListConfigFiles(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	res, err := h.svc.ListConfigFiles(c.Request.Context(), appID, c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// UpsertConfigFile PUT /api/v1/applications/:id/config-files
func (h *ApplicationConfigSecretHandler) UpsertConfigFile(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var req service.UpsertConfigFileInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("配置文件提交参数无效: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, req.EnvironmentID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	res, err := h.svc.UpsertConfigFile(c.Request.Context(), appID, req, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// DeleteConfigFile DELETE /api/v1/applications/:id/config-files/:name?environment_id=<envId>&base_commit_sha=<sha>&description=<desc>
func (h *ApplicationConfigSecretHandler) DeleteConfigFile(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	envID := strings.TrimSpace(c.Query("environment_id"))
	if envID == "" {
		response.Fail(c, errx.Validation("environment_id 不能为空"))
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, envID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	res, err := h.svc.DeleteConfigFile(c.Request.Context(), appID, service.DeleteConfigFileInput{
		EnvironmentID: envID,
		Name:          c.Param("name"),
		BaseCommitSHA: c.Query("base_commit_sha"),
		Description:   c.Query("description"),
	}, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// ---- Encrypted Business Secrets (Zero-Git, Write-Only) ----

// ListSecrets GET /api/v1/applications/:id/secrets?environment_id=<envId>
func (h *ApplicationConfigSecretHandler) ListSecrets(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	items, err := h.svc.ListSecrets(c.Request.Context(), appID, c.Query("environment_id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"items": items})
}

// CreateSecret POST /api/v1/applications/:id/secrets
func (h *ApplicationConfigSecretHandler) CreateSecret(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	var req service.CreateApplicationSecretInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("业务 Secret 参数无效: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, req.EnvironmentID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	res, err := h.svc.CreateSecretWithResult(c.Request.Context(), appID, req, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, res)
}

// UpdateSecret PUT /api/v1/applications/:id/secrets/:secretId
func (h *ApplicationConfigSecretHandler) UpdateSecret(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	var req service.UpdateApplicationSecretInput
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("业务 Secret 更新参数无效: "+err.Error()))
		return
	}
	secretID := c.Param("secretId")
	existing, err := h.svc.GetSecret(c.Request.Context(), appID, secretID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, existing.EnvironmentID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	res, err := h.svc.UpdateSecretWithResult(c.Request.Context(), appID, secretID, req, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// DeleteSecret DELETE /api/v1/applications/:id/secrets/:secretId
func (h *ApplicationConfigSecretHandler) DeleteSecret(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	secretID := c.Param("secretId")
	existing, err := h.svc.GetSecret(c.Request.Context(), appID, secretID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, existing.EnvironmentID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	if err := h.svc.DeleteSecret(c.Request.Context(), appID, secretID, user.Username); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"deleted": true})
}

// SyncSecret POST /api/v1/applications/:id/secrets/:secretId/sync
func (h *ApplicationConfigSecretHandler) SyncSecret(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireManageable(c, appID) {
		return
	}
	secretID := c.Param("secretId")
	existing, err := h.svc.GetSecret(c.Request.Context(), appID, secretID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	user := middleware.GetUser(c)
	if h.appSvc != nil {
		if err := h.appSvc.CheckEnvPermission(c.Request.Context(), appID, existing.EnvironmentID, user, service.EnvActionEditConfig); err != nil {
			response.Fail(c, err)
			return
		}
	}
	secret, err := h.svc.SyncSecret(c.Request.Context(), appID, secretID)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, secret)
}

// ---- Manual CronJob Trigger ----

type TriggerCronJobRequest struct {
	EnvironmentID string `json:"environment_id" binding:"required"`
}

// TriggerCronJob POST /api/v1/applications/:id/cronjobs/trigger
func (h *ApplicationConfigSecretHandler) TriggerCronJob(c *gin.Context) {
	appID := c.Param("id")
	if !h.requireVisible(c, appID) {
		return
	}
	var req TriggerCronJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("请指定目标环境（environment_id）"))
		return
	}
	res, err := h.svc.TriggerCronJob(c.Request.Context(), appID, req.EnvironmentID, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
