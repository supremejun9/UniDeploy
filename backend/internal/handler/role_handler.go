package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model" // Swagger response types
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type RoleHandler struct {
	svc   *service.RoleService
	perms *service.PermissionService
}

func NewRoleHandler(svc *service.RoleService, perms *service.PermissionService) *RoleHandler {
	return &RoleHandler{svc: svc, perms: perms}
}

// ensurePermissionCeiling 权限天花板：操作者只能授予自己持有的权限，
// 防止仅持 settings:manage 的角色自我扩权至全权限（垂直提权）
func (h *RoleHandler) ensurePermissionCeiling(c *gin.Context, permissions []string) error {
	operator := middleware.GetUser(c)
	if operator.IsAdmin() {
		return nil
	}
	for _, p := range permissions {
		ok, err := h.perms.HasPermission(c.Request.Context(), operator.ID, p)
		if err != nil {
			return errx.Forbidden("无法核实操作者权限，禁止授予 " + p)
		}
		if !ok {
			return errx.Forbidden("权限天花板：不能授予自己不具备的权限 " + p)
		}
	}
	return nil
}

// List
//
//	@Summary		角色列表
//	@Description	返回全部角色（内置 + 自定义）及权限标识
//	@Tags			角色
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]model.Role}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"缺少权限"
//	@Router			/api/v1/roles [get]
func (h *RoleHandler) List(c *gin.Context) {
	roles, err := h.svc.List(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, roles)
}

type UpsertRoleRequest struct {
	Name        string   `json:"name" binding:"required" example:"release-manager"`
	Description string   `json:"description" example:"发布经理：部署与审批"`
	Permissions []string `json:"permissions" binding:"required"`
}

// Create
//
//	@Summary		新建角色
//	@Description	创建自定义角色并勾选权限
//	@Tags			角色
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		UpsertRoleRequest						true	"角色信息"
//	@Success		201		{object}	response.Envelope{data=model.Role}		"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		409		{object}	response.ErrorEnvelope	"角色名已存在"
//	@Router			/api/v1/roles [post]
func (h *RoleHandler) Create(c *gin.Context) {
	var req UpsertRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.ensurePermissionCeiling(c, req.Permissions); err != nil {
		response.Fail(c, err)
		return
	}
	role, err := h.svc.Create(c.Request.Context(), req.Name, req.Description, req.Permissions)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, role)
}

// Update
//
//	@Summary		更新角色权限
//	@Description	修改自定义角色的描述与权限（内置角色不可修改）
//	@Tags			角色
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string									true	"角色 ID（UUID）"
//	@Param			request	body		UpsertRoleRequest						true	"角色信息"
//	@Success		200		{object}	response.Envelope{data=model.Role}		"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"内置角色不可修改"
//	@Failure		404		{object}	response.ErrorEnvelope	"角色不存在"
//	@Router			/api/v1/roles/{id} [put]
func (h *RoleHandler) Update(c *gin.Context) {
	var req UpsertRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.ensurePermissionCeiling(c, req.Permissions); err != nil {
		response.Fail(c, err)
		return
	}
	role, err := h.svc.Update(c.Request.Context(), c.Param("id"), req.Description, req.Permissions)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, role)
}

// Delete
//
//	@Summary		删除角色
//	@Description	删除自定义角色（内置角色不可删除；有用户分配时需先调整）
//	@Tags			角色
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"角色 ID（UUID）"
//	@Success		200	{object}	response.Envelope		"成功"
//	@Failure		400	{object}	response.ErrorEnvelope	"内置角色不可删除 / 仍有用户分配"
//	@Failure		404	{object}	response.ErrorEnvelope	"角色不存在"
//	@Router			/api/v1/roles/{id} [delete]
func (h *RoleHandler) Delete(c *gin.Context) {
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
