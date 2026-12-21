package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// UserService 用户管理（admin 专属接口的业务层）
type UserService struct {
	users *repository.UserRepository
	roles *repository.RoleRepository
}

func NewUserService(users *repository.UserRepository, roles *repository.RoleRepository) *UserService {
	return &UserService{users: users, roles: roles}
}

type UserListFilter struct {
	Role string
}

func (s *UserService) List(ctx context.Context, filter UserListFilter) ([]model.User, error) {
	if filter.Role != "" && !model.IsValidRole(filter.Role) {
		return nil, errx.Validation("不合法的角色: " + filter.Role)
	}
	return s.users.List(ctx, repository.UserListFilter{Role: filter.Role})
}

// ListOptions 返回轻量活跃用户目录（供应用成员邀请搜索，最多 50 条）
func (s *UserService) ListOptions(ctx context.Context, q string) ([]repository.UserOption, error) {
	return s.users.SearchOptions(ctx, q, 50)
}

// Invite 创建用户并生成一次性初始密码（返回给管理员转交被邀请人）
func (s *UserService) Invite(ctx context.Context, username string, email string, role string) (*model.User, string, error) {
	username = strings.TrimSpace(username)
	email = strings.TrimSpace(email)
	if username == "" {
		return nil, "", errx.Validation("用户名不能为空")
	}
	if len(username) > 64 {
		return nil, "", errx.Validation("用户名过长（最多 64 字符）")
	}
	if !model.IsValidRole(role) {
		return nil, "", errx.Validation("不合法的角色: " + role)
	}
	exists, err := s.users.ExistsByName(ctx, username, "")
	if err != nil {
		return nil, "", err
	}
	if exists {
		return nil, "", errx.Conflict("用户名已存在: " + username)
	}

	// 生成可读初始密码（16 位）
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return nil, "", errx.Internal("生成初始密码失败")
	}
	initialPassword := base64.RawURLEncoding.EncodeToString(buf)
	hash, err := bcrypt.GenerateFromPassword([]byte(initialPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, "", errx.Internal("密码加密失败")
	}

	user := &model.User{
		Username:     username,
		Email:        email,
		Role:         role,
		PasswordHash: string(hash),
	}
	if err := s.users.Create(ctx, user); err != nil {
		return nil, "", err
	}
	return user, initialPassword, nil
}

// UpdateRole 修改用户角色；不允许修改自己（避免自我降权锁死）
func (s *UserService) UpdateRole(ctx context.Context, userID string, role string, operator string) (*model.User, error) {
	if !model.IsValidRole(role) {
		return nil, errx.Validation("不合法的角色: " + role)
	}
	user, _, err := s.roles.SetUserRoles(ctx, userID, []string{role}, operator)
	return user, err
}

// Delete 删除用户（软删除）；单事务内校验自删、admin 保护与最后活跃 admin 保护
func (s *UserService) Delete(ctx context.Context, userID string, operator string) error {
	return s.users.DeleteProtected(ctx, userID, operator)
}
