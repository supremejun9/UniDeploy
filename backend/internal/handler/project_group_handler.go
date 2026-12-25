package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// ProjectGroupHandler 项目/业务组与按组批量成员继承授权接口。
type ProjectGroupHandler struct {
	svc   *service.ProjectGroupService
	perms *service.PermissionService
}

func NewProjectGroupHandler(svc *service.ProjectGroupService, perms *service.PermissionService) *ProjectGroupHandler {
	return &ProjectGroupHandler{svc: svc, perms: perms}
}

type CreateProjectGroupRequest struct {
	Name        string `json:"name" binding:"required"`
	Code        string `json:"code"`
	Description string `json:"description"`
}

type UpdateProjectGroupRequest struct {
	Name        *string `json:"name"`
	Code        *string `json:"code"`
	Description *string `json:"description"`
}

type AddProjectGroupMemberRequest struct {
	UserID string `json:"user_id" binding:"required"`
	Role   string `json:"role" binding:"required"`
}

// requireCreatePerm 校验 applications:create 或 settings:manage 任一权限。
func (h *ProjectGroupHandler) requireCreatePerm(c *gin.Context) bool {
	user := middleware.GetUser(c)
	if user.IsAdmin() {
		return true
	}
	if h.perms == nil {
		response.Fail(c, errx.Forbidden("缺少权限: applications:create 或 settings:manage"))
		return false
	}
	ctx := c.Request.Context()
	if ok, err := h.perms.HasPermission(ctx, user.ID, model.PermApplicationsCreate); err == nil && ok {
		return true
	}
	if ok, err := h.perms.HasPermission(ctx, user.ID, model.PermSettingsManage); err == nil && ok {
		return true
	}
	response.Fail(c, errx.Forbidden("缺少权限: applications:create 或 settings:manage"))
	return false
}

// List GET /api/v1/project-groups
func (h *ProjectGroupHandler) List(c *gin.Context) {
	items, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, items)
}

// Create POST /api/v1/project-groups
func (h *ProjectGroupHandler) Create(c *gin.Context) {
	if !h.requireCreatePerm(c) {
		return
	}
	var req CreateProjectGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	g, err := h.svc.Create(c.Request.Context(), service.CreateProjectGroupInput{
		Name:        req.Name,
		Code:        req.Code,
		Description: req.Description,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, g)
}

// Update PUT /api/v1/project-groups/:id
func (h *ProjectGroupHandler) Update(c *gin.Context) {
	var req UpdateProjectGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	g, err := h.svc.Update(c.Request.Context(), c.Param("id"), service.UpdateProjectGroupInput{
		Name:        req.Name,
		Code:        req.Code,
		Description: req.Description,
	}, middleware.GetUser(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, g)
}

// Delete DELETE /api/v1/project-groups/:id
func (h *ProjectGroupHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id"), middleware.GetUser(c)); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ListMembers GET /api/v1/project-groups/:id/members
func (h *ProjectGroupHandler) ListMembers(c *gin.Context) {
	members, err := h.svc.ListMembers(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, members)
}

// AddMember POST /api/v1/project-groups/:id/members
func (h *ProjectGroupHandler) AddMember(c *gin.Context) {
	var req AddProjectGroupMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	member, err := h.svc.AddMember(c.Request.Context(), c.Param("id"), middleware.GetUser(c), req.UserID, req.Role)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, member)
}

// RemoveMember DELETE /api/v1/project-groups/:id/members/:userId
func (h *ProjectGroupHandler) RemoveMember(c *gin.Context) {
	if err := h.svc.RemoveMember(c.Request.Context(), c.Param("id"), middleware.GetUser(c), c.Param("userId")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
