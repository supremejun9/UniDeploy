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

type GitLabRepoHandler struct {
	svc *service.GitLabRepoService
}

func NewGitLabRepoHandler(svc *service.GitLabRepoService) *GitLabRepoHandler {
	return &GitLabRepoHandler{svc: svc}
}

type CreateGitLabRepoRequest struct {
	Name          string     `json:"name" binding:"required" example:"deploy-templates"`
	URL           string     `json:"url" binding:"required" example:"https://gitlab.example.com/devops/deploy-templates.git"`
	Token         string     `json:"token" binding:"required" example:"glpat-xxx"`
	DefaultBranch string     `json:"default_branch" example:"main"`
	Purpose       string     `json:"purpose" binding:"required" example:"template"`
	ExpiresAt     *time.Time `json:"expires_at"`
}

type UpdateGitLabRepoRequest struct {
	Name          *string    `json:"name" example:"deploy-templates"`
	URL           *string    `json:"url" example:"https://gitlab.example.com/devops/deploy-templates.git"`
	Token         *string    `json:"token" example:"glpat-xxx"`
	DefaultBranch *string    `json:"default_branch" example:"main"`
	Purpose       *string    `json:"purpose" example:"template"`
	ExpiresAt     *time.Time `json:"expires_at"`
}

// List
//
//	@Summary		GitLab 仓库列表
//	@Description	返回已配置的 GitLab 仓库（Token 不回显）
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]model.GitLabRepo}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"无权访问"
//	@Router			/api/v1/settings/gitlab/repos [get]
func (h *GitLabRepoHandler) List(c *gin.Context) {
	repos, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, repos)
}

// Create
//
//	@Summary		创建 GitLab 仓库配置
//	@Description	新增 GitLab 仓库接入配置（用途当前固定 template），Token 加密存储
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateGitLabRepoRequest							true	"仓库配置"
//	@Success		201		{object}	response.Envelope{data=model.GitLabRepo}	"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		409		{object}	response.ErrorEnvelope	"仓库名称已存在"
//	@Router			/api/v1/settings/gitlab/repos [post]
func (h *GitLabRepoHandler) Create(c *gin.Context) {
	var req CreateGitLabRepoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	repo, err := h.svc.Create(c.Request.Context(), service.SaveGitLabRepoInput{
		Name:          req.Name,
		URL:           req.URL,
		Token:         req.Token,
		DefaultBranch: req.DefaultBranch,
		Purpose:       req.Purpose,
		ExpiresAt:     req.ExpiresAt,
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, repo)
}

// Update
//
//	@Summary		更新 GitLab 仓库配置
//	@Description	更新仓库配置；token 留空表示沿用已保存值
//	@Tags			系统设置
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"仓库 ID（UUID）"
//	@Param			request	body		UpdateGitLabRepoRequest							true	"更新字段"
//	@Success		200		{object}	response.Envelope{data=model.GitLabRepo}	"成功"
//	@Failure		404		{object}	response.ErrorEnvelope	"仓库不存在"
//	@Failure		409		{object}	response.ErrorEnvelope	"仓库名称已存在"
//	@Router			/api/v1/settings/gitlab/repos/{id} [put]
func (h *GitLabRepoHandler) Update(c *gin.Context) {
	rawBody, err := c.GetRawData()
	if err != nil {
		response.Fail(c, errx.Validation("请求体读取失败"))
		return
	}
	var req UpdateGitLabRepoRequest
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
	in := service.SaveGitLabRepoInput{
		ExpiresAt:      req.ExpiresAt,
		ClearExpiresAt: clearExpires,
	}
	if req.Name != nil {
		in.Name = *req.Name
	}
	if req.URL != nil {
		in.URL = *req.URL
	}
	if req.Token != nil {
		in.Token = *req.Token
	}
	if req.DefaultBranch != nil {
		in.DefaultBranch = *req.DefaultBranch
	}
	if req.Purpose != nil {
		in.Purpose = *req.Purpose
	}
	repo, err := h.svc.Update(c.Request.Context(), c.Param("id"), in)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, repo)
}

// Delete
//
//	@Summary		删除 GitLab 仓库配置
//	@Description	软删仓库配置
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"仓库 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"仓库不存在"
//	@Router			/api/v1/settings/gitlab/repos/{id} [delete]
func (h *GitLabRepoHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// Test
//
//	@Summary		测试 GitLab 仓库连接
//	@Description	使用已保存配置调用 GitLab API 验证连通性与 Token 有效性
//	@Tags			系统设置
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path	string	true	"仓库 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"连接成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"仓库不存在"
//	@Router			/api/v1/settings/gitlab/repos/{id}/test [post]
func (h *GitLabRepoHandler) Test(c *gin.Context) {
	if err := h.svc.Test(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "message": "GitLab 连接成功"})
}

// References GET /api/v1/settings/gitlab/repos/:id/references
func (h *GitLabRepoHandler) References(c *gin.Context) {
	res, err := h.svc.ListReferences(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, res)
}
