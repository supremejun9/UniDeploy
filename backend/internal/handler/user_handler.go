package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

type UserHandler struct {
	svc   *service.UserService
	roles *service.RoleService
	perms *service.PermissionService
}

func NewUserHandler(svc *service.UserService, roles *service.RoleService) *UserHandler {
	return &UserHandler{svc: svc, roles: roles}
}

// SetPermissionService 注入权限解析器（用于 users:manage 权限天花板校验）
func (h *UserHandler) SetPermissionService(perms *service.PermissionService) {
	h.perms = perms
}

// ensureRoleGrantAllowed 角色与权限天花板：
//  1. admin 有效角色绕过；
//  2. 非 admin 不可授予 admin 角色；
//  3. 非 admin 只能授予权限全部落在自己已有权限集合内的角色（防止仅持 users:manage
//     的自定义角色通过邀请或分配高权限角色垂直提权）
func (h *UserHandler) ensureRoleGrantAllowed(c *gin.Context, roles ...string) error {
	operator := middleware.GetUser(c)
	if operator.IsAdmin() {
		return nil
	}
	for _, r := range roles {
		if r == model.RoleAdmin {
			return errx.Forbidden("角色天花板：仅 admin 可以授予 admin 角色")
		}
	}
	if h.perms == nil || h.roles == nil {
		return errx.Forbidden("无法核实操作者权限，禁止授予该角色")
	}
	targetPerms, err := h.roles.PermissionsForRoles(c.Request.Context(), roles)
	if err != nil {
		return err
	}
	for _, p := range targetPerms {
		ok, perr := h.perms.HasPermission(c.Request.Context(), operator.ID, p)
		if perr != nil {
			return errx.Forbidden("无法核实操作者权限，禁止授予包含 " + p + " 的角色")
		}
		if !ok {
			return errx.Forbidden("权限天花板：不能授予包含自己不具备权限（" + p + "）的角色")
		}
	}
	return nil
}

// ListOptions
//
//	@Summary		用户目录选项（轻量搜索）
//	@Description	任意已登录用户按用户名或邮箱搜索活跃用户，仅返回 id/username/email（最多 50 条），供应用成员邀请下拉使用
//	@Tags			用户
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q	query		string								false	"按用户名或邮箱模糊搜索"
//	@Success		200	{object}	response.Envelope{data=[]repository.UserOption}	"成功"
//	@Router			/api/v1/users/options [get]
func (h *UserHandler) ListOptions(c *gin.Context) {
	options, err := h.svc.ListOptions(c.Request.Context(), c.Query("q"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, options)
}

// List
//
//	@Summary		用户列表
//	@Description	返回全部用户，支持按角色筛选（role=admin/ops/developer），仅管理员可见
//	@Tags			用户
//	@Produce		json
//	@Security		BearerAuth
//	@Param			role	query		string								false	"按角色筛选"
//	@Success		200		{object}	response.Envelope{data=[]model.User}	"成功"
//	@Failure		400		{object}	response.ErrorEnvelope				"参数错误"
//	@Failure		401		{object}	response.ErrorEnvelope				"未认证"
//	@Failure		403		{object}	response.ErrorEnvelope				"仅管理员可访问"
//	@Router			/api/v1/users [get]
func (h *UserHandler) List(c *gin.Context) {
	users, err := h.svc.List(c.Request.Context(), service.UserListFilter{
		Role: c.Query("role"),
	})
	if err != nil {
		response.Fail(c, err)
		return
	}
	// 批量附加有效角色名（单次查询消除 N+1；显式分配优先，回退主角色）
	type userWithRoles struct {
		model.User
		Roles []string `json:"roles"`
	}
	rolesByUser := h.roles.UserRolesBatch(c.Request.Context(), users)
	result := make([]userWithRoles, 0, len(users))
	for _, u := range users {
		result = append(result, userWithRoles{
			User:  u,
			Roles: rolesByUser[u.ID],
		})
	}
	response.OK(c, result)
}

type InviteUserRequest struct {
	Username string `json:"username" binding:"required" example:"zhangsan"`
	Email    string `json:"email" example:"zhangsan@example.com"`
	Role     string `json:"role" binding:"required" example:"developer"`
}

type InviteUserResponse struct {
	User            model.User `json:"user"`
	InitialPassword string     `json:"initial_password"`
}

// Invite
//
//	@Summary		邀请用户
//	@Description	创建用户并生成一次性初始密码（仅本次响应返回，请转交被邀请人）
//	@Tags			用户
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		InviteUserRequest								true	"用户信息"
//	@Success		201		{object}	response.Envelope{data=InviteUserResponse}		"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Failure		409		{object}	response.ErrorEnvelope	"用户名已存在"
//	@Router			/api/v1/users [post]
func (h *UserHandler) Invite(c *gin.Context) {
	var req InviteUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.ensureRoleGrantAllowed(c, req.Role); err != nil {
		response.Fail(c, err)
		return
	}
	user, initialPassword, err := h.svc.Invite(c.Request.Context(), req.Username, req.Email, req.Role)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, InviteUserResponse{User: *user, InitialPassword: initialPassword})
}

type UpdateRoleRequest struct {
	Role string `json:"role" binding:"required" example:"ops"`
}

// UpdateRole
//
//	@Summary		修改用户角色
//	@Description	更新用户角色（admin/ops/developer）；不允许修改自己的角色
//	@Tags			用户
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string											true	"用户 ID（UUID）"
//	@Param			request	body		UpdateRoleRequest								true	"新角色"
//	@Success		200		{object}	response.Envelope{data=model.User}				"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403		{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Failure		404		{object}	response.ErrorEnvelope	"用户不存在"
//	@Router			/api/v1/users/{id}/role [put]
func (h *UserHandler) UpdateRole(c *gin.Context) {
	var req UpdateRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.ensureRoleGrantAllowed(c, req.Role); err != nil {
		response.Fail(c, err)
		return
	}
	user := middleware.GetUser(c)
	updated, err := h.svc.UpdateRole(c.Request.Context(), c.Param("id"), req.Role, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, updated)
}

// Delete
//
//	@Summary		删除用户
//	@Description	软删除用户（保留历史记录中的操作人信息）；不允许删除自己
//	@Tags			用户
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string					true	"用户 ID（UUID）"
//	@Success		200	{object}	response.Envelope		"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"仅管理员可操作"
//	@Failure		404	{object}	response.ErrorEnvelope	"用户不存在"
//	@Router			/api/v1/users/{id} [delete]
func (h *UserHandler) Delete(c *gin.Context) {
	user := middleware.GetUser(c)
	if err := h.svc.Delete(c.Request.Context(), c.Param("id"), user.Username); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

type SetRolesRequest struct {
	Roles []string `json:"roles" binding:"required" example:"ops,developer"`
}

// SetRoles
//
//	@Summary		为用户分配角色（多角色）
//	@Description	整体替换用户绑定的角色集合；生效权限为多个角色权限的并集，主角色同步为第一个
//	@Tags			用户
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string										true	"用户 ID（UUID）"
//	@Param			request	body		SetRolesRequest								true	"角色名列表"
//	@Success		200		{object}	response.Envelope{data=[]model.Role}		"成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败 / 不能修改自己的角色"
//	@Failure		404		{object}	response.ErrorEnvelope	"用户或角色不存在"
//	@Router			/api/v1/users/{id}/roles [put]
func (h *UserHandler) SetRoles(c *gin.Context) {
	var req SetRolesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	if err := h.ensureRoleGrantAllowed(c, req.Roles...); err != nil {
		response.Fail(c, err)
		return
	}
	user := middleware.GetUser(c)
	roles, err := h.roles.SetUserRoles(c.Request.Context(), c.Param("id"), req.Roles, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, roles)
}
