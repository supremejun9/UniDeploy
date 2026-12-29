package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// ReleaseTrainService 多服务组合发版单服务：按 wave_order 分批编排多应用有序发布、推进与联动回滚。
type ReleaseTrainService struct {
	repo      *repository.ReleaseTrainRepository
	envs      *repository.EnvironmentRepository
	apps      *repository.ApplicationRepository
	deploys   *repository.DeploymentRepository
	deploySvc *DeploymentService
	members   *ApplicationMemberService
}

func NewReleaseTrainService(
	repo *repository.ReleaseTrainRepository,
	envs *repository.EnvironmentRepository,
	apps *repository.ApplicationRepository,
	deploys *repository.DeploymentRepository,
	deploySvc *DeploymentService,
) *ReleaseTrainService {
	return &ReleaseTrainService{
		repo:      repo,
		envs:      envs,
		apps:      apps,
		deploys:   deploys,
		deploySvc: deploySvc,
	}
}

// SetMemberService 注入应用成员归属服务（可选；未显式注入时优先复用 deploySvc.members，兜底直查 DB）。
func (s *ReleaseTrainService) SetMemberService(members *ApplicationMemberService) {
	s.members = members
}

func (s *ReleaseTrainService) db() *gorm.DB {
	if s.apps != nil {
		return s.apps.DB()
	}
	return nil
}

func (s *ReleaseTrainService) accessibleAppIDs(ctx context.Context, user middleware.CurrentUser) (map[string]struct{}, error) {
	if user.IsAdmin() {
		return nil, nil
	}
	uid := strings.TrimSpace(user.ID)
	if uid == "" {
		return map[string]struct{}{}, nil
	}
	memberSvc := s.members
	if memberSvc == nil && s.deploySvc != nil {
		memberSvc = s.deploySvc.members
	}
	if memberSvc != nil {
		return memberSvc.VisibleApplicationIDs(ctx, uid)
	}
	db := s.db()
	if db == nil {
		return map[string]struct{}{}, nil
	}
	var ids []string
	m := db.WithContext(ctx).Migrator()
	if m.HasTable(&model.ProjectGroup{}) && m.HasTable(&model.ProjectGroupMember{}) {
		if err := db.WithContext(ctx).Raw(`
SELECT DISTINCT a.id::text
FROM applications a
WHERE a.deleted_at IS NULL
  AND (
	EXISTS (SELECT 1 FROM application_members am WHERE am.application_id = a.id AND am.user_id = ? AND am.deleted_at IS NULL)
	OR (a.project_id IS NOT NULL AND EXISTS (
		SELECT 1 FROM project_group_members pgm
		JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL
		WHERE pgm.project_group_id = a.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL
	))
  )`, uid, uid).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
	} else {
		if err := db.WithContext(ctx).Raw(`
SELECT DISTINCT a.id::text
FROM applications a
JOIN application_members am ON am.application_id = a.id AND am.deleted_at IS NULL
WHERE a.deleted_at IS NULL AND am.user_id = ?`, uid).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id != "" {
			out[id] = struct{}{}
		}
	}
	return out, nil
}

func trainVisibleToAllowed(train *model.ReleaseTrain, allowed map[string]struct{}, user middleware.CurrentUser) bool {
	if user.IsAdmin() {
		return true
	}
	if train == nil {
		return false
	}
	if len(train.Items) == 0 {
		return strings.TrimSpace(user.Username) != "" && train.CreatedBy == user.Username
	}
	for _, it := range train.Items {
		if _, ok := allowed[it.ApplicationID]; !ok {
			return false
		}
	}
	return true
}

type CreateReleaseTrainItemInput struct {
	ApplicationID string `json:"application_id" binding:"required"`
	ImageTag      string `json:"image_tag" binding:"required"`
	WaveOrder     int    `json:"wave_order"`
}

type CreateReleaseTrainInput struct {
	Name          string                        `json:"name" binding:"required"`
	Description   string                        `json:"description"`
	EnvironmentID string                        `json:"environment_id" binding:"required"`
	AutoAdvance   bool                          `json:"auto_advance"`
	Items         []CreateReleaseTrainItemInput `json:"items" binding:"required,min=1"`
}

func (s *ReleaseTrainService) List(ctx context.Context, filter repository.ReleaseTrainListFilter) (*repository.ReleaseTrainListResult, error) {
	return s.ListForUser(ctx, filter, middleware.CurrentUser{Role: model.RoleAdmin})
}

func (s *ReleaseTrainService) ListForUser(ctx context.Context, filter repository.ReleaseTrainListFilter, user middleware.CurrentUser) (*repository.ReleaseTrainListResult, error) {
	if user.IsAdmin() {
		res, err := s.repo.List(ctx, filter)
		if err != nil {
			return nil, err
		}
		s.preloadMissingTrainDeployments(ctx, res.Items)
		for i := range res.Items {
			s.syncTrainItemStatusesMode(ctx, &res.Items[i], false)
		}
		return res, nil
	}

	allowed, err := s.accessibleAppIDs(ctx, user)
	if err != nil {
		return nil, err
	}
	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}

	db := s.db()
	if db == nil {
		res, err := s.repo.List(ctx, filter)
		if err != nil {
			return nil, err
		}
		s.preloadMissingTrainDeployments(ctx, res.Items)
		visible := make([]model.ReleaseTrain, 0, len(res.Items))
		for i := range res.Items {
			if trainVisibleToAllowed(&res.Items[i], allowed, user) {
				s.syncTrainItemStatusesMode(ctx, &res.Items[i], false)
				visible = append(visible, res.Items[i])
			}
		}
		return &repository.ReleaseTrainListResult{
			Items:    visible,
			Total:    int64(len(visible)),
			Page:     page,
			PageSize: pageSize,
		}, nil
	}

	q := db.WithContext(ctx).Model(&model.ReleaseTrain{})
	if filter.EnvironmentID != "" {
		q = q.Where("environment_id = ?", filter.EnvironmentID)
	}
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if len(allowed) == 0 {
		q = q.Where("NOT EXISTS (SELECT 1 FROM release_train_items rti WHERE rti.train_id = release_trains.id) AND created_by = ?", user.Username)
	} else {
		allowedIDs := make([]string, 0, len(allowed))
		for id := range allowed {
			allowedIDs = append(allowedIDs, id)
		}
		q = q.Where(
			"NOT EXISTS (SELECT 1 FROM release_train_items rti WHERE rti.train_id = release_trains.id AND rti.application_id NOT IN ?) "+
				"AND (EXISTS (SELECT 1 FROM release_train_items rti WHERE rti.train_id = release_trains.id) OR created_by = ?)",
			allowedIDs, user.Username,
		)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, err
	}

	var items []model.ReleaseTrain
	if err := q.
		Preload("Environment").
		Preload("Items", func(db *gorm.DB) *gorm.DB {
			return db.Order("wave_order ASC, created_at ASC")
		}).
		Preload("Items.Application").
		Preload("Items.Deployment").
		Order("created_at DESC").
		Limit(pageSize).
		Offset((page - 1) * pageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.ReleaseTrain{}
	}
	s.preloadMissingTrainDeployments(ctx, items)
	for i := range items {
		s.syncTrainItemStatusesMode(ctx, &items[i], false)
	}
	return &repository.ReleaseTrainListResult{
		Items:    items,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	}, nil
}

func (s *ReleaseTrainService) Create(ctx context.Context, in CreateReleaseTrainInput, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errx.Validation("发版单名称不能为空")
	}
	envID := strings.TrimSpace(in.EnvironmentID)
	if envID == "" {
		return nil, errx.Validation("目标环境不能为空")
	}
	if len(in.Items) == 0 {
		return nil, errx.Validation("组合发版单至少需要包含 1 个应用")
	}
	env, err := s.envs.FindByID(ctx, envID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if !env.IsActive {
		return nil, errx.Validation("目标环境已停用: " + env.Name)
	}
	if env.IsHost() {
		return nil, errx.Validation("Docker 主机环境暂不支持多服务组合发版单")
	}

	var allowed map[string]struct{}
	if !user.IsAdmin() {
		allowed, err = s.accessibleAppIDs(ctx, user)
		if err != nil {
			return nil, err
		}
	}

	seenApps := make(map[string]struct{}, len(in.Items))
	appIDs := make([]string, 0, len(in.Items))
	items := make([]model.ReleaseTrainItem, 0, len(in.Items))
	for _, raw := range in.Items {
		appID := strings.TrimSpace(raw.ApplicationID)
		imageTag := strings.TrimSpace(raw.ImageTag)
		if appID == "" || imageTag == "" {
			return nil, errx.Validation("每个发布项都必须指定 application_id 与 image_tag")
		}
		if _, dup := seenApps[appID]; dup {
			return nil, errx.Validation("同一发版单不允许重复添加相同应用")
		}
		seenApps[appID] = struct{}{}
		appIDs = append(appIDs, appID)
		wave := raw.WaveOrder
		if wave <= 0 {
			wave = 1
		}
		items = append(items, model.ReleaseTrainItem{
			ApplicationID: appID,
			ImageTag:      imageTag,
			WaveOrder:     wave,
			Status:        model.ReleaseTrainItemStatusPending,
		})
	}

	existingApps, err := s.findExistingAppIDs(ctx, appIDs)
	if err != nil {
		return nil, err
	}
	for _, appID := range appIDs {
		if _, ok := existingApps[appID]; !ok {
			return nil, errx.NotFound("应用不存在: " + appID)
		}
		if !user.IsAdmin() {
			if _, ok := allowed[appID]; !ok {
				return nil, errx.Forbidden("您无权将应用纳入组合发版单: " + appID)
			}
		}
	}

	train := &model.ReleaseTrain{
		Name:          name,
		Description:   strings.TrimSpace(in.Description),
		EnvironmentID: env.ID,
		Status:        model.ReleaseTrainStatusDraft,
		CurrentWave:   0,
		AutoAdvance:   in.AutoAdvance,
		CreatedBy:     user.Username,
		Items:         items,
	}
	if err := s.repo.CreateWithItems(ctx, train); err != nil {
		return nil, err
	}
	return s.GetForUser(ctx, train.ID, user)
}

func (s *ReleaseTrainService) Get(ctx context.Context, id string) (*model.ReleaseTrain, error) {
	return s.GetForUser(ctx, id, middleware.CurrentUser{Role: model.RoleAdmin})
}

func (s *ReleaseTrainService) GetForUser(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if train == nil {
		return nil, errx.NotFound("组合发版单不存在")
	}
	if !user.IsAdmin() {
		allowed, err := s.accessibleAppIDs(ctx, user)
		if err != nil {
			return nil, err
		}
		if !trainVisibleToAllowed(train, allowed, user) {
			return nil, errx.NotFound("组合发版单不存在")
		}
	}
	s.syncTrainItemStatuses(ctx, train)
	return train, nil
}

func (s *ReleaseTrainService) Delete(ctx context.Context, id string) error {
	return s.DeleteForUser(ctx, id, middleware.CurrentUser{Role: model.RoleAdmin})
}

func (s *ReleaseTrainService) DeleteForUser(ctx context.Context, id string, user middleware.CurrentUser) error {
	train, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if train == nil {
		return errx.NotFound("组合发版单不存在")
	}
	if !user.IsAdmin() && (strings.TrimSpace(user.Username) == "" || train.CreatedBy != user.Username) {
		return errx.Forbidden("仅发版单创建人或管理员可删除该组合发版单")
	}
	if train.Status == model.ReleaseTrainStatusRunning {
		return errx.Conflict("运行中的组合发版单不可删除，请等待完成或执行回滚后再删除")
	}
	return s.repo.Delete(ctx, train.ID)
}

// Pause 暂停运行中的组合发版单（running -> paused），阻断后续批次推进（含 auto_advance）。
func (s *ReleaseTrainService) Pause(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.GetForUser(ctx, id, user)
	if err != nil {
		return nil, err
	}
	if train.Status != model.ReleaseTrainStatusRunning {
		return nil, errx.Conflict("仅运行中的组合发版单可暂停（当前状态: " + train.Status + "）")
	}
	now := time.Now().UTC()
	if db := s.db(); db != nil {
		res := db.WithContext(ctx).
			Model(&model.ReleaseTrain{}).
			Where("id = ? AND status = ?", train.ID, model.ReleaseTrainStatusRunning).
			Updates(map[string]any{
				"status":     model.ReleaseTrainStatusPaused,
				"updated_at": now,
			})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			return nil, errx.Conflict("组合发版单状态已变更，请刷新后重试")
		}
	} else {
		train.Status = model.ReleaseTrainStatusPaused
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	return s.GetForUser(ctx, train.ID, user)
}

func (s *ReleaseTrainService) Start(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.GetForUser(ctx, id, user)
	if err != nil {
		return nil, err
	}
	if train.Status != model.ReleaseTrainStatusDraft && train.Status != model.ReleaseTrainStatusPaused {
		return nil, errx.Conflict("仅草稿或暂停状态的组合发版单可启动（当前状态: " + train.Status + "）")
	}
	waves := distinctWaves(train.Items)
	if len(waves) == 0 {
		return nil, errx.Validation("组合发版单不包含任何发布项")
	}
	expectedStatus := train.Status
	targetWave := waves[0]
	if expectedStatus == model.ReleaseTrainStatusPaused && train.CurrentWave > 0 {
		// 从暂停态恢复时保留既有批次进度，不得退回第 1 批次重复发布
		targetWave = train.CurrentWave
	}
	now := time.Now().UTC()
	startedAt := train.StartedAt
	if startedAt == nil {
		startedAt = &now
	}

	if db := s.db(); db != nil {
		res := db.WithContext(ctx).
			Model(&model.ReleaseTrain{}).
			Where("id = ? AND status = ?", train.ID, expectedStatus).
			Updates(map[string]any{
				"status":       model.ReleaseTrainStatusRunning,
				"current_wave": targetWave,
				"started_at":   startedAt,
				"finished_at":  nil,
				"updated_at":   now,
			})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			return nil, errx.Conflict("组合发版单状态已变更，请刷新后重试")
		}
	} else {
		train.Status = model.ReleaseTrainStatusRunning
		train.CurrentWave = targetWave
		train.StartedAt = startedAt
		train.FinishedAt = nil
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	train.Status = model.ReleaseTrainStatusRunning
	train.CurrentWave = targetWave
	train.StartedAt = startedAt
	train.FinishedAt = nil

	anyFailed := s.launchWave(ctx, train, targetWave, user)
	if anyFailed {
		fin := time.Now().UTC()
		train.Status = model.ReleaseTrainStatusFailed
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	return s.GetForUser(ctx, train.ID, user)
}

func (s *ReleaseTrainService) Advance(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.GetForUser(ctx, id, user)
	if err != nil {
		return nil, err
	}
	if train.Status != model.ReleaseTrainStatusRunning {
		return nil, errx.Conflict("仅运行中的组合发版单可推进批次（当前状态: " + train.Status + "）")
	}
	currentWave := train.CurrentWave

	// 检查当前批次全部应用状态
	for i := range train.Items {
		item := &train.Items[i]
		if item.WaveOrder != currentWave {
			continue
		}
		if item.Status == model.ReleaseTrainItemStatusFailed {
			fin := time.Now().UTC()
			train.Status = model.ReleaseTrainStatusFailed
			train.FinishedAt = &fin
			_ = s.repo.Update(ctx, train)
			return nil, errx.Conflict(fmt.Sprintf("第 %d 批次存在失败应用（%s），发版单已标记失败，请排查或执行联动回滚", currentWave, item.ErrorMessage))
		}
		if item.Status == model.ReleaseTrainItemStatusDeploying || item.Status == model.ReleaseTrainItemStatusPending {
			return nil, errx.Conflict(fmt.Sprintf("第 %d 批次尚有应用正在发布中，请等待本批次全部成功后再推进下一批次", currentWave))
		}
	}

	// 查找下一批次
	waves := distinctWaves(train.Items)
	nextWave := 0
	for _, w := range waves {
		if w > currentWave {
			nextWave = w
			break
		}
	}
	now := time.Now().UTC()
	if nextWave == 0 {
		if db := s.db(); db != nil {
			res := db.WithContext(ctx).
				Model(&model.ReleaseTrain{}).
				Where("id = ? AND status = ? AND current_wave = ?", train.ID, model.ReleaseTrainStatusRunning, currentWave).
				Updates(map[string]any{
					"status":      model.ReleaseTrainStatusSuccess,
					"finished_at": &now,
					"updated_at":  now,
				})
			if res.Error != nil {
				return nil, res.Error
			}
			if res.RowsAffected == 0 {
				return nil, errx.Conflict("组合发版单批次状态已被并发推进，请刷新后重试")
			}
		} else {
			train.Status = model.ReleaseTrainStatusSuccess
			train.FinishedAt = &now
			if err := s.repo.Update(ctx, train); err != nil {
				return nil, err
			}
		}
		return s.GetForUser(ctx, train.ID, user)
	}

	if db := s.db(); db != nil {
		res := db.WithContext(ctx).
			Model(&model.ReleaseTrain{}).
			Where("id = ? AND status = ? AND current_wave = ?", train.ID, model.ReleaseTrainStatusRunning, currentWave).
			Updates(map[string]any{
				"current_wave": nextWave,
				"updated_at":   now,
			})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			return nil, errx.Conflict("组合发版单批次状态已被并发推进，请刷新后重试")
		}
	} else {
		train.CurrentWave = nextWave
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	train.CurrentWave = nextWave

	anyFailed := s.launchWave(ctx, train, nextWave, user)
	if anyFailed {
		fin := time.Now().UTC()
		train.Status = model.ReleaseTrainStatusFailed
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	return s.GetForUser(ctx, train.ID, user)
}

func (s *ReleaseTrainService) Rollback(ctx context.Context, id, reason string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.GetForUser(ctx, id, user)
	if err != nil {
		return nil, err
	}
	if train.Status == model.ReleaseTrainStatusDraft {
		return nil, errx.Conflict("草稿状态的发版单尚未启动发布，无需回滚")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "组合发版单联动回滚: " + train.Name
	}

	// 按 wave_order 逆序对已启动的发布项处理：
	//   - 若当前关联部署仍处于在途状态（pending_approval / approved / pending / running），先取消/撤回释放并发锁，避免 409；
	//   - 若在途部署尚未进入集群执行阶段（pending_approval / approved）或无历史成功基线，取消后直接标记回滚/跳过，无需二次回滚；
	//   - 对已进入执行或已完成且存在 previous_deployment_id 基线的发布项执行联动回滚。
	s.preloadMissingTrainDeployments(ctx, []model.ReleaseTrain{*train})
	ordered := make([]*model.ReleaseTrainItem, 0, len(train.Items))
	for i := range train.Items {
		ordered = append(ordered, &train.Items[i])
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].WaveOrder > ordered[j].WaveOrder
	})

	attempted := 0
	var failedMsgs []string
	for _, item := range ordered {
		if item.DeploymentID == nil || strings.TrimSpace(*item.DeploymentID) == "" {
			if item.Status == model.ReleaseTrainItemStatusPending {
				item.Status = model.ReleaseTrainItemStatusSkipped
				_ = s.repo.UpdateItem(ctx, item)
			}
			continue
		}

		curDep := item.Deployment
		if s.deploys != nil {
			if latest, derr := s.deploys.FindByID(ctx, *item.DeploymentID); derr == nil && latest != nil {
				curDep = latest
				item.Deployment = latest
			}
		}

		wasPreDeployActive := false
		if curDep != nil && isActiveTrainDeploymentStatus(curDep.Status) {
			wasPreDeployActive = curDep.Status == model.DeploymentStatusPendingApproval ||
				curDep.Status == model.DeploymentStatusApproved
			if s.deploySvc != nil {
				if cerr := s.cancelActiveTrainDeployment(ctx, curDep.ID, user); cerr != nil {
					item.Status = model.ReleaseTrainItemStatusFailed
					item.ErrorMessage = "联动回滚前取消在途部署失败: " + cerr.Error()
					label := item.ApplicationID
					if item.Application != nil && strings.TrimSpace(item.Application.Name) != "" {
						label = item.Application.Name
					}
					attempted++
					failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", label, cerr))
					_ = s.repo.UpdateItem(ctx, item)
					continue
				}
			}
		}

		if wasPreDeployActive {
			// 待审批/已批准尚未领取的部署从未修改集群，撤回后即保持在原基线状态
			if item.PreviousDeploymentID != nil && strings.TrimSpace(*item.PreviousDeploymentID) != "" {
				item.Status = model.ReleaseTrainItemStatusRolledBack
			} else {
				item.Status = model.ReleaseTrainItemStatusSkipped
			}
			item.ErrorMessage = ""
			_ = s.repo.UpdateItem(ctx, item)
			continue
		}

		if item.PreviousDeploymentID == nil || strings.TrimSpace(*item.PreviousDeploymentID) == "" {
			if item.Status == model.ReleaseTrainItemStatusPending || item.Status == model.ReleaseTrainItemStatusDeploying {
				item.Status = model.ReleaseTrainItemStatusSkipped
				item.ErrorMessage = ""
				_ = s.repo.UpdateItem(ctx, item)
			}
			continue
		}

		attempted++
		var rerr error
		if s.deploySvc == nil {
			rerr = errors.New("部署服务未装配")
		} else {
			_, rerr = s.deploySvc.RollbackDeployment(ctx, *item.PreviousDeploymentID, RollbackInput{
				Reason: reason,
				Mode:   RollbackModeImageOnly,
			}, user)
		}
		if rerr != nil {
			item.Status = model.ReleaseTrainItemStatusFailed
			item.ErrorMessage = "联动回滚失败: " + rerr.Error()
			label := item.ApplicationID
			if item.Application != nil && strings.TrimSpace(item.Application.Name) != "" {
				label = item.Application.Name
			}
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", label, rerr))
		} else {
			item.Status = model.ReleaseTrainItemStatusRolledBack
			item.ErrorMessage = ""
		}
		_ = s.repo.UpdateItem(ctx, item)
	}

	fin := time.Now().UTC()
	if len(failedMsgs) > 0 {
		train.Status = model.ReleaseTrainStatusFailed
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
		updated, _ := s.repo.FindByID(ctx, train.ID)
		return updated, errx.Internal(fmt.Sprintf("组合发版单部分应用联动回滚失败（%d/%d）: %s", len(failedMsgs), attempted, strings.Join(failedMsgs, "; ")))
	}

	train.Status = model.ReleaseTrainStatusRolledBack
	train.FinishedAt = &fin
	if err := s.repo.Update(ctx, train); err != nil {
		return nil, err
	}
	return s.GetForUser(ctx, train.ID, user)
}

func (s *ReleaseTrainService) launchWave(ctx context.Context, train *model.ReleaseTrain, wave int, user middleware.CurrentUser) bool {
	anyFailed := false
	for i := range train.Items {
		item := &train.Items[i]
		if item.WaveOrder != wave {
			continue
		}
		// 恢复暂停态时跳过已成功或仍在发布中的项，避免重复触发部署
		if item.DeploymentID != nil && strings.TrimSpace(*item.DeploymentID) != "" &&
			(item.Status == model.ReleaseTrainItemStatusSuccess || item.Status == model.ReleaseTrainItemStatusDeploying) {
			continue
		}
		if s.deploys != nil {
			if prev, err := s.deploys.FindLatestSuccessByAppAndEnv(ctx, item.ApplicationID, train.EnvironmentID); err == nil && prev != nil {
				prevID := prev.ID
				item.PreviousDeploymentID = &prevID
			}
		}
		rec, err := s.deploySvc.CreateDeployment(ctx, CreateDeploymentInput{
			ApplicationID: item.ApplicationID,
			EnvironmentID: train.EnvironmentID,
			ImageTag:      item.ImageTag,
			Description:   fmt.Sprintf("组合发版单 %s (Wave %d)", train.Name, wave),
		}, user)
		if err != nil {
			item.Status = model.ReleaseTrainItemStatusFailed
			item.ErrorMessage = err.Error()
			anyFailed = true
		} else {
			depID := rec.ID
			item.DeploymentID = &depID
			item.Status = mapDeploymentStatusToTrainItemStatus(rec.Status)
			item.ErrorMessage = ""
		}
		_ = s.repo.UpdateItem(ctx, item)
	}
	return anyFailed
}

func (s *ReleaseTrainService) syncTrainItemStatuses(ctx context.Context, train *model.ReleaseTrain) {
	s.syncTrainItemStatusesMode(ctx, train, true)
}

func (s *ReleaseTrainService) syncTrainItemStatusesMode(ctx context.Context, train *model.ReleaseTrain, persist bool) {
	if train == nil {
		return
	}
	if s.deploys != nil {
		s.preloadMissingTrainDeployments(ctx, []model.ReleaseTrain{*train})
	}
	for i := range train.Items {
		item := &train.Items[i]
		if item.DeploymentID == nil || strings.TrimSpace(*item.DeploymentID) == "" {
			continue
		}
		dep := item.Deployment
		if dep == nil && s.deploys != nil {
			if loaded, err := s.deploys.FindByID(ctx, *item.DeploymentID); err == nil {
				dep = loaded
				item.Deployment = loaded
			}
		}
		if dep == nil {
			continue
		}
		// 已经显式标记 rolled_back/skipped 或因联动回滚失败标记为 failed 的项不被原正向部署记录状态覆盖
		if item.Status == model.ReleaseTrainItemStatusRolledBack ||
			item.Status == model.ReleaseTrainItemStatusSkipped ||
			(item.Status == model.ReleaseTrainItemStatusFailed && strings.HasPrefix(item.ErrorMessage, "联动回滚")) {
			continue
		}
		mapped := mapDeploymentStatusToTrainItemStatus(dep.Status)
		errMsg := item.ErrorMessage
		if mapped == model.ReleaseTrainItemStatusFailed && strings.TrimSpace(dep.ErrorMessage) != "" {
			errMsg = dep.ErrorMessage
		}
		if mapped != item.Status || errMsg != item.ErrorMessage {
			item.Status = mapped
			item.ErrorMessage = errMsg
			if persist {
				_ = s.repo.UpdateItem(ctx, item)
			}
		}
	}
}

func (s *ReleaseTrainService) preloadMissingTrainDeployments(ctx context.Context, trains []model.ReleaseTrain) {
	if s.deploys == nil || len(trains) == 0 {
		return
	}
	seen := make(map[string]struct{})
	var missing []string
	for ti := range trains {
		for ii := range trains[ti].Items {
			it := &trains[ti].Items[ii]
			if it.Deployment != nil || it.DeploymentID == nil {
				continue
			}
			depID := strings.TrimSpace(*it.DeploymentID)
			if depID == "" {
				continue
			}
			if _, ok := seen[depID]; !ok {
				seen[depID] = struct{}{}
				missing = append(missing, depID)
			}
		}
	}
	if len(missing) == 0 {
		return
	}
	loaded, err := s.deploys.FindByIDs(ctx, missing)
	if err != nil || len(loaded) == 0 {
		return
	}
	for ti := range trains {
		for ii := range trains[ti].Items {
			it := &trains[ti].Items[ii]
			if it.Deployment == nil && it.DeploymentID != nil {
				if rec, ok := loaded[strings.TrimSpace(*it.DeploymentID)]; ok {
					it.Deployment = rec
				}
			}
		}
	}
}

func (s *ReleaseTrainService) findExistingAppIDs(ctx context.Context, ids []string) (map[string]struct{}, error) {
	out := make(map[string]struct{}, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if db := s.db(); db != nil {
		var found []string
		if err := db.WithContext(ctx).
			Model(&model.Application{}).
			Where("id IN ?", ids).
			Pluck("id", &found).Error; err != nil {
			return nil, err
		}
		for _, id := range found {
			out[id] = struct{}{}
		}
		return out, nil
	}
	for _, id := range ids {
		if _, err := s.apps.FindByID(ctx, id); err != nil {
			if errors.Is(err, model.ErrApplicationNotFound) {
				continue
			}
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, nil
}

func isActiveTrainDeploymentStatus(status string) bool {
	switch status {
	case model.DeploymentStatusPendingApproval,
		model.DeploymentStatusApproved,
		model.DeploymentStatusPending,
		model.DeploymentStatusRunning:
		return true
	default:
		return false
	}
}

func (s *ReleaseTrainService) cancelActiveTrainDeployment(ctx context.Context, deploymentID string, user middleware.CurrentUser) error {
	if s.deploySvc == nil {
		return nil
	}
	_, err := s.deploySvc.CancelDeployment(ctx, deploymentID, user)
	if err == nil {
		return nil
	}
	var appErr *errx.AppError
	if errors.As(err, &appErr) {
		// 并发刚落终态视为已释放互斥锁
		if appErr.HTTPStatus == 409 && strings.Contains(appErr.Message, "终态") {
			return nil
		}
		// 联动回滚已校验发版单可见性与回滚权限，若单个 approved 子单因非本人审批被拒，以系统管理员身份释放锁
		if appErr.HTTPStatus == 403 {
			sysUser := middleware.CurrentUser{
				ID:       user.ID,
				Username: user.Username,
				Role:     model.RoleAdmin,
				Roles:    []string{model.RoleAdmin},
			}
			if sysUser.Username == "" {
				sysUser.Username = "system:release-train"
			}
			if _, serr := s.deploySvc.CancelDeployment(ctx, deploymentID, sysUser); serr == nil {
				return nil
			} else if errors.As(serr, &appErr) && appErr.HTTPStatus == 409 && strings.Contains(appErr.Message, "终态") {
				return nil
			} else {
				return serr
			}
		}
	}
	return err
}

// ReconcileRunningTrains leader 后台轻量周期对账（默认 15s）：
//   1. 同步所有 running 组合发版单子项状态（消除仅靠 GET 触发状态更新的滞后）；
//   2. 若当前波次任一子项变为 failed（含部署失败与审批驳回），自动将发版单切换为 paused 止损；
//   3. 若开启 AutoAdvance 且当前波次全部子项已 success，自动推进下一波次（末波次自动标记发版单 success）。
func (s *ReleaseTrainService) ReconcileRunningTrains(ctx context.Context) error {
	if s == nil || s.repo == nil {
		return nil
	}
	trains, err := s.repo.ListByStatus(ctx, model.ReleaseTrainStatusRunning)
	if err != nil || len(trains) == 0 {
		return err
	}
	// 最新部署状态统一回查一次（Preload 在部分延迟场景可能陈旧，FindByIDs 单次批量取最新）
	if s.deploys != nil {
		depIDSet := make(map[string]struct{})
		var depIDs []string
		for ti := range trains {
			for ii := range trains[ti].Items {
				if idPtr := trains[ti].Items[ii].DeploymentID; idPtr != nil && strings.TrimSpace(*idPtr) != "" {
					id := strings.TrimSpace(*idPtr)
					if _, ok := depIDSet[id]; !ok {
						depIDSet[id] = struct{}{}
						depIDs = append(depIDs, id)
					}
				}
			}
		}
		if len(depIDs) > 0 {
			if freshMap, ferr := s.deploys.FindByIDs(ctx, depIDs); ferr == nil && len(freshMap) > 0 {
				for ti := range trains {
					for ii := range trains[ti].Items {
						if idPtr := trains[ti].Items[ii].DeploymentID; idPtr != nil {
							if rec, ok := freshMap[strings.TrimSpace(*idPtr)]; ok {
								trains[ti].Items[ii].Deployment = rec
							}
						}
					}
				}
			}
		}
	}

	for i := range trains {
		train := &trains[i]
		s.syncTrainItemStatusesMode(ctx, train, true)

		currentWave := train.CurrentWave
		if currentWave <= 0 {
			continue
		}

		hasFailed := false
		hasInFlight := false
		waveItemCount := 0
		for j := range train.Items {
			it := &train.Items[j]
			if it.WaveOrder != currentWave {
				continue
			}
			waveItemCount++
			switch it.Status {
			case model.ReleaseTrainItemStatusFailed:
				hasFailed = true
			case model.ReleaseTrainItemStatusPending, model.ReleaseTrainItemStatusDeploying:
				hasInFlight = true
			}
		}

		now := time.Now().UTC()
		if hasFailed {
			s.casUpdateRunningTrain(ctx, train, currentWave, map[string]any{
				"status":     model.ReleaseTrainStatusPaused,
				"updated_at": now,
			}, func(t *model.ReleaseTrain) {
				t.Status = model.ReleaseTrainStatusPaused
			})
			continue
		}

		if hasInFlight || waveItemCount == 0 || !train.AutoAdvance {
			continue
		}

		// 当前波次全部完成且开启 AutoAdvance：查找下一波次或完结发版单
		waves := distinctWaves(train.Items)
		nextWave := 0
		for _, w := range waves {
			if w > currentWave {
				nextWave = w
				break
			}
		}

		if nextWave == 0 {
			s.casUpdateRunningTrain(ctx, train, currentWave, map[string]any{
				"status":      model.ReleaseTrainStatusSuccess,
				"finished_at": &now,
				"updated_at":  now,
			}, func(t *model.ReleaseTrain) {
				t.Status = model.ReleaseTrainStatusSuccess
				t.FinishedAt = &now
			})
			continue
		}

		claimed := s.casUpdateRunningTrain(ctx, train, currentWave, map[string]any{
			"current_wave": nextWave,
			"updated_at":   now,
		}, func(t *model.ReleaseTrain) {
			t.CurrentWave = nextWave
		})
		if !claimed {
			continue
		}
		train.CurrentWave = nextWave
		opUser := s.resolveAutoAdvanceOperator(ctx, train.CreatedBy)
		if anyFailed := s.launchWave(ctx, train, nextWave, opUser); anyFailed {
			pauseAt := time.Now().UTC()
			s.casUpdateRunningTrain(ctx, train, nextWave, map[string]any{
				"status":     model.ReleaseTrainStatusPaused,
				"updated_at": pauseAt,
			}, func(t *model.ReleaseTrain) {
				t.Status = model.ReleaseTrainStatusPaused
			})
		}
	}
	return nil
}

func (s *ReleaseTrainService) casUpdateRunningTrain(
	ctx context.Context,
	train *model.ReleaseTrain,
	expectedWave int,
	updates map[string]any,
	fallbackMutate func(*model.ReleaseTrain),
) bool {
	if db := s.db(); db != nil {
		res := db.WithContext(ctx).
			Model(&model.ReleaseTrain{}).
			Where("id = ? AND status = ? AND current_wave = ?", train.ID, model.ReleaseTrainStatusRunning, expectedWave).
			Updates(updates)
		return res.Error == nil && res.RowsAffected > 0
	}
	fallbackMutate(train)
	return s.repo.Update(ctx, train) == nil
}

func (s *ReleaseTrainService) resolveAutoAdvanceOperator(ctx context.Context, createdBy string) middleware.CurrentUser {
	username := strings.TrimSpace(createdBy)
	if username == "" {
		username = "system:release-train"
	}
	if db := s.db(); db != nil && strings.TrimSpace(createdBy) != "" {
		var u model.User
		if err := db.WithContext(ctx).Where("username = ?", username).First(&u).Error; err == nil && u.ID != "" {
			return middleware.CurrentUser{
				ID:       u.ID,
				Username: u.Username,
				Role:     model.RoleAdmin,
				Roles:    []string{model.RoleAdmin},
			}
		}
	}
	return middleware.CurrentUser{
		Username: username,
		Role:     model.RoleAdmin,
		Roles:    []string{model.RoleAdmin},
	}
}

func mapDeploymentStatusToTrainItemStatus(depStatus string) string {
	switch depStatus {
	case model.DeploymentStatusSuccess:
		return model.ReleaseTrainItemStatusSuccess
	case model.DeploymentStatusFailed, model.DeploymentStatusRejected:
		return model.ReleaseTrainItemStatusFailed
	case model.DeploymentStatusRollback:
		return model.ReleaseTrainItemStatusRolledBack
	default:
		return model.ReleaseTrainItemStatusDeploying
	}
}

func distinctWaves(items []model.ReleaseTrainItem) []int {
	seen := make(map[int]struct{}, len(items))
	waves := make([]int, 0, len(items))
	for _, it := range items {
		w := it.WaveOrder
		if w <= 0 {
			w = 1
		}
		if _, ok := seen[w]; !ok {
			seen[w] = struct{}{}
			waves = append(waves, w)
		}
	}
	sort.Ints(waves)
	return waves
}
