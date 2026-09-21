package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// UserService 用户管理（admin 专属接口的业务层）
type UserService struct {
	users *repository.UserRepository
}

func NewUserService(users *repository.UserRepository) *UserService {
	return &UserService{users: users}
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
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return nil, errx.NotFound("用户不存在")
	}
	if user.Username == operator && role != model.RoleAdmin {
		return nil, errx.Validation("不能修改自己的角色（避免失去管理员权限）")
	}
	user.Role = role
	if err := s.users.Update(ctx, user); err != nil {
		return nil, err
	}
	return s.users.FindByID(ctx, userID)
}

// Delete 删除用户（软删除）；不允许删除自己
func (s *UserService) Delete(ctx context.Context, userID string, operator string) error {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("用户不存在")
		}
		return err
	}
	if user.Username == operator {
		return errx.Validation("不能删除当前登录的账号")
	}
	return s.users.Delete(ctx, userID)
}
