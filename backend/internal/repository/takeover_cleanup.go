package repository

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Application precedes item locks; unlinked items also serialize with concurrent registration on the item row.
func lockTakeoverItem(tx *gorm.DB, seen *model.TakeoverItem) (*model.Application, *model.TakeoverItem, error) {
	var owner model.Application
	q := tx.Clauses(clause.Locking{Strength: "UPDATE"})
	var err error
	if seen.ApplicationID != "" {
		err = q.First(&owner, "id = ?", seen.ApplicationID).Error
	} else {
		err = q.First(&owner, "name = ?", seen.AppName).Error
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	var item model.TakeoverItem
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, "id = ?", seen.ID).Error; err != nil {
		return nil, nil, err
	}
	if item.ApplicationID != seen.ApplicationID {
		return nil, nil, errx.Conflict("接管登记已变化，请刷新后重试")
	}
	if (item.ApplicationID == "" && owner.ID != "") || (item.ApplicationID != "" && owner.ID == "") {
		return nil, nil, errx.Conflict("无法确认此接管条目仍拥有应用，请核对归属")
	}
	if owner.ID == "" {
		return nil, &item, nil
	}
	return &owner, &item, nil
}

func ensureTakeoverItemsIdle(tx *gorm.DB, appID, exceptID string) error {
	var n int64
	if err := tx.Model(&model.TakeoverItem{}).Where("application_id = ? AND graduated_at IS NULL AND id::text <> ?", appID, exceptID).
		Where(`(cleanup_target IS NOT NULL AND (status <> ? OR cleanup_argo_delete_state IS DISTINCT FROM ?))
			OR (status <> ? AND sync_status IN ?)`, model.TakeoverStatusRolledBack, model.TakeoverArgoDeleteVerified,
			model.TakeoverStatusRolledBack, []string{model.TakeoverSyncRunning, model.TakeoverSyncUnknown}).Count(&n).Error; err != nil {
		return err
	}
	if n != 0 {
		return errx.Conflict("该应用正在执行接管同步或清理，或同步结果尚未确认")
	}
	return nil
}

func ensureNoActiveAppDeployments(tx *gorm.DB, appID string) error {
	var n int64
	if err := tx.Model(&model.DeploymentRecord{}).Where("application_id = ? AND status IN ?", appID, []string{
		model.DeploymentStatusPendingApproval, model.DeploymentStatusApproved, model.DeploymentStatusPending, model.DeploymentStatusRunning,
	}).Count(&n).Error; err != nil {
		return err
	}
	if n != 0 {
		return errx.Conflict("应用还有未完成的部署，不能清理")
	}
	return nil
}

func TakeoverItemBinding(item *model.TakeoverItem) model.TakeoverBinding {
	return model.TakeoverBinding{
		Status: model.TakeoverBindingStatusRegistered, EnvironmentID: item.EnvironmentID, Namespace: item.Namespace,
		ArgoCDApplication: item.ArgoCDAppName, Project: item.ArgoProject, RepoURL: item.RepoURL, Revision: item.Revision,
		ChartPath: item.ChartPath, ValuesPath: item.ValuesPath,
	}
}

// 存量快照可能缺字段，但已记录的值不可由外部回读覆盖。
func TakeoverBindingMatchesItem(binding model.TakeoverBinding, item *model.TakeoverItem) bool {
	return binding.Namespace == item.Namespace && binding.ArgoCDApplication == item.ArgoCDAppName &&
		(item.EnvironmentID == "" || binding.EnvironmentID == item.EnvironmentID) &&
		(item.ArgoProject == "" || binding.Project == item.ArgoProject) &&
		(item.RepoURL == "" || binding.RepoURL == item.RepoURL) &&
		(item.Revision == "" || binding.Revision == item.Revision) &&
		(item.ChartPath == "" || binding.ChartPath == item.ChartPath) &&
		(item.ValuesPath == "" || binding.ValuesPath == item.ValuesPath)
}

func CheckTakeoverCleanupSnapshot(item *model.TakeoverItem) error {
	target := item.CleanupTarget
	if item.GraduatedAt != nil || item.RegistrationReviewRequired || target == nil || target.FileVersions == nil ||
		(item.Status != model.TakeoverStatusSuccess && item.Status != model.TakeoverStatusFailed && item.Status != model.TakeoverStatusRolledBack) ||
		(item.CleanupArgoDeleteState != model.TakeoverArgoDeleteSent && item.CleanupArgoDeleteState != model.TakeoverArgoDeleteAcknowledged) ||
		target.ArgoUID != item.ArgoUID || target.ArgoURL != item.ArgoURL || !target.Binding.Equal(TakeoverItemBinding(item)) {
		return errx.Conflict("原接管清理快照不可核验，保留接管记录和外部资源")
	}
	if err := validateDeletionTarget(takeoverItemDeletionTarget(item, true)); err != nil {
		return err
	}
	if unexpired(item.CleanupClaimUntil) || item.SyncStatus == model.TakeoverSyncRunning || item.SyncStatus == model.TakeoverSyncUnknown {
		return errx.Conflict("接管仍在同步或清理中，不能确认")
	}
	return nil
}

func (r *TakeoverRepository) ConfirmCleanup(ctx context.Context, seen *model.TakeoverItem, envName, gitHead string, audit *model.AuditLog) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task model.TakeoverTask
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "env_id", "status", "rollback_until").Take(&task, "id = ?", seen.TaskID).Error; err != nil {
			return err
		}
		if task.EnvID != seen.EnvironmentID || unexpired(task.RollbackUntil) || (task.Status != model.TakeoverStatusSuccess && task.Status != model.TakeoverStatusFailed) {
			return errx.Conflict("原接管任务正在执行或环境已变化，不能确认")
		}
		owner, item, err := lockTakeoverItem(tx, seen)
		if err != nil {
			return err
		}
		if err := CheckTakeoverCleanupSnapshot(item); err != nil {
			return err
		}
		target, expected := item.CleanupTarget, seen.CleanupTarget
		if expected == nil || gitHead == "" || item.TaskID != seen.TaskID || item.AppName != seen.AppName || item.Status != seen.Status ||
			item.GitCommitSHA != seen.GitCommitSHA || item.CleanupArgoDeleteState != seen.CleanupArgoDeleteState || target.ArgoURL != expected.ArgoURL ||
			target.ArgoUID != expected.ArgoUID || !target.Binding.Equal(expected.Binding) || !maps.Equal(target.FileVersions, expected.FileVersions) {
			return errx.Conflict("原接管清理快照已变化，请重新核验")
		}
		if owner != nil {
			binding := target.Binding
			if item.Status == model.TakeoverStatusRolledBack {
				binding.Status = model.TakeoverBindingStatusRolledBack
			}
			// GitOps 既有毕业绑定指向本条目环境才视为已毕业冲突（跨环境挂靠应用允许在
			// 保留其他环境毕业绑定的同时回滚本环境接管）；DeletionPlan 非本条目目标即拒
			if (owner.GitOps != nil && owner.GitOps.EnvironmentID == binding.EnvironmentID) || owner.Takeover == nil || !owner.Takeover.Equal(binding) || unexpired(owner.DeletionClaimUntil) ||
				(owner.DeletionPlan != nil && (len(owner.DeletionPlan) != 1 || owner.DeletionPlan[0] != takeoverItemDeletionTargetWithState(item, owner.DeletionPlan[0].State))) {
				return errx.Conflict("应用归属或原清理清单已变化，保留接管记录")
			}
			if err := checkApplicationDeleteIdle(tx, owner, item.ID); err != nil {
				return err
			}
		}
		if err := checkReceiptEnvironmentTx(tx, item.EnvironmentID, target.ArgoURL, "", envName); err != nil {
			return err
		}
		if err := recordLifecycleAuditTx(tx, audit, model.PermDeploymentsCreate, model.JSONValue{
			"environment_id": item.EnvironmentID, "argo_uid": target.ArgoUID, "project": target.Binding.Project,
			"argocd_application": target.Binding.ArgoCDApplication, "prior_state": item.CleanupArgoDeleteState,
			"repository": target.Binding.RepoURL, "revision": target.Binding.Revision, "verified_git_head": gitHead,
			"original_commit": item.GitCommitSHA, "file_versions": target.FileVersions,
		}); err != nil {
			return err
		}
		if owner != nil && item.Status != model.TakeoverStatusRolledBack {
			owner.Takeover.Status = model.TakeoverBindingStatusRolledBack
			if err := tx.Model(owner).Select("Takeover", "UpdatedAt").Updates(owner).Error; err != nil {
				return err
			}
		}
		return tx.Model(item).Updates(map[string]any{"cleanup_argo_delete_state": model.TakeoverArgoDeleteVerified,
			"cleanup_claim_until": nil, "status": model.TakeoverStatusRolledBack, "error": "", "finished_at": time.Now()}).Error
	})
}

func takeoverItemDeletionTargetWithState(item *model.TakeoverItem, state string) model.ApplicationDeletionTarget {
	target := takeoverItemDeletionTarget(item, true)
	target.State = state
	return target
}

func registrationCleanupItem(tx *gorm.DB, appID string) (*model.TakeoverItem, error) {
	var item model.TakeoverItem
	err := tx.Where("application_id = ? AND status = ? AND graduated_at IS NULL", appID, model.TakeoverStatusSuccess).
		Order("cleanup_target IS NULL, created_at, id").First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errx.Conflict("没有可验证的接管登记明细，未清理")
	}
	return &item, err
}

func (r *TakeoverRepository) ClaimTaskRollback(ctx context.Context, taskID string, until time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.TakeoverTask{}).
			Where("id = ? AND status IN ? AND (rollback_until IS NULL OR rollback_until <= ?)", taskID,
				[]string{model.TakeoverStatusSuccess, model.TakeoverStatusFailed}, time.Now()).Update("rollback_until", until)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errx.Conflict("任务尚未结束或已在回滚中")
		}
		var syncing int64
		if err := tx.Model(&model.TakeoverItem{}).Where("task_id = ? AND graduated_at IS NULL AND status = ? AND sync_status IN ?", taskID,
			model.TakeoverStatusSuccess, []string{model.TakeoverSyncRunning, model.TakeoverSyncUnknown}).Count(&syncing).Error; err != nil {
			return err
		}
		if syncing != 0 {
			return errx.Conflict("有接管应用正在同步或结果待确认，不能整批回滚")
		}
		return nil
	})
}

func (r *TakeoverRepository) FinishTaskRollback(ctx context.Context, taskID string, until time.Time, status string) error {
	updates := map[string]any{"rollback_until": nil}
	if status != "" {
		updates["status"] = status
		updates["finished_at"] = time.Now()
	}
	res := r.db.WithContext(ctx).Model(&model.TakeoverTask{}).Where("id = ? AND rollback_until = ?", taskID, until).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errx.Conflict("任务回滚操作权已变化")
	}
	return nil
}
