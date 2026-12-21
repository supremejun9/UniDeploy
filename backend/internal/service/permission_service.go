package service

import (
	"context"
	"errors"
	"sort"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

type PermissionService struct {
	roles *repository.RoleRepository
}

func NewPermissionService(roles *repository.RoleRepository) *PermissionService {
	return &PermissionService{roles: roles}
}

func (s *PermissionService) permissionsOf(ctx context.Context, userID string) (map[string]struct{}, error) {
	id, err := uuid.Parse(userID)
	if err != nil {
		return nil, nil
	}
	return s.roles.EffectivePermissions(ctx, id.String())
}

func (s *PermissionService) HasPermission(ctx context.Context, userID, perm string) (bool, error) {
	perms, err := s.permissionsOf(ctx, userID)
	if err != nil {
		return false, err
	}
	_, ok := perms[perm]
	return ok, nil
}

// IsAdmin 判断用户有效角色是否含 admin（多角色并集 + 自定义角色授权均按有效角色判定，
// 前端据此替代硬编码 user.role === 'admin'）
func (s *PermissionService) IsAdmin(ctx context.Context, userID string) (bool, error) {
	roles, err := s.EffectiveRoles(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, r := range roles {
		if r == model.RoleAdmin {
			return true, nil
		}
	}
	return false, nil
}

// EffectiveRoles 返回用户全部有效角色名列表（多角色并集，无显式分配时回退主角色）
func (s *PermissionService) EffectiveRoles(ctx context.Context, userID string) ([]string, error) {
	id, err := uuid.Parse(userID)
	if err != nil {
		return nil, nil
	}
	return s.roles.EffectiveRoles(ctx, id.String())
}

// PermissionList 返回用户有效权限列表（排序后输出，供登录/Profile 响应做前端按钮级控制）
func (s *PermissionService) PermissionList(ctx context.Context, userID string) ([]string, error) {
	perms, err := s.permissionsOf(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(perms))
	for p := range perms {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

type RoleService struct {
	roles *repository.RoleRepository
}

func NewRoleService(roles *repository.RoleRepository) *RoleService {
	return &RoleService{roles: roles}
}

func (s *RoleService) List(ctx context.Context) ([]model.Role, error) {
	return s.roles.List(ctx)
}

func (s *RoleService) Create(ctx context.Context, name string, description string, permissions []string) (*model.Role, error) {
	name = trimString(name)
	if name == "" {
		return nil, errx.Validation("角色名不能为空")
	}
	if utf8.RuneCountInString(name) > 100 {
		return nil, errx.Validation("角色名不能超过 100 字符")
	}
	if err := validatePermissions(permissions); err != nil {
		return nil, err
	}
	if exists, err := s.roles.ExistsByName(ctx, name, ""); err != nil {
		return nil, err
	} else if exists {
		return nil, errx.Conflict("角色名已存在: " + name)
	}
	role := &model.Role{
		Name:        name,
		Description: description,
		Permissions: model.StringList(permissions),
	}
	if err := s.roles.Create(ctx, role); err != nil {
		return nil, err
	}
	return role, nil
}

func (s *RoleService) Update(ctx context.Context, id string, description string, permissions []string) (*model.Role, error) {
	role, err := s.roles.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("角色不存在")
		}
		return nil, err
	}
	if role.IsSystem {
		return nil, errx.Validation("内置角色不可修改，请创建自定义角色")
	}
	if err := validatePermissions(permissions); err != nil {
		return nil, err
	}
	role.Description = description
	role.Permissions = model.StringList(permissions)
	if err := s.roles.Update(ctx, role); err != nil {
		return nil, err
	}
	return s.roles.FindByID(ctx, id)
}

func (s *RoleService) Delete(ctx context.Context, id string) error {
	err := s.roles.Delete(ctx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errx.NotFound("角色不存在")
	}
	return err
}

func (s *RoleService) SetUserRoles(ctx context.Context, userID string, roleNames []string, operator string) ([]model.Role, error) {
	_, roles, err := s.roles.SetUserRoles(ctx, userID, roleNames, operator)
	return roles, err
}

// PermissionsForRoles 解析一组角色名的权限并集（供 UserHandler 权限天花板校验）
func (s *RoleService) PermissionsForRoles(ctx context.Context, roleNames []string) ([]string, error) {
	return s.roles.PermissionsForRoles(ctx, roleNames)
}

// UserRoles 返回用户的有效角色名列表：优先显式分配，否则回退内置主角色
func (s *RoleService) UserRoles(ctx context.Context, userID string, fallbackRole string) []string {
	roles, err := s.roles.UserRoles(ctx, userID)
	if err == nil && len(roles) > 0 {
		names := make([]string, 0, len(roles))
		for _, r := range roles {
			names = append(names, r.Name)
		}
		return names
	}
	return []string{fallbackRole}
}

// UserRolesBatch 批量返回多个用户的有效角色名（优先显式分配，否则回退主角色），避免列表页 N+1 查询
func (s *RoleService) UserRolesBatch(ctx context.Context, users []model.User) map[string][]string {
	out := make(map[string][]string, len(users))
	if len(users) == 0 {
		return out
	}
	ids := make([]string, 0, len(users))
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	explicit, err := s.roles.UserRolesBatch(ctx, ids)
	for _, u := range users {
		if err == nil && len(explicit[u.ID]) > 0 {
			out[u.ID] = explicit[u.ID]
		} else {
			out[u.ID] = []string{u.Role}
		}
	}
	return out
}

func trimString(s string) string {
	out := []rune(s)
	i, j := 0, len(out)-1
	for i <= j && (out[i] == ' ' || out[i] == '\t') {
		i++
	}
	for j >= i && (out[j] == ' ' || out[j] == '\t') {
		j--
	}
	return string(out[i : j+1])
}

func validatePermissions(permissions []string) error {
	if len(permissions) == 0 {
		return errx.Validation("至少勾选一个权限")
	}
	for _, p := range permissions {
		if !model.IsValidPermission(p) {
			return errx.Validation("不合法的权限标识: " + p)
		}
	}
	return nil
}
