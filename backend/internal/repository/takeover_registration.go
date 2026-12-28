package repository

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RegisterApplication atomically creates or attaches an application and writes its
// environment binding directly into application_gitops_bindings (origin = "imported"),
// making imported workloads first-class citizens without a separate graduation step.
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
		return nil, errx.Conflict("仅成功导入的应用可以登记")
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
			return errx.Conflict("原导入任务已变化或正在清理，未登记")
		}
		created := false
		var candidate model.Application
		if seen.ApplicationID == "" {
			candidate = model.Application{Name: seen.AppName, CreatedBy: task.CreatedBy}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&candidate)
			if result.Error != nil {
				return result.Error
			}
			created = result.RowsAffected == 1
		}
		if created && candidate.ID != "" {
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

		var item model.TakeoverItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, "id = ?", seen.ID).Error; err != nil {
			return err
		}
		if originalEnv != nil {
			if !item.UpdatedAt.Equal(seen.UpdatedAt) || item.ApplicationID != seen.ApplicationID || item.AppName != seen.AppName ||
				item.Template != seen.Template || !TakeoverItemBinding(&item).Equal(TakeoverItemBinding(seen)) ||
				item.ArgoUID != seen.ArgoUID || item.ArgoURL != seen.ArgoURL || item.RegistrationReviewRequired != seen.RegistrationReviewRequired {
				return errx.Conflict("原导入明细已变化，未登记")
			}
			var env model.Environment
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "name", "argocd_url", "argocd_token", "k8s_cluster_url", "is_active").
				Take(&env, "id = ?", task.EnvID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errx.Conflict("原导入环境已不可用，未登记")
				}
				return err
			}
			if env.ID != originalEnv.ID || !env.IsActive || env.Name != originalEnv.Name ||
				strings.TrimRight(strings.TrimSpace(env.ArgoCDURL), "/") != argoURL ||
				env.ArgoCDToken != originalEnv.ArgoCDToken || env.K8sClusterURL != originalEnv.K8sClusterURL {
				return errx.Conflict("原导入环境已变化，未登记")
			}
		}
		if item.TaskID != task.ID || item.Status != model.TakeoverStatusSuccess || item.CleanupTarget != nil ||
			(item.ApplicationID != "" && item.ApplicationID != app.ID) || binding.EnvironmentID != task.EnvID ||
			!TakeoverBindingMatchesItem(binding, &item) || (item.ArgoUID != "" && item.ArgoUID != argoUID) ||
			(item.ArgoURL != "" && item.ArgoURL != argoURL) || argoUID == "" || argoURL == "" {
			return errx.Conflict("导入条目或绑定已变化，未登记")
		}
		if err := ensureTakeoverItemsIdle(tx, app.ID, ""); err != nil {
			return err
		}

		kustPath := strings.TrimSpace(item.KustomizePath)
		if kustPath == "" {
			kustPath = strings.TrimSpace(binding.ChartPath)
		}
		workloadKind := strings.TrimSpace(item.WorkloadKind)
		if workloadKind == "" {
			workloadKind = model.WorkloadKindDeployment
		}
		workloadName := strings.TrimSpace(item.WorkloadName)
		if workloadName == "" {
			workloadName = app.Name
		}
		targetContainer := strings.TrimSpace(item.TargetContainer)
		if targetContainer == "" {
			targetContainer = workloadName
		}

		// 检查是否已有该环境绑定：完全一致视为同批幂等重试，不一致则冲突拒绝覆盖
		var existingBinding model.ApplicationGitOpsBinding
		err := tx.Where("application_id = ? AND environment_id = ?", app.ID, binding.EnvironmentID).First(&existingBinding).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			sameSource := existingBinding.Namespace == binding.Namespace &&
				existingBinding.ArgoCDApplication == binding.ArgoCDApplication &&
				existingBinding.RepoURL == binding.RepoURL &&
				existingBinding.Revision == binding.Revision &&
				(existingBinding.KustomizePath == kustPath || kustPath == "")
			if !sameSource {
				return errx.Conflict("同名应用已绑定该环境且部署源不同，未覆盖以免破坏现有环境")
			}
		} else if !created {
			// 同名已存在应用跨环境挂载：必须已在其他环境有绑定，空壳未绑定应用保守拒绝抢占
			var otherBindings int64
			if err := tx.Model(&model.ApplicationGitOpsBinding{}).
				Where("application_id = ?", app.ID).Count(&otherBindings).Error; err != nil {
				return err
			}
			if otherBindings == 0 {
				return errx.Conflict("已被本平台未绑定同名应用占用，请先在应用管理处理同名应用或直接从详情页接入环境")
			}
		}

		if created {
			var user model.User
			uerr := tx.Where("username = ?", task.CreatedBy).First(&user).Error
			if uerr != nil && !errors.Is(uerr, gorm.ErrRecordNotFound) {
				return uerr
			}
			if uerr == nil {
				if err := tx.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: user.ID, Role: model.AppMemberRoleOwner}).Error; err != nil {
					return err
				}
			}
		}
		if item.RegistrationReviewRequired && originalEnv == nil {
			return errx.Conflict("历史导入登记需要核对原证据")
		}
		if item.ApplicationID != "" && item.RegistrationReviewRequired {
			if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
				return err
			}
		}

		bindingRow := &model.ApplicationGitOpsBinding{
			ApplicationID:       app.ID,
			EnvironmentID:       binding.EnvironmentID,
			Namespace:           binding.Namespace,
			RepoURL:             binding.RepoURL,
			Revision:            binding.Revision,
			KustomizePath:       kustPath,
			ChartPath:           binding.ChartPath,
			ValuesPath:          binding.ValuesPath,
			WorkloadKind:        workloadKind,
			WorkloadName:        workloadName,
			TargetContainer:     targetContainer,
			Origin:              model.GitOpsOriginImported,
			AutoSync:            task.Options.AutoSync,
			SelfHeal:            task.Options.AutoSync,
			HPAManaged:          item.HPAManaged,
			IgnoreFields:        model.StringList(slices.Clone(binding.IgnoreFields)),
			LastNonzeroReplicas: 1,
			ArgoCDApplication:   binding.ArgoCDApplication,
			Project:             binding.Project,
		}
		if err == nil {
			bindingRow.ID = existingBinding.ID
			bindingRow.CreatedAt = existingBinding.CreatedAt
			if err := tx.Save(bindingRow).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Create(bindingRow).Error; err != nil {
				return err
			}
			// GORM 对带 default:true 的布尔列在 Create 时会忽略零值 false 退回列默认 true；
			// 观察态导入（AutoSync=false）必须显式写回 false，与实际 ArgoCD Application 策略保持一致。
			if !task.Options.AutoSync {
				if err := tx.Model(bindingRow).Updates(map[string]any{
					"auto_sync": false,
					"self_heal": false,
				}).Error; err != nil {
					return err
				}
				bindingRow.AutoSync = false
				bindingRow.SelfHeal = false
			}
		}

		// 若目标环境配置了默认镜像仓库凭证且该应用在此环境尚无构建配置行，
		// 自动落一条初始 application_build_configs，避免接管后首次原生构建报缺凭证。
		if tx.Migrator().HasTable(&model.ApplicationBuildConfig{}) {
			var envRow model.Environment
			if eerr := tx.Select("id", "default_registry_credential_id", "default_registry_project").
				Take(&envRow, "id = ?", binding.EnvironmentID).Error; eerr == nil &&
				strings.TrimSpace(envRow.DefaultRegistryCredentialID) != "" {
				var existingBC model.ApplicationBuildConfig
				bcErr := tx.Where("application_id = ? AND environment_id = ?", app.ID, binding.EnvironmentID).First(&existingBC).Error
				if errors.Is(bcErr, gorm.ErrRecordNotFound) {
					credID := strings.TrimSpace(envRow.DefaultRegistryCredentialID)
					regType, regURL := "", ""
					if tx.Migrator().HasTable(&model.RegistryCredential{}) {
						var cred model.RegistryCredential
						if cerr := tx.Select("id", "type", "registry_url").Take(&cred, "id = ?", credID).Error; cerr == nil {
							regType = strings.TrimSpace(cred.Type)
							regURL = strings.TrimSpace(cred.RegistryURL)
						}
					}
					bcRow := &model.ApplicationBuildConfig{
						ApplicationID:        app.ID,
						EnvironmentID:        binding.EnvironmentID,
						RegistryType:         regType,
						RegistryURL:          regURL,
						RegistryProject:      strings.TrimSpace(envRow.DefaultRegistryProject),
						RegistryCredentialID: credID,
						DockerfileSource:     "repo",
						DockerfilePath:       "/Dockerfile",
					}
					if cerr := tx.Create(bcRow).Error; cerr != nil {
						return cerr
					}
				} else if bcErr != nil {
					return bcErr
				}
			}
		}

		if err := tx.Model(&item).Updates(map[string]any{
			"application_id":               app.ID,
			"registration_error":           "",
			"registration_review_required": false,
			"repo_url":                     binding.RepoURL,
			"revision":                     binding.Revision,
			"kustomize_path":               kustPath,
			"chart_path":                   binding.ChartPath,
			"values_path":                  binding.ValuesPath,
			"workload_kind":                workloadKind,
			"workload_name":                workloadName,
			"target_container":             targetContainer,
			"hpa_managed":                  item.HPAManaged,
			"environment_id":               binding.EnvironmentID,
			"argo_project":                 binding.Project,
			"argo_uid":                     argoUID,
			"argo_url":                     argoURL,
		}).Error; err != nil {
			return err
		}

		var allBindings []model.ApplicationGitOpsBinding
		if err := tx.Where("application_id = ?", app.ID).Order("environment_id ASC").Find(&allBindings).Error; err != nil {
			return err
		}
		app.GitOpsBindings = make([]*model.GitOpsBinding, 0, len(allBindings))
		for i := range allBindings {
			app.GitOpsBindings = append(app.GitOpsBindings, allBindings[i].ToBinding())
		}
		return nil
	})
	return &app, err
}

// MarkRegistrationRolledBack 解除已回滚导入项在对应环境上的 imported GitOps 绑定（保留应用行供审计与其他环境继续运行）。
func (r *TakeoverRepository) MarkRegistrationRolledBack(ctx context.Context, appID string, envID ...string) error {
	if appID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := tx.Where("application_id = ? AND origin = ?", appID, model.GitOpsOriginImported)
		if len(envID) > 0 && strings.TrimSpace(envID[0]) != "" {
			q = q.Where("environment_id = ?", strings.TrimSpace(envID[0]))
		}
		return q.Delete(&model.ApplicationGitOpsBinding{}).Error
	})
}
