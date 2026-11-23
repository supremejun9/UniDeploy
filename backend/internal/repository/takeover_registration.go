package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RegisterApplication atomically creates a fresh application and its ownership,
// or reuses an identical active registration. Soft-deleted records stay deleted.
func (r *TakeoverRepository) RegisterApplication(ctx context.Context, itemID string, binding model.TakeoverBinding, argoUID, argoURL string) (*model.Application, error) {
	seen, err := r.FindItemByID(ctx, itemID)
	if err != nil {
		return nil, err
	}
	return r.registerApplication(ctx, seen, nil, nil, binding, argoUID, argoURL)
}

func (r *TakeoverRepository) ConfirmRegistration(ctx context.Context, seen *model.TakeoverItem, originalTask *model.TakeoverTask, originalEnv *model.Environment, binding model.TakeoverBinding, argoUID string) (*model.Application, error) {
	return r.registerApplication(ctx, seen, originalTask, originalEnv, binding, argoUID, strings.TrimRight(strings.TrimSpace(originalEnv.ArgoCDURL), "/"))
}

func (r *TakeoverRepository) registerApplication(ctx context.Context, seen *model.TakeoverItem, originalTask *model.TakeoverTask, originalEnv *model.Environment, binding model.TakeoverBinding, argoUID, argoURL string) (*model.Application, error) {
	if seen.Status != model.TakeoverStatusSuccess {
		return nil, errx.Conflict("仅成功接管的应用可以登记")
	}
	binding.Status = model.TakeoverBindingStatusRegistered
	var app model.Application
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task model.TakeoverTask
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&task, "id = ?", seen.TaskID).Error; err != nil {
			return err
		}
		if task.EnvID != binding.EnvironmentID || unexpired(task.RollbackUntil) || (originalTask != nil &&
			(task.ID != originalTask.ID || task.EnvID != originalTask.EnvID || !task.UpdatedAt.Equal(originalTask.UpdatedAt))) {
			return errx.Conflict("原接管任务已变化或正在清理，未登记")
		}
		created := false
		if seen.ApplicationID == "" {
			candidate := model.Application{Name: seen.AppName, CreatedBy: task.CreatedBy, Takeover: &binding}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&candidate)
			if result.Error != nil {
				return result.Error
			}
			created = result.RowsAffected == 1
		}
		appQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("name = ?", seen.AppName)
		if seen.ApplicationID != "" {
			appQuery = appQuery.Where("id = ?", seen.ApplicationID)
		}
		if err := appQuery.First(&app).Error; err != nil {
			return err
		}
		if err := checkApplicationWritable(&app); err != nil {
			return err
		}
		if app.GitOps != nil || app.Takeover == nil || *app.Takeover != binding {
			return errx.Conflict("已有同名应用且配置不同，未覆盖；请人工核对应用归属")
		}
		var item model.TakeoverItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, "id = ?", seen.ID).Error; err != nil {
			return err
		}
		if originalEnv != nil {
			if !item.UpdatedAt.Equal(seen.UpdatedAt) || item.ApplicationID != seen.ApplicationID || item.AppName != seen.AppName ||
				item.Template != seen.Template || TakeoverItemBinding(&item) != TakeoverItemBinding(seen) ||
				item.ArgoUID != seen.ArgoUID || item.ArgoURL != seen.ArgoURL || item.RegistrationReviewRequired != seen.RegistrationReviewRequired {
				return errx.Conflict("原接管明细已变化，未登记")
			}
			var env model.Environment
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "name", "argocd_url", "argocd_token", "k8s_cluster_url", "is_active").
				Take(&env, "id = ?", task.EnvID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errx.Conflict("原接管环境已不可用，未登记")
				}
				return err
			}
			if env.ID != originalEnv.ID || !env.IsActive || env.Name != originalEnv.Name ||
				strings.TrimRight(strings.TrimSpace(env.ArgoCDURL), "/") != argoURL ||
				env.ArgoCDToken != originalEnv.ArgoCDToken || env.K8sClusterURL != originalEnv.K8sClusterURL {
				return errx.Conflict("原接管环境已变化，未登记")
			}
		}
		if item.TaskID != task.ID || item.Status != model.TakeoverStatusSuccess || item.GraduatedAt != nil || item.CleanupTarget != nil ||
			(item.ApplicationID != "" && item.ApplicationID != app.ID) || binding.EnvironmentID != task.EnvID ||
			!TakeoverBindingMatchesItem(binding, &item) || (item.ArgoUID != "" && item.ArgoUID != argoUID) ||
			(item.ArgoURL != "" && item.ArgoURL != argoURL) || argoUID == "" || argoURL == "" {
			return errx.Conflict("接管条目或绑定已变化，未登记")
		}
		if err := ensureTakeoverItemsIdle(tx, app.ID, ""); err != nil {
			return err
		}
		if created {
			var user model.User
			err := tx.Where("username = ?", task.CreatedBy).First(&user).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err == nil {
				if err := tx.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: user.ID, Role: model.AppMemberRoleOwner}).Error; err != nil {
					return err
				}
			}
		}
		if item.RegistrationReviewRequired && originalEnv == nil {
			return errx.Conflict("历史接管登记需要核对原证据")
		}
		if item.ApplicationID != "" && item.RegistrationReviewRequired {
			if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
				return err
			}
		}
		return tx.Model(&item).Updates(map[string]any{
			"application_id":               app.ID,
			"registration_error":           "",
			"registration_review_required": false,
			// 绑定快照：应用毕业清空 takeover 后，批次审计与展示仍依赖 item 自持
			"repo_url":       binding.RepoURL,
			"revision":       binding.Revision,
			"chart_path":     binding.ChartPath,
			"values_path":    binding.ValuesPath,
			"environment_id": binding.EnvironmentID,
			"argo_project":   binding.Project,
			"argo_uid":       argoUID,
			"argo_url":       argoURL,
		}).Error
	})
	return &app, err
}

// Keep the application for audit after an explicit takeover rollback; do not
// convert it to a normal app or silently re-enable normal deployment operations.
func (r *TakeoverRepository) MarkRegistrationRolledBack(ctx context.Context, appID string) error {
	if appID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var app model.Application
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&app, "id = ?", appID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if app.Takeover == nil {
			return nil
		}
		app.Takeover.Status = model.TakeoverBindingStatusRolledBack
		return tx.Model(&app).Select("takeover").Updates(&app).Error
	})
}

func (r *TakeoverRepository) GraduateRegistration(ctx context.Context, seen *model.Application, registryURL string, proof *model.DeploymentRecord, events *PlatformEventRepository) (bool, error) {
	b := *seen.Takeover
	gitops := model.GitOpsBinding{
		EnvironmentID: b.EnvironmentID, Namespace: b.Namespace, ArgoCDApplication: b.ArgoCDApplication,
		Project: b.Project, RepoURL: b.RepoURL, Revision: b.Revision, ChartPath: b.ChartPath, ValuesPath: b.ValuesPath,
	}
	var graduated bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, seen.ID)
		if err != nil {
			return err
		}
		if app.Takeover == nil && app.GitOps != nil && *app.GitOps == gitops {
			return nil
		}
		if err := checkApplicationWritable(app); err != nil {
			return err
		}
		if app.Takeover == nil || *app.Takeover != b || b.Status != model.TakeoverBindingStatusRegistered || app.GitOps != nil ||
			app.Name != seen.Name || app.RegistryType != seen.RegistryType || app.RegistryProject != seen.RegistryProject ||
			app.RegistryCredentialID != seen.RegistryCredentialID || app.RegistryURL != seen.RegistryURL {
			return errx.Conflict("接管绑定或镜像仓库配置已变化，未毕业")
		}
		if err := ensureTakeoverItemsIdle(tx, app.ID, ""); err != nil {
			return err
		}
		if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
			return err
		}
		var items []model.TakeoverItem
		if err := tx.Where("application_id = ? AND status = ? AND graduated_at IS NULL", app.ID, model.TakeoverStatusSuccess).Find(&items).Error; err != nil {
			return err
		}
		if len(items) == 0 || b.ValuesPath == "" {
			return errx.Conflict("缺少可核验的原接管登记，未毕业")
		}
		target := takeoverItemDeletionTarget(&items[0], false)
		ids := make([]string, 0, len(items))
		for i := range items {
			item := &items[i]
			if item.RegistrationReviewRequired {
				return errx.Conflict("历史接管登记待核验，未毕业")
			}
			if TakeoverItemBinding(item) != b || takeoverItemDeletionTarget(item, false) != target || validateDeletionTarget(target) != nil {
				return errx.Conflict("原登记快照不完整或不一致，请核对 ArgoCD 应用后重新登记")
			}
			ids = append(ids, item.ID)
		}
		if proof != nil {
			var env model.Environment
			err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Take(&env, "id = ?", b.EnvironmentID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.Conflict("原发布环境已删除，不能自动毕业")
			}
			if err != nil {
				return err
			}
			if !env.IsActive || strings.TrimRight(strings.TrimSpace(env.ArgoCDURL), "/") != proof.Target.ArgoURL ||
				env.K8sClusterURL != proof.Target.ClusterURL || env.ArgoCDToken != proof.Environment.ArgoCDToken {
				return errx.Conflict("原发布环境已变化，不能自动毕业")
			}
			var latest model.DeploymentRecord
			err = latestAppliedDeployment(tx).Where("application_id = ? AND environment_id = ?", app.ID, b.EnvironmentID).Take(&latest).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if latest.ID != proof.ID || latest.Status != model.DeploymentStatusSuccess || latest.RollbackFrom != nil ||
				latest.StartedAt == nil || !latest.AppliedAt.Equal(*proof.AppliedAt) || latest.ImageTag != proof.ImageTag ||
				latest.GitOpsImage != proof.GitOpsImage || latest.Target == nil || *latest.Target != *proof.Target {
				return errx.Conflict("发布已变化，不能用于自动毕业")
			}
			// 接管的部署目标指向 Argo 集群内地址；集群 API 地址单独由环境校验。
			expected := target.Target
			expected.ClusterURL = proof.Target.ClusterURL
			if *proof.Target != expected {
				return errx.Conflict("发布确认的 ArgoCD 对象或来源与原接管登记不一致，未毕业")
			}
		}
		now := time.Now()
		app.GitOps, app.Takeover, app.RegistryURL, app.GraduationAttemptedAt = &gitops, nil, registryURL, nil
		if err := tx.Model(app).Select("GitOps", "Takeover", "RegistryURL", "UpdatedAt", "GraduationAttemptedAt").Updates(app).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.TakeoverItem{}).Where("id IN ?", ids).Update("graduated_at", now).Error; err != nil {
			return err
		}
		if events != nil {
			if err := events.PublishEventTx(tx, model.TopicTakeoverGraduated, model.AggregateTakeover, app.ID, model.JSONValue{
				"application_id": app.ID, "application_name": app.Name, "environment_id": b.EnvironmentID,
				"namespace": b.Namespace, "argocd_application": b.ArgoCDApplication, "graduated_at": now.Format(time.RFC3339),
			}); err != nil {
				return err
			}
		}
		graduated = true
		return nil
	})
	return graduated && err == nil, err
}

// MarkItemsRolledBack 单应用退出接管时把该应用的成功登记项置 rolled_back，
// 保留批次审计留痕；整批回滚凭状态跳过已处理项
func (r *TakeoverRepository) MarkItemsRolledBack(ctx context.Context, appID string) error {
	if appID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.TakeoverItem{}).
		Where("application_id = ? AND status = ?", appID, model.TakeoverStatusSuccess).
		Updates(map[string]any{"status": model.TakeoverStatusRolledBack, "finished_at": time.Now()}).Error
}
