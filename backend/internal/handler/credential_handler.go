package handler

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type CredentialHandler struct {
	svc *service.CredentialService
}

func NewCredentialHandler(svc *service.CredentialService) *CredentialHandler {
	return &CredentialHandler{svc: svc}
}

type CreateCredentialRequest struct {
	Name                  string     `json:"name" binding:"required" example:"harbor-main"`
	Type                  string     `json:"type" binding:"required" example:"harbor"`
	Username              string     `json:"username" binding:"required" example:"robot@team"`
	Secret                string     `json:"secret" binding:"required" example:"xxx"`
	RegistryURL           string     `json:"registry_url" example:"https://harbor.example.com"`
	Region                string     `json:"region" example:"cn-north-4"`
	ProjectID             string     `json:"project_id" example:"0a1b2c3d"`
	ExpiresAt             *time.Time `json:"expires_at"`
	InsecureSkipTLSVerify bool       `json:"insecure_skip_tls_verify"`
}

type UpdateCredentialRequest struct {
	Name                  *string    `json:"name" example:"harbor-main"`
	Type                  *string    `json:"type" example:"harbor"`
	Username              *string    `json:"username" example:"robot@team"`
	Secret                *string    `json:"secret" example:"xxx"`
	RegistryURL           *string    `json:"registry_url" example:"https://harbor.example.com"`
	Region                *string    `json:"region" example:"cn-north-4"`
	ProjectID             *string    `json:"project_id" example:"0a1b2c3d"`
	ExpiresAt             *time.Time `json:"expires_at"`
	InsecureSkipTLSVerify *bool      `json:"insecure_skip_tls_verify"`
}

// List
//
//	@Summary		凭证列表
//	@Description	返回镜像仓库凭证列表（Secret 不回显），应用管理关联凭证时复用
//	@Tags			凭证管理
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]model.RegistryCredential}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可访问"
//	@Router			/api/v1/credentials [get]
func (h *CredentialHandler) List(c *gin.Context) {
	creds, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, creds)
}

// Create
//
//	@Summary		创建凭证
//	@Description	新增镜像仓库凭证，密码/SecretKey 加密存储
//	@Tags			凭证管理
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateCredentialRequest								true	"凭证信息"
//	@Success		201		{object}	response.Envelope{data=model.RegistryCredential}	"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		409		{object}	response.ErrorEnvelope	"凭证名称已存在"
//	@Router			/api/v1/credentials [post]
func (h *CredentialHandler) Create(c *gin.Context) {
	var req CreateCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	cred, err := h.svc.Create(c.Request.Context(), service.SaveCredentialInput{
		Name:        req.Name,
		Type:        req.Type,
		Username:    req.Username,
		Secret:      req.Secret,
		RegistryURL: req.RegistryURL,
		Region:      req.Region,
		ProjectID:   req.ProjectID,
		ExpiresAt:   req.ExpiresAt,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	if req.InsecureSkipTLSVerify {
		cred, err = h.svc.SetInsecureSkipTLSVerify(c.Request.Context(), cred.ID, true)
		if err != nil {
			response.Fail(c, err)
			return
		}
	}
	response.Created(c, cred)
}

// Update
//
//	@Summary		更新凭证
//	@Description	部分更新凭证；secret 留空表示沿用已保存值
//	@Tags			凭证管理
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string												true	"凭证 ID（UUID）"
//	@Param			request	body		UpdateCredentialRequest								true	"更新字段"
//	@Success		200		{object}	response.Envelope{data=model.RegistryCredential}	"成功"
//	@Failure		404		{object}	response.ErrorEnvelope	"凭证不存在"
//	@Router			/api/v1/credentials/{id} [put]
func (h *CredentialHandler) Update(c *gin.Context) {
	rawBody, err := c.GetRawData()
	if err != nil {
		response.Fail(c, errx.Validation("请求体读取失败"))
		return
	}
	var req UpdateCredentialRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(rawBody, &rawFields)
	clearExpires := false
	if v, ok := rawFields["expires_at"]; ok && strings.TrimSpace(string(v)) == "null" {
		clearExpires = true
	}
	cred, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateCredentialInput{
		Name:           req.Name,
		Type:           req.Type,
		Username:       req.Username,
		Secret:         req.Secret,
		RegistryURL:    req.RegistryURL,
		Region:         req.Region,
		ProjectID:      req.ProjectID,
		ExpiresAt:      req.ExpiresAt,
		ClearExpiresAt: clearExpires,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	if req.InsecureSkipTLSVerify != nil {
		cred, err = h.svc.SetInsecureSkipTLSVerify(c.Request.Context(), cred.ID, *req.InsecureSkipTLSVerify)
		if err != nil {
			response.Fail(c, err)
			return
		}
	}
	response.OK(c, cred)
}

// Delete
//
//	@Summary		删除凭证
//	@Description	删除镜像仓库凭证；已被应用关联时拒绝删除
//	@Tags			凭证管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"凭证 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		409	{object}	response.ErrorEnvelope	"凭证已被应用关联"
//	@Router			/api/v1/credentials/{id} [delete]
func (h *CredentialHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// Test
//
//	@Summary		测试凭证连通性
//	@Description	使用已保存的凭证访问对应镜像仓库 API 验证有效性
//	@Tags			凭证管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"凭证 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"验证通过"
//	@Failure		400	{object}	response.ErrorEnvelope	"验证失败"
//	@Router			/api/v1/credentials/{id}/test [post]
func (h *CredentialHandler) Test(c *gin.Context) {
	if err := h.svc.TestWithTLS(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "message": "凭证验证通过"})
}

// ListOptions
//
//	@Summary		凭证轻量选项
//	@Description	返回应用表单凭证下拉的轻量选项（不含密钥）；登录用户可读，供新建/编辑应用选择凭证
//	@Tags			凭证管理
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]service.CredentialOption}	"成功"
//	@Router			/api/v1/registry/credential-options [get]
func (h *CredentialHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}

// ListProjects
//
//	@Summary		凭证仓库项目列表
//	@Description	拉取凭证对应仓库的项目/组织列表（Harbor 项目、华为云 SWR 组织），应用表单项目下拉数据源
//	@Tags			凭证管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"凭证 ID（UUID）"
//	@Success		200	{object}	response.Envelope{data=[]string}	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"凭证不存在"
//	@Failure		400	{object}	response.ErrorEnvelope	"拉取失败"
//	@Router			/api/v1/registry/credentials/{id}/projects [get]
func (h *CredentialHandler) ListProjects(c *gin.Context) {
	projects, err := h.svc.ListProjectsWithTLS(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, projects)
}

// References GET /api/v1/credentials/:id/references
func (h *CredentialHandler) References(c *gin.Context) {
	res, err := h.svc.ListReferences(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}

// RepushPullSecrets POST /api/v1/credentials/:id/repush-pull-secrets
func (h *CredentialHandler) RepushPullSecrets(c *gin.Context) {
	res, err := h.svc.RepushPullSecrets(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
