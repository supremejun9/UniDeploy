package service

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// ApplicationMemberService 应用成员归属（R01 资源级隔离）：
// admin（内置角色）绕过归属检查；其余用户对应用的可见/可操作以成员记录为准。
// 归属查询直接查库（数据量小），不引入应用级缓存——
// permission_service 的 60s 缓存只覆盖权限点，成员变更须下一请求即生效
type ApplicationMemberService struct {
	members       *repository.ApplicationMemberRepository
	projectGroups *repository.ProjectGroupRepository
	apps          *repository.ApplicationRepository
	deploys       *repository.DeploymentRepository
	pipelines     *repository.PipelineRepository
	users         *repository.UserRepository
}

func NewApplicationMemberService(
	members *repository.ApplicationMemberRepository,
	apps *repository.ApplicationRepository,
	deploys *repository.DeploymentRepository,
	pipelines *repository.PipelineRepository,
	users *repository.UserRepository,
) *ApplicationMemberService {
	return &ApplicationMemberService{members: members, apps: apps, deploys: deploys, pipelines: pipelines, users: users}
}

// SetProjectGroupRepository 注入项目组仓储以启用「按组批量成员继承授权」。
func (s *ApplicationMemberService) SetProjectGroupRepository(r *repository.ProjectGroupRepository) {
	s.projectGroups = r
}

// EffectiveRole 计算用户在指定应用上的有效角色：取 max(应用直属角色, 所属项目组继承角色)。
// 无任何归属关系时返回空串 ""。
func (s *ApplicationMemberService) EffectiveRole(ctx context.Context, appID, userID string) (string, error) {
	if appID == "" || userID == "" {
		return "", nil
	}
	directRole, directOK, err := s.members.RoleOf(ctx, appID, userID)
	if err != nil {
		return "", err
	}
	if !directOK {
		directRole = ""
	}
	inheritedRole := ""
	if s.projectGroups != nil {
		groupRole, groupOK, gerr := s.projectGroups.RoleForApp(ctx, appID, userID)
		if gerr != nil {
			return "", gerr
		}
		if groupOK {
			inheritedRole = groupRole
		}
	}
	return model.MaxMemberRole(directRole, inheritedRole), nil
}

// HasAccess 判断用户是否具备应用访问权（admin 或存在直属/项目组继承成员角色）。
func (s *ApplicationMemberService) HasAccess(ctx context.Context, appID, userID string, isAdmin bool) (bool, error) {
	if isAdmin {
		return true, nil
	}
	role, err := s.EffectiveRole(ctx, appID, userID)
	if err != nil {
		return false, err
	}
	return role != "", nil
}

// IsOwner 判断用户是否为应用有效负责人（admin 或直属/项目组继承角色为 owner）。
func (s *ApplicationMemberService) IsOwner(ctx context.Context, appID, userID string, isAdmin bool) (bool, error) {
	if isAdmin {
		return true, nil
	}
	role, err := s.EffectiveRole(ctx, appID, userID)
	if err != nil {
		return false, err
	}
	return role == model.AppMemberRoleOwner, nil
}

// AccessibleAppIDs 返回用户可见的全部应用 ID 列表（合并应用直属成员与项目组继承成员）。
func (s *ApplicationMemberService) AccessibleAppIDs(ctx context.Context, userID string) ([]string, error) {
	idSet, err := s.VisibleApplicationIDs(ctx, userID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	return ids, nil
}

// VisibleApplicationIDs 用户可见应用 ID 集合（R31 SSE 连接建立时的可见性快照）：
// 合并应用直属成员与所属项目组继承成员，快照在连接生命周期内固定
func (s *ApplicationMemberService) VisibleApplicationIDs(ctx context.Context, userID string) (map[string]struct{}, error) {
	members, err := s.members.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]struct{}, len(members))
	for _, m := range members {
		ids[m.ApplicationID] = struct{}{}
	}
	if s.projectGroups != nil {
		groupAppIDs, err := s.projectGroups.ListAppIDsByUser(ctx, userID)
		if err != nil {
			return nil, err
		}
		for _, appID := range groupAppIDs {
			ids[appID] = struct{}{}
		}
	}
	return ids, nil
}

// RequireVisible 校验用户可见指定应用：
// 应用不存在与非成员统一 404，不泄露应用存在性
func (s *ApplicationMemberService) RequireVisible(ctx context.Context, applicationID string, userID string, isAdmin bool) error {
	// 非法 UUID（路径参数伪造）按不存在处理，避免 PG 类型错误穿透为 500
	if _, err := uuid.Parse(applicationID); err != nil {
		return errx.NotFound("应用不存在")
	}
	if _, err := s.apps.FindByID(ctx, applicationID); err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return errx.NotFound("应用不存在")
		}
		return err
	}
	if isAdmin {
		return nil
	}
	hasAccess, err := s.HasAccess(ctx, applicationID, userID, false)
	if err != nil {
		return err
	}
	if !hasAccess {
		return errx.NotFound("应用不存在")
	}
	return nil
}

// RequireManageable 校验用户可管理应用成员（owner 或 admin，含项目组继承的 owner）：
// 非成员与不存在统一 404；成员但非 owner 返回 403
func (s *ApplicationMemberService) RequireManageable(ctx context.Context, applicationID string, userID string, isAdmin bool) error {
	// 非法 UUID 同上：非 admin 分支直接查成员表也会触发 PG 类型错误
	if _, err := uuid.Parse(applicationID); err != nil {
		return errx.NotFound("应用不存在")
	}
	if isAdmin {
		if _, err := s.apps.FindByID(ctx, applicationID); err != nil {
			if errors.Is(err, model.ErrApplicationNotFound) {
				return errx.NotFound("应用不存在")
			}
			return err
		}
		return nil
	}
	role, err := s.EffectiveRole(ctx, applicationID, userID)
	if err != nil {
		return err
	}
	if role == "" {
		return errx.NotFound("应用不存在")
	}
	if role != model.AppMemberRoleOwner {
		return errx.Forbidden("仅应用 owner 可管理成员")
	}
	return nil
}

// requireHistoricalAppVisible 历史记录（部署记录 / 构建运行）的归属校验：
// 列表页保留已软删应用的历史记录用于审计排障，此处允许回看已软删应用的历史详情——
// admin 全通；非 admin 按直属或项目组继承角色判定，非成员统一返回 404 不泄露存在性。
// 写操作（Sync / Rollback / Retry）仍由各自 service 校验应用与流水线处于活跃态。
func (s *ApplicationMemberService) requireHistoricalAppVisible(ctx context.Context, applicationID string, userID string, isAdmin bool, notFoundMsg string) error {
	if isAdmin {
		return nil
	}
	if _, err := uuid.Parse(applicationID); err != nil {
		return errx.NotFound(notFoundMsg)
	}
	hasAccess, err := s.HasAccess(ctx, applicationID, userID, false)
	if err != nil {
		return err
	}
	if !hasAccess {
		return errx.NotFound(notFoundMsg)
	}
	return nil
}

// RequireDeploymentVisible 由部署记录定位应用后校验可见性（支持已软删应用的历史详情回看）
func (s *ApplicationMemberService) RequireDeploymentVisible(ctx context.Context, deploymentID string, userID string, isAdmin bool) error {
	if _, err := uuid.Parse(deploymentID); err != nil {
		return errx.NotFound("部署记录不存在")
	}
	record, err := s.deploys.FindByID(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return errx.NotFound("部署记录不存在")
		}
		return err
	}
	return s.requireHistoricalAppVisible(ctx, record.ApplicationID, userID, isAdmin, "部署记录不存在")
}

// RequirePipelineVisible 由流水线定位应用后校验可见性（pipelines:build/runs 按 pipeline ID 操作的入口）
func (s *ApplicationMemberService) RequirePipelineVisible(ctx context.Context, pipelineID string, userID string, isAdmin bool) error {
	if _, err := uuid.Parse(pipelineID); err != nil {
		return errx.NotFound("流水线不存在")
	}
	pipeline, err := s.pipelines.FindByID(ctx, pipelineID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineNotFound) {
			return errx.NotFound("流水线不存在")
		}
		return err
	}
	return s.RequireVisible(ctx, pipeline.ApplicationID, userID, isAdmin)
}

// RequirePipelineRunVisible 由构建记录定位流水线与应用后校验可见性（支持已软删应用/流水线的历史回看）
func (s *ApplicationMemberService) RequirePipelineRunVisible(ctx context.Context, runID string, userID string, isAdmin bool) error {
	if _, err := uuid.Parse(runID); err != nil {
		return errx.NotFound("流水线运行记录不存在")
	}
	run, err := s.pipelines.FindRunByID(ctx, runID)
	if err != nil {
		if errors.Is(err, model.ErrPipelineRunNotFound) {
			return errx.NotFound("流水线运行记录不存在")
		}
		return err
	}
	appID := ""
	if run.Pipeline != nil {
		appID = run.Pipeline.ApplicationID
	}
	return s.requireHistoricalAppVisible(ctx, appID, userID, isAdmin, "流水线运行记录不存在")
}

// List 返回应用成员列表（成员与 admin 可读）
func (s *ApplicationMemberService) List(ctx context.Context, applicationID string, userID string, isAdmin bool) ([]repository.ApplicationMemberView, error) {
	if err := s.RequireVisible(ctx, applicationID, userID, isAdmin); err != nil {
		return nil, err
	}
	return s.members.ListByApplication(ctx, applicationID)
}

// AddMember 添加成员（仅 owner 与 admin）；目标用户须存在
func (s *ApplicationMemberService) AddMember(ctx context.Context, applicationID string, operatorID string, isAdmin bool, targetUserID string, role string) (*repository.ApplicationMemberView, error) {
	if err := s.RequireManageable(ctx, applicationID, operatorID, isAdmin); err != nil {
		return nil, err
	}
	if !model.IsValidApplicationMemberRole(role) {
		return nil, errx.Validation("成员角色仅支持 owner / member")
	}
	if targetUserID == "" {
		return nil, errx.Validation("目标用户不能为空")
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
	if err := s.members.Add(ctx, applicationID, targetUserID, role); err != nil {
		return nil, err
	}
	members, err := s.members.ListByApplication(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].UserID == targetUserID {
			return &members[i], nil
		}
	}
	return &repository.ApplicationMemberView{UserID: targetUserID, Role: role}, nil
}

// RemoveMember 移除成员（仅 owner 与 admin）
func (s *ApplicationMemberService) RemoveMember(ctx context.Context, applicationID string, operatorID string, isAdmin bool, targetUserID string) error {
	if err := s.RequireManageable(ctx, applicationID, operatorID, isAdmin); err != nil {
		return err
	}
	if _, err := uuid.Parse(targetUserID); err != nil {
		return errx.NotFound("成员不存在")
	}
	return s.members.Remove(ctx, applicationID, targetUserID)
}
