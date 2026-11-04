package service

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// PermissionService 权限解析：
// 有效权限 = 用户显式分配角色（user_roles→roles.permissions）的权限并集；
// 未分配任何角色的用户回退到 users.role 的内置权限映射（兼容存量账号）。
// 结果带 60s 缓存，角色/授权变更后最迟 60s 生效（也可调用 Invalidate 立即生效）。
type PermissionService struct {
	roles *repository.RoleRepository
	users *repository.UserRepository

	mu    sync.Mutex
	cache map[string]cachedPerms
}

type cachedPerms struct {
	perms   map[string]struct{}
	expires time.Time
}

const permissionCacheTTL = 60 * time.Second

func NewPermissionService(roles *repository.RoleRepository, users *repository.UserRepository) *PermissionService {
	return &PermissionService{
		roles: roles,
		users: users,
		cache: make(map[string]cachedPerms),
	}
}

// PermissionsOf 返回用户的有效权限集合
func (s *PermissionService) PermissionsOf(ctx context.Context, userID string, fallbackRole string) (map[string]struct{}, error) {
	s.mu.Lock()
	if cached, ok := s.cache[userID]; ok {
		if time.Now().Before(cached.expires) {
			s.mu.Unlock()
			return cached.perms, nil
		}
		// 懒清理：读路径命中过期条目时就地删除，随后走下方重新加载。
		// 取舍：不引入 sweep goroutine（YAGNI）——懒清理已阻止过期条目无限累积，
		// 已删除用户的残留条目在其下次访问时清除，写路径不受影响。
		delete(s.cache, userID)
	}
	s.mu.Unlock()

	perms := map[string]struct{}{}
	// 非 UUID 的用户标识（如损坏的 JWT subject）跳过显式角色查询，直接回退内置映射
	if _, err := uuid.Parse(userID); err == nil {
		roles, err := s.roles.UserRoles(ctx, userID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		for _, role := range roles {
			for _, p := range role.Permissions {
				perms[p] = struct{}{}
			}
		}
	}
	if len(perms) == 0 {
		// 回退：内置角色映射
		for _, p := range model.BuiltinPermissions(fallbackRole) {
			perms[p] = struct{}{}
		}
	}

	s.mu.Lock()
	s.cache[userID] = cachedPerms{perms: perms, expires: time.Now().Add(permissionCacheTTL)}
	s.mu.Unlock()
	return perms, nil
}

// HasPermission 判断用户是否拥有指定权限
func (s *PermissionService) HasPermission(ctx context.Context, userID string, fallbackRole string, perm string) (bool, error) {
	perms, err := s.PermissionsOf(ctx, userID, fallbackRole)
	if err != nil {
		return false, err
	}
	_, ok := perms[perm]
	return ok, nil
}

// PermissionList 返回用户有效权限列表（排序后输出，供登录/Profile 响应做前端按钮级控制）
func (s *PermissionService) PermissionList(ctx context.Context, userID string, fallbackRole string) ([]string, error) {
	perms, err := s.PermissionsOf(ctx, userID, fallbackRole)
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

// Invalidate 清空指定用户（或全部）的权限缓存（角色/授权变更后调用）
func (s *PermissionService) Invalidate(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if userID == "" {
		s.cache = make(map[string]cachedPerms)
		return
	}
	delete(s.cache, userID)
}

// --- 角色管理（admin 专属业务） ---

type RoleService struct {
	roles *repository.RoleRepository
	users *repository.UserRepository
	perms *PermissionService
}

func NewRoleService(roles *repository.RoleRepository, users *repository.UserRepository, perms *PermissionService) *RoleService {
	return &RoleService{roles: roles, users: users, perms: perms}
}

func (s *RoleService) List(ctx context.Context) ([]model.Role, error) {
	return s.roles.List(ctx)
}

func (s *RoleService) Create(ctx context.Context, name string, description string, permissions []string) (*model.Role, error) {
	name = trimString(name)
	if name == "" {
		return nil, errx.Validation("角色名不能为空")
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
	s.perms.Invalidate("") // 权限矩阵变更，全部缓存失效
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
	s.perms.Invalidate("")
	return s.roles.FindByID(ctx, id)
}

func (s *RoleService) Delete(ctx context.Context, id string) error {
	role, err := s.roles.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("角色不存在")
		}
		return err
	}
	if role.IsSystem {
		return errx.Validation("内置角色不可删除")
	}
	if count, err := s.roles.CountByRole(ctx, id); err != nil {
		return err
	} else if count > 0 {
		return errx.Conflict("仍有用户被分配该角色，请先调整用户角色")
	}
	if err := s.roles.Delete(ctx, id); err != nil {
		return err
	}
	s.perms.Invalidate("")
	return nil
}

// SetUserRoles 为用户分配角色集合（写入 user_roles；同时把第一个角色同步到 users.role 以兼容旧逻辑）
func (s *RoleService) SetUserRoles(ctx context.Context, userID string, roleNames []string, operator string) ([]model.Role, error) {
	if len(roleNames) == 0 {
		return nil, errx.Validation("至少分配一个角色")
	}
	user, err := s.rolesFindUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Username == operator {
		return nil, errx.Validation("不能修改自己的角色（避免失去管理员权限）")
	}
	roleIDs := make([]string, 0, len(roleNames))
	var resolved []model.Role
	for _, name := range roleNames {
		role, err := s.roles.FindByName(ctx, name)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, errx.Validation("角色不存在: " + name)
			}
			return nil, err
		}
		roleIDs = append(roleIDs, role.ID)
		resolved = append(resolved, *role)
	}
	if err := s.roles.SetUserRoles(ctx, userID, roleIDs); err != nil {
		return nil, err
	}
	// 同步主角色为第一个角色（兼容 JWT / 旧接口语义）
	if err := s.users.Update(ctx, &model.User{ID: userID, Email: user.Email, Role: resolved[0].Name}); err != nil {
		return nil, err
	}
	s.perms.Invalidate(userID)
	return resolved, nil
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

func (s *RoleService) rolesFindUser(ctx context.Context, userID string) (*model.User, error) {
	return s.users.FindByID(ctx, userID)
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
