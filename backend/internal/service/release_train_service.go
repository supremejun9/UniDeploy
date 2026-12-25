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
)

// ReleaseTrainService 多服务组合发版单服务：按 wave_order 分批编排多应用有序发布、推进与联动回滚。
type ReleaseTrainService struct {
	repo      *repository.ReleaseTrainRepository
	envs      *repository.EnvironmentRepository
	apps      *repository.ApplicationRepository
	deploys   *repository.DeploymentRepository
	deploySvc *DeploymentService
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

type CreateReleaseTrainItemInput struct {
	ApplicationID string `json:"application_id" binding:"required"`
	ImageTag      string `json:"image_tag" binding:"required"`
	WaveOrder     int    `json:"wave_order"`
}

type CreateReleaseTrainInput struct {
	Name          string                        `json:"name" binding:"required"`
	Description   string                        `json:"description"`
	EnvironmentID string                        `json:"environment_id" binding:"required"`
	Items         []CreateReleaseTrainItemInput `json:"items" binding:"required,min=1"`
}

func (s *ReleaseTrainService) List(ctx context.Context, filter repository.ReleaseTrainListFilter) (*repository.ReleaseTrainListResult, error) {
	res, err := s.repo.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	for i := range res.Items {
		s.syncTrainItemStatuses(ctx, &res.Items[i])
	}
	return res, nil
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

	seenApps := make(map[string]struct{}, len(in.Items))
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
		if _, err := s.apps.FindByID(ctx, appID); err != nil {
			if errors.Is(err, model.ErrApplicationNotFound) {
				return nil, errx.NotFound("应用不存在: " + appID)
			}
			return nil, err
		}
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

	train := &model.ReleaseTrain{
		Name:          name,
		Description:   strings.TrimSpace(in.Description),
		EnvironmentID: env.ID,
		Status:        model.ReleaseTrainStatusDraft,
		CurrentWave:   0,
		CreatedBy:     user.Username,
		Items:         items,
	}
	if err := s.repo.CreateWithItems(ctx, train); err != nil {
		return nil, err
	}
	return s.Get(ctx, train.ID)
}

func (s *ReleaseTrainService) Get(ctx context.Context, id string) (*model.ReleaseTrain, error) {
	train, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if train == nil {
		return nil, errx.NotFound("组合发版单不存在")
	}
	s.syncTrainItemStatuses(ctx, train)
	return train, nil
}

func (s *ReleaseTrainService) Delete(ctx context.Context, id string) error {
	train, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if train == nil {
		return errx.NotFound("组合发版单不存在")
	}
	if train.Status == model.ReleaseTrainStatusRunning {
		return errx.Conflict("运行中的组合发版单不可删除，请等待完成或执行回滚后再删除")
	}
	return s.repo.Delete(ctx, train.ID)
}

func (s *ReleaseTrainService) Start(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.Get(ctx, id)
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
	firstWave := waves[0]
	now := time.Now().UTC()
	train.Status = model.ReleaseTrainStatusRunning
	train.CurrentWave = firstWave
	train.StartedAt = &now
	train.FinishedAt = nil
	if err := s.repo.Update(ctx, train); err != nil {
		return nil, err
	}

	anyFailed := s.launchWave(ctx, train, firstWave, user)
	if anyFailed {
		fin := time.Now().UTC()
		train.Status = model.ReleaseTrainStatusFailed
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, train.ID)
}

func (s *ReleaseTrainService) Advance(ctx context.Context, id string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if train.Status != model.ReleaseTrainStatusRunning {
		return nil, errx.Conflict("仅运行中的组合发版单可推进批次（当前状态: " + train.Status + "）")
	}

	// 检查当前批次全部应用状态
	for i := range train.Items {
		item := &train.Items[i]
		if item.WaveOrder != train.CurrentWave {
			continue
		}
		if item.Status == model.ReleaseTrainItemStatusFailed {
			fin := time.Now().UTC()
			train.Status = model.ReleaseTrainStatusFailed
			train.FinishedAt = &fin
			_ = s.repo.Update(ctx, train)
			return nil, errx.Conflict(fmt.Sprintf("第 %d 批次存在失败应用（%s），发版单已标记失败，请排查或执行联动回滚", train.CurrentWave, item.ErrorMessage))
		}
		if item.Status == model.ReleaseTrainItemStatusDeploying || item.Status == model.ReleaseTrainItemStatusPending {
			return nil, errx.Conflict(fmt.Sprintf("第 %d 批次尚有应用正在发布中，请等待本批次全部成功后再推进下一批次", train.CurrentWave))
		}
	}

	// 查找下一批次
	waves := distinctWaves(train.Items)
	nextWave := 0
	for _, w := range waves {
		if w > train.CurrentWave {
			nextWave = w
			break
		}
	}
	if nextWave == 0 {
		fin := time.Now().UTC()
		train.Status = model.ReleaseTrainStatusSuccess
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
		return s.Get(ctx, train.ID)
	}

	train.CurrentWave = nextWave
	if err := s.repo.Update(ctx, train); err != nil {
		return nil, err
	}
	anyFailed := s.launchWave(ctx, train, nextWave, user)
	if anyFailed {
		fin := time.Now().UTC()
		train.Status = model.ReleaseTrainStatusFailed
		train.FinishedAt = &fin
		if err := s.repo.Update(ctx, train); err != nil {
			return nil, err
		}
	}
	return s.Get(ctx, train.ID)
}

func (s *ReleaseTrainService) Rollback(ctx context.Context, id, reason string, user middleware.CurrentUser) (*model.ReleaseTrain, error) {
	train, err := s.Get(ctx, id)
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

	// 按 wave_order 逆序对已记录回滚基线（previous_deployment_id）的应用触发回滚
	ordered := make([]*model.ReleaseTrainItem, 0, len(train.Items))
	for i := range train.Items {
		ordered = append(ordered, &train.Items[i])
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].WaveOrder > ordered[j].WaveOrder
	})

	for _, item := range ordered {
		if item.PreviousDeploymentID == nil || strings.TrimSpace(*item.PreviousDeploymentID) == "" {
			continue
		}
		if item.DeploymentID == nil || strings.TrimSpace(*item.DeploymentID) == "" {
			continue
		}
		if _, rerr := s.deploySvc.RollbackDeployment(ctx, *item.PreviousDeploymentID, RollbackInput{
			Reason: reason,
			Mode:   RollbackModeImageOnly,
		}, user); rerr != nil {
			item.ErrorMessage = "联动回滚失败: " + rerr.Error()
		} else {
			item.Status = model.ReleaseTrainItemStatusRolledBack
			item.ErrorMessage = ""
		}
		_ = s.repo.UpdateItem(ctx, item)
	}

	fin := time.Now().UTC()
	train.Status = model.ReleaseTrainStatusRolledBack
	train.FinishedAt = &fin
	if err := s.repo.Update(ctx, train); err != nil {
		return nil, err
	}
	return s.Get(ctx, train.ID)
}

func (s *ReleaseTrainService) launchWave(ctx context.Context, train *model.ReleaseTrain, wave int, user middleware.CurrentUser) bool {
	anyFailed := false
	for i := range train.Items {
		item := &train.Items[i]
		if item.WaveOrder != wave {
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
	if train == nil {
		return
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
		// 已经显式标记 rolled_back 的项不被原部署记录状态覆盖
		if item.Status == model.ReleaseTrainItemStatusRolledBack {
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
			_ = s.repo.UpdateItem(ctx, item)
		}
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
