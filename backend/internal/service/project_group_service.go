package service

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

var projectGroupCodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ProjectGroupService 项目/业务组治理服务（应用分组筛选 + 按组批量成员继承授权）。
type ProjectGroupService struct {
	groups *repository.ProjectGroupRepository
	users  *repository.UserRepository
	perms  *PermissionService
}

func NewProjectGroupService(
	groups *repository.ProjectGroupRepository,
	users *repository.UserRepository,
	perms *PermissionService,
) *ProjectGroupService {
	return &ProjectGroupService{groups: groups, users: users, perms: perms}
}

type CreateProjectGroupInput struct {
	Name        string
	Code        string
	Description string
}

type UpdateProjectGroupInput struct {
	Name        *string
	Code        *string
	Description *string
}

func (s *ProjectGroupService) List(ctx context.Context) ([]model.ProjectGroup, error) {
	items, err := s.groups.List(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.ProjectGroup{}
	}
	return items, nil
}

func (s *ProjectGroupService) Create(ctx context.Context, in CreateProjectGroupInput, user middleware.CurrentUser) (*model.ProjectGroup, error) {
	name := strings.TrimSpace(in.Name)
	code := strings.TrimSpace(in.Code)
	desc := strings.TrimSpace(in.Description)
	if name == "" {
		return nil, errx.Validation("项目组名称不能为空")
	}
	if len(name) > 120 {
		return nil, errx.Validation("项目组名称长度不能超过 120 字符")
	}
	if code != "" {
		if len(code) > 100 || !projectGroupCodePattern.MatchString(code) {
			return nil, errx.Validation("项目组编码仅支持字母、数字及 . _ - 且长度不超过 100 字符")
		}
	}
	if len(desc) > 500 {
		return nil, errx.Validation("项目组描述长度不能超过 500 字符")
	}
	exists, err := s.groups.ExistsByName(ctx, name, "")
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, errx.Conflict("项目组名称已存在: " + name)
	}
	g := &model.ProjectGroup{
		Name:        name,
		Code:        code,
		Description: desc,
		CreatedBy:   user.Username,
	}
	if err := s.groups.Create(ctx, g); err != nil {
		return nil, err
	}
	// 创建者自动加入为项目组 owner，避免非 admin 创建后无法管理成员
	if user.ID != "" {
		if _, err := uuid.Parse(user.ID); err == nil {
			_ = s.groups.AddMember(ctx, g.ID, user.ID, model.AppMemberRoleOwner)
			g.MemberCount = 1
		}
	}
	return g, nil
}

func (s *ProjectGroupService) Update(ctx context.Context, id string, in UpdateProjectGroupInput, user middleware.CurrentUser) (*model.ProjectGroup, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, errx.NotFound("项目组不存在")
	}
	g, err := s.groups.FindByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("项目组不存在")
		}
		return nil, err
	}
	if err := s.requireGroupManageable(ctx, g.ID, user); err != nil {
		return nil, err
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return nil, errx.Validation("项目组名称不能为空")
		}
		if len(name) > 120 {
			return nil, errx.Validation("项目组名称长度不能超过 120 字符")
		}
		if name != g.Name {
			exists, err := s.groups.ExistsByName(ctx, name, g.ID)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, errx.Conflict("项目组名称已存在: " + name)
			}
		}
		g.Name = name
	}
	if in.Code != nil {
		code := strings.TrimSpace(*in.Code)
		if code != "" && (len(code) > 100 || !projectGroupCodePattern.MatchString(code)) {
			return nil, errx.Validation("项目组编码仅支持字母、数字及 . _ - 且长度不超过 100 字符")
		}
		g.Code = code
	}
	if in.Description != nil {
		desc := strings.TrimSpace(*in.Description)
		if len(desc) > 500 {
			return nil, errx.Validation("项目组描述长度不能超过 500 字符")
		}
		g.Description = desc
	}
	if err := s.groups.Update(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}

// Delete 删除项目组：事务内先把所属应用的 project_id 置 NULL，再软删除项目组（绝不级联删除应用）。
func (s *ProjectGroupService) Delete(ctx context.Context, id string, user middleware.CurrentUser) error {
	if _, err := uuid.Parse(id); err != nil {
		return errx.NotFound("项目组不存在")
	}
	if _, err := s.groups.FindByID(ctx, id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("项目组不存在")
		}
		return err
	}
	if err := s.requireGroupManageable(ctx, id, user); err != nil {
		return err
	}
	if err := s.groups.Delete(ctx, id); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("项目组不存在")
		}
		return err
	}
	return nil
}

func (s *ProjectGroupService) ListMembers(ctx context.Context, groupID string) ([]repository.ProjectGroupMemberView, error) {
	if _, err := uuid.Parse(groupID); err != nil {
		return nil, errx.NotFound("项目组不存在")
	}
	if _, err := s.groups.FindByID(ctx, groupID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("项目组不存在")
		}
		return nil, err
	}
	return s.groups.ListMembers(ctx, groupID)
}

func (s *ProjectGroupService) AddMember(ctx context.Context, groupID string, operator middleware.CurrentUser, targetUserID, role string) (*repository.ProjectGroupMemberView, error) {
	if _, err := uuid.Parse(groupID); err != nil {
		return nil, errx.NotFound("项目组不存在")
	}
	if _, err := s.groups.FindByID(ctx, groupID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errx.NotFound("项目组不存在")
		}
		return nil, err
	}
	if err := s.requireGroupManageable(ctx, groupID, operator); err != nil {
		return nil, err
	}
	role = strings.TrimSpace(role)
	if !model.IsValidApplicationMemberRole(role) {
		return nil, errx.Validation("成员角色仅支持 owner / member")
	}
	if _, err := uuid.Parse(targetUserID); err != nil {
		return nil, errx.Validation("目标用户不存在")
	}
	exists, err := s.users.ExistsByID(ctx, targetUserID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, errx.Validation("目标用户不存在")
	}
	if err := s.groups.AddMember(ctx, groupID, targetUserID, role); err != nil {
		return nil, err
	}
	members, err := s.groups.ListMembers(ctx, groupID)
	if err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].UserID == targetUserID {
			return &members[i], nil
		}
	}
	return &repository.ProjectGroupMemberView{
		ProjectGroupID: groupID,
		UserID:         targetUserID,
		Role:           role,
	}, nil
}

func (s *ProjectGroupService) RemoveMember(ctx context.Context, groupID string, operator middleware.CurrentUser, targetUserID string) error {
	if _, err := uuid.Parse(groupID); err != nil {
		return errx.NotFound("项目组不存在")
	}
	if _, err := s.groups.FindByID(ctx, groupID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errx.NotFound("项目组不存在")
		}
		return err
	}
	if err := s.requireGroupManageable(ctx, groupID, operator); err != nil {
		return err
	}
	if _, err := uuid.Parse(targetUserID); err != nil {
		return errx.NotFound("成员不存在")
	}
	return s.groups.RemoveMember(ctx, groupID, targetUserID)
}

func (s *ProjectGroupService) requireGroupManageable(ctx context.Context, groupID string, user middleware.CurrentUser) error {
	if user.IsAdmin() {
		return nil
	}
	if s.perms != nil {
		if ok, err := s.perms.HasPermission(ctx, user.ID, model.PermSettingsManage); err == nil && ok {
			return nil
		}
	}
	role, ok, err := s.groups.RoleInGroup(ctx, groupID, user.ID)
	if err != nil {
		return err
	}
	if ok && role == model.AppMemberRoleOwner {
		return nil
	}
	return errx.Forbidden("仅管理员或项目组负责人（owner）可执行此操作")
}
