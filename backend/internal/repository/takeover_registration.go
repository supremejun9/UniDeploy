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
		adopted := false
		var candidate model.Application
		if seen.ApplicationID == "" {
			candidate = model.Application{Name: seen.AppName, CreatedBy: task.CreatedBy, Takeover: &binding}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&candidate)
			if result.Error != nil {
				return result.Error
			}
			created = result.RowsAffected == 1
			// 同名未删应用已存在 → 尝试挂靠为该应用的新增环境（跨环境接管）；
			// 持有完全相同绑定的视为同批幂等登记，走原校验路径
			adopted = !created
		}
		if created && candidate.ID != "" {
			// 新建后立即按主键加写锁，消除插入与按名回查之间的并发更新窗口
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				First(&app, "id = ?", candidate.ID).Error; err != nil {
				return err
			}
		} else {
			appQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("name = ?", seen.AppName)
			if seen.ApplicationID != "" {
				appQuery = appQuery.Where("id = ?", seen.ApplicationID)
			}
			if err := appQuery.First(&app).Error; err != nil {
				return err
			}
		}
		if err := checkApplicationWritable(&app); err != nil {
			return err
		}
		if adopted && app.Takeover != nil && app.Takeover.Equal(binding) {
			adopted = false
		}
		if adopted {
			if err := allowCrossEnvAdoption(tx, &app, &binding); err != nil {
				return err
			}
			// B7 跨环境挂靠前检查全应用活跃部署：他环境在途部署的 resolveDeploymentTarget
			// 会因 Takeover 指针突然切换而校验失败，导致在途部署被中止
			if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
				return err
			}
			// route ①：Takeover 单指针语义为「进行中的接管绑定」，挂靠即进入接管中；
			// 既有毕业绑定（GitOps）不动，毕业后形成「一个应用多环境部署位置」
			app.Takeover = &binding
			if err := tx.Model(&app).Update("takeover", app.Takeover).Error; err != nil {
				return err
			}
		} else if app.GitOps != nil || app.Takeover == nil || !app.Takeover.Equal(binding) {
			return errx.Conflict("已有同名应用且接管/毕业绑定不同，未覆盖以免破坏现有环境；请改用其他应用名，或先在应用详情清理旧绑定后重试")
		}
		var item model.TakeoverItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, "id = ?", seen.ID).Error; err != nil {
			return err
		}
		if originalEnv != nil {
			if !item.UpdatedAt.Equal(seen.UpdatedAt) || item.ApplicationID != seen.ApplicationID || item.AppName != seen.AppName ||
				item.Template != seen.Template || !TakeoverItemBinding(&item).Equal(TakeoverItemBinding(seen)) ||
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

// allowCrossEnvAdoption 跨环境挂靠守卫：同名应用已在其他环境由本平台管理（毕业绑定或
// 历史回滚）时放行挂靠；本环境已被管理或他环境接管中（route ① 进行中绑定唯一）则拒绝。
// 已管理判定同时纳入绑定表（application_gitops_bindings）登记的环境，避免跨环境毕业
// 转正后的环境被当作可挂靠而重复接管
func allowCrossEnvAdoption(tx *gorm.DB, app *model.Application, binding *model.TakeoverBinding) error {
	var managedEnvs []string
	if err := tx.Model(&model.ApplicationGitOpsBinding{}).
		Where("application_id = ?", app.ID).Pluck("environment_id", &managedEnvs).Error; err != nil {
		return err
	}
	if platformBindingManagesEnv(app, binding.EnvironmentID, managedEnvs) {
		return errx.Conflict("同名应用已管理该环境，不能重复接管；请人工核对应用归属")
	}
	if app.GitOps == nil && app.Takeover == nil && len(managedEnvs) == 0 {
		// 普通应用且无任何绑定：归属不明，保守拒绝挂靠（与扫描占用判定同口径）
		return errx.Conflict("已被本平台普通应用占用，请先在应用管理处理同名应用后重试")
	}
	if app.Takeover != nil {
		if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
			return errx.Conflict("同名应用正在其他环境接管中，待其毕业或回滚后才能接管本环境")
		}
		if app.Takeover.EnvironmentID == binding.EnvironmentID {
			return errx.Conflict("同名应用存在本环境的历史接管记录（已回滚），请先在应用管理删除该应用后重试")
		}
	}
	return nil
}

// platformBindingManagesEnv 与 service 层扫描占用判定同口径：主绑定、进行中接管绑定
// 或绑定表登记行指向该环境即视为已管理（仓储层无法反向依赖 service，独立实现并保持一致）
func platformBindingManagesEnv(app *model.Application, envID string, managedEnvs []string) bool {
	if app.GitOps != nil && app.GitOps.EnvironmentID == envID {
		return true
	}
	if app.Takeover != nil && app.Takeover.Status == model.TakeoverBindingStatusRegistered &&
		app.Takeover.EnvironmentID == envID {
		return true
	}
	for _, e := range managedEnvs {
		if e == envID {
			return true
		}
	}
	return false
}

// UpdateTakeoverIgnoreFields 持久化接管绑定的免管字段列表（行锁 + registered 校验，
// 整体覆写 applications.takeover JSONB）。返回绑定快照供服务层推送 ArgoCD 清单。
func (r *TakeoverRepository) UpdateTakeoverIgnoreFields(ctx context.Context, appID string, fields []string) (*model.TakeoverBinding, error) {
	var binding *model.TakeoverBinding
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var app model.Application
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&app, "id = ?", appID).Error; err != nil {
			return err
		}
		if app.Takeover == nil || app.Takeover.Status != model.TakeoverBindingStatusRegistered {
			return errx.Conflict("应用不是已登记接管状态，不能配置免管字段")
		}
		app.Takeover.IgnoreFields = fields
		if err := tx.Model(&app).Select("takeover", "updated_at").Updates(&app).Error; err != nil {
			return err
		}
		binding = app.Takeover
		return nil
	})
	if err != nil {
		return nil, err
	}
	return binding, nil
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

func (r *TakeoverRepository) GraduateRegistration(ctx context.Context, seen *model.Application, registryURL string, proof *model.DeploymentRecord, events *PlatformEventRepository, unbindOnly bool) (bool, error) {
	b := *seen.Takeover
	gitops := model.GitOpsBinding{
		EnvironmentID: b.EnvironmentID, Namespace: b.Namespace, ArgoCDApplication: b.ArgoCDApplication,
		Project: b.Project, RepoURL: b.RepoURL, Revision: b.Revision, ChartPath: b.ChartPath, ValuesPath: b.ValuesPath,
	}
	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID: seen.ID, EnvironmentID: b.EnvironmentID, Namespace: b.Namespace, RepoURL: b.RepoURL,
		Revision: b.Revision, ChartPath: b.ChartPath, ValuesPath: b.ValuesPath,
		ArgoCDApplication: b.ArgoCDApplication, Project: b.Project,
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
		// 幂等：takeover 已清且绑定表已有该环境行 → 已毕业，重复调用直接成功
		if app.Takeover == nil && r.gitopsBindings != nil {
			var existing model.ApplicationGitOpsBinding
			if qerr := tx.Where("application_id = ? AND environment_id = ?", app.ID, b.EnvironmentID).
				First(&existing).Error; qerr == nil {
				return nil
			}
		}
		if err := checkApplicationWritable(app); err != nil {
			return err
		}
		if app.Takeover == nil || !app.Takeover.Equal(b) || b.Status != model.TakeoverBindingStatusRegistered ||
			app.Name != seen.Name {
			return errx.Conflict("接管绑定已变化，未毕业")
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
			if !TakeoverItemBinding(item).Equal(b) || takeoverItemDeletionTarget(item, false) != target || validateDeletionTarget(target) != nil {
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
		// 冲突：主绑定或绑定表已登记该环境（重复毕业防护）
		if app.GitOps != nil && app.GitOps.EnvironmentID == b.EnvironmentID {
			return errx.Conflict("接管绑定环境与既有毕业绑定环境相同，未毕业")
		}
		if r.gitopsBindings != nil {
			var existing model.ApplicationGitOpsBinding
			if qerr := tx.Where("application_id = ? AND environment_id = ?", app.ID, b.EnvironmentID).
				First(&existing).Error; qerr == nil {
				return errx.Conflict("该环境已存在毕业绑定，未毕业")
			} else if !errors.Is(qerr, gorm.ErrRecordNotFound) {
				return qerr
			}
		}
		if app.GitOps == nil {
			// 首次毕业：主绑定写入 applications.gitops（兼容旧读路径），并在绑定表落镜像行
			app.GitOps, app.Takeover, app.RegistryURL, app.GraduationAttemptedAt = &gitops, nil, registryURL, nil
			// B3 毕业后四字段一并落库：service 层已用环境化构建配置预计算好 seen 的四字段
			app.RegistryType, app.RegistryProject, app.RegistryCredentialID = seen.RegistryType, seen.RegistryProject, seen.RegistryCredentialID
			if err := tx.Model(app).Select("GitOps", "Takeover", "RegistryURL", "RegistryType", "RegistryProject", "RegistryCredentialID", "UpdatedAt", "GraduationAttemptedAt").Updates(app).Error; err != nil {
				return err
			}
			if r.gitopsBindings != nil {
				if err := r.gitopsBindings.UpsertTx(ctx, tx, bindingRow); err != nil {
					return err
				}
			}
		} else if unbindOnly {
			// 跨环境毕业 · 解除离开：只清 takeover，不登记绑定行（显式放弃本环境，旧行为）
			app.Takeover, app.GraduationAttemptedAt = nil, nil
			// R4 跨环境毕业不覆盖应用级 registry 四字段：应用级是首毕业环境确定的
			// 运维统一仓库兜底值，本次毕业环境已有独立 build_config 行；
			// 覆盖会让其他尚无配置行的环境继承到本环境仓库
			if err := tx.Model(app).Select("Takeover", "GraduationAttemptedAt", "UpdatedAt").Updates(app).Error; err != nil {
				return err
			}
		} else {
			// 跨环境毕业 · 转正保留（默认）：登记本环境绑定行 + 清 takeover；
			// 主绑定（applications.gitops）不动，本环境从此有独立格子 → dev 不消失
			if r.gitopsBindings == nil {
				return errx.ServiceUnavailable("毕业功能未装配，请稍后重试")
			}
			app.Takeover, app.GraduationAttemptedAt = nil, nil
			if err := tx.Model(app).Select("Takeover", "GraduationAttemptedAt", "UpdatedAt").Updates(app).Error; err != nil {
				return err
			}
			if err := r.gitopsBindings.UpsertTx(ctx, tx, bindingRow); err != nil {
				return err
			}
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
