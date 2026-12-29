package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func lockApplication(tx *gorm.DB, id string) (*model.Application, error) {
	var app model.Application
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&app, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errx.NotFound("应用不存在")
	}
	return &app, err
}

func checkApplicationNotDeleting(app *model.Application) error {
	if app.DeletionPlan != nil || unexpired(app.DeletionClaimUntil) {
		return errx.Conflict("该应用正在清理或有未完成的删除，请先处理原删除请求")
	}
	return nil
}

func guardApplicationNotDeleting(tx *gorm.DB, id string) error {
	app, err := lockApplication(tx, id)
	if err != nil {
		return err
	}
	return checkApplicationNotDeleting(app)
}

func unexpired(until *time.Time) bool { return until != nil && until.After(time.Now()) }

func checkApplicationWritable(app *model.Application) error {
	if err := checkApplicationNotDeleting(app); err != nil {
		return err
	}
	if unexpired(app.ExternalWriteUntil) {
		return errx.Conflict("该应用正在保存配置或发起同步，请稍后重试")
	}
	return nil
}

func guardDeploymentAdmission(tx *gorm.DB, record *model.DeploymentRecord) error {
	app, err := lockApplication(tx, record.ApplicationID)
	if err != nil {
		return err
	}
	if err := checkApplicationWritable(app); err != nil {
		return err
	}
	if err := ensureTakeoverItemsIdle(tx, app.ID, ""); err != nil {
		return err
	}
	var items []model.TakeoverItem
	if err := tx.Where("application_id = ? AND status = ? AND graduated_at IS NULL AND (environment_id = ? OR environment_id IS NULL)",
		app.ID, model.TakeoverStatusSuccess, record.EnvironmentID).Find(&items).Error; err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	for i := range items {
		item := &items[i]
		if item.RegistrationReviewRequired {
			return errx.Conflict("历史导入登记待核验，请在导入任务详情中核对登记")
		}
		// 配置变更待审批单在批准前尚未连接 ArgoCD 采集 live UID，跳过 live ArgoUID 强校验
		if len(record.PendingFiles) > 0 && record.Status == model.DeploymentStatusPendingApproval {
			continue
		}
		t := record.Target
		if t == nil || t.ArgoUID == "" {
			return errx.Conflict("原导入绑定与发布目标不一致，请重新核对")
		}
		itemPath := strings.TrimSpace(item.KustomizePath)
		if itemPath == "" {
			itemPath = strings.TrimSpace(item.ChartPath)
		}
		valuesMismatch := item.KustomizePath == "" && item.ValuesPath != "" && item.ValuesPath != t.ValuesPath
		if (item.Namespace != "" && item.Namespace != t.Namespace) ||
			(item.ArgoCDAppName != "" && item.ArgoCDAppName != t.Name) ||
			(item.ArgoProject != "" && item.ArgoProject != t.Project) ||
			(item.RepoURL != "" && item.RepoURL != t.RepoURL) ||
			(item.Revision != "" && item.Revision != t.Revision) ||
			(itemPath != "" && itemPath != t.Path) ||
			valuesMismatch ||
			(item.ArgoUID != "" && item.ArgoUID != t.ArgoUID) ||
			(item.ArgoURL != "" && item.ArgoURL != t.ArgoURL) {
			return errx.Conflict("发布目标与原导入登记的 ArgoCD 对象不同，未受理")
		}
	}
	return nil
}

func (r *ApplicationRepository) ClaimExternalWrite(ctx context.Context, id string, until time.Time, allowActiveDeployment bool) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if err := checkApplicationWritable(app); err != nil {
			return err
		}
		if err := ensureTakeoverItemsIdle(tx, app.ID, ""); err != nil {
			return err
		}
		if !allowActiveDeployment {
			if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
				return err
			}
		}
		if !until.After(time.Now()) {
			return errx.Conflict("应用写入申请已超时，请重试")
		}
		return tx.Model(app).UpdateColumn("external_write_until", until).Error
	})
}

func (r *ApplicationRepository) ReleaseExternalWrite(ctx context.Context, id string, until time.Time) error {
	return r.db.WithContext(ctx).Model(&model.Application{}).
		Where("id = ? AND external_write_until = ?", id, until).UpdateColumn("external_write_until", nil).Error
}

// RenewExternalWrite 延长写入领取：仅在当前租约仍等于 expectedUntil 时更新，
// 避免覆盖其他副本已重新领取的租约；未命中说明租约已被接管/释放，按冲突返回
func (r *ApplicationRepository) RenewExternalWrite(ctx context.Context, id string, expectedUntil, nextUntil time.Time) error {
	res := r.db.WithContext(ctx).Model(&model.Application{}).
		Where("id = ? AND external_write_until = ?", id, expectedUntil).
		UpdateColumn("external_write_until", nextUntil)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errx.Conflict("应用写入领取已变化，未延长租约")
	}
	return nil
}

func (r *ApplicationRepository) ApplicationDeletionPlan(ctx context.Context, id string) ([]model.ApplicationDeletionTarget, bool, error) {
	app, err := r.FindByID(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return app.DeletionPlan, app.DeletionPlan != nil, nil
}

func DeletionPlanToken(appID string, plan []model.ApplicationDeletionTarget) string {
	stable := slices.Clone(plan)
	for i := range stable {
		stable[i].State = ""
	}
	encoded, _ := json.Marshal(stable)
	sum := sha256.Sum256(append([]byte(appID), encoded...))
	return hex.EncodeToString(sum[:])
}

func takeoverItemDeletionTarget(item *model.TakeoverItem, registered bool) model.ApplicationDeletionTarget {
	path := strings.TrimSpace(item.KustomizePath)
	if path == "" {
		path = item.ChartPath
	}
	out := model.ApplicationDeletionTarget{EnvironmentID: item.EnvironmentID, Target: model.DeploymentTarget{
		ArgoURL: item.ArgoURL, ArgoUID: item.ArgoUID, Name: item.ArgoCDAppName, Project: item.ArgoProject, Namespace: item.Namespace,
		RepoURL: item.RepoURL, Revision: item.Revision, Path: path, ValuesPath: item.ValuesPath,
		Server: "https://kubernetes.default.svc", ReleaseName: item.AppName,
	}}
	if registered {
		out.TakeoverItemID = item.ID
	}
	return out
}

func TakeoverDeletionVerified(item *model.TakeoverItem, appID string, target model.ApplicationDeletionTarget) bool {
	return item.ApplicationID == appID && item.CleanupArgoDeleteState == model.TakeoverArgoDeleteVerified &&
		item.Status == model.TakeoverStatusRolledBack && item.EnvironmentID == target.EnvironmentID &&
		takeoverItemDeletionTarget(item, true).Target == target.Target
}

func validateDeletionTarget(t model.ApplicationDeletionTarget) error {
	a := t.Target
	if t.EnvironmentID == "" || a.ArgoURL == "" || a.ArgoUID == "" || a.Name == "" || a.Project == "" ||
		a.Namespace == "" || a.Server == "" || a.RepoURL == "" || a.Revision == "" || a.Path == "" {
		return errx.Conflict("原 ArgoCD 实例、对象或来源快照不完整，不能自动清理")
	}
	return nil
}

func checkApplicationDeleteIdle(tx *gorm.DB, app *model.Application, exceptItem string) error {
	if unexpired(app.ExternalWriteUntil) {
		return errx.Conflict("应用正在保存配置或发起同步，不能删除")
	}
	return checkApplicationDeleteWorkloadsIdle(tx, app, exceptItem)
}

func checkApplicationDeleteWorkloadsIdle(tx *gorm.DB, app *model.Application, exceptItem string) error {
	if err := ensureNoActiveAppDeployments(tx, app.ID); err != nil {
		return err
	}
	if err := ensureTakeoverItemsIdle(tx, app.ID, exceptItem); err != nil {
		return err
	}
	var active bool
	if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM pipeline_runs r JOIN pipelines p ON p.id = r.pipeline_id
		WHERE p.application_id = ? AND r.status IN ?)`, app.ID,
		[]string{model.PipelineRunStatusPending, model.PipelineRunStatusRunning}).Scan(&active).Error; err != nil {
		return err
	}
	if active {
		return errx.Conflict("应用还有进行中的流水线，不能删除")
	}
	return nil
}

// ClaimLiveCleanup 实时清理前置领取：在触碰 ArgoCD/Git 前单事务校验应用空闲（无在途部署/流水线/外部写），
// 并占位 external_write_until 阻止并发部署与配置写入（v2.0 自建与导入应用同等支持安全清理）。
func (r *ApplicationRepository) ClaimLiveCleanup(ctx context.Context, id string, until time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if err := checkApplicationNotDeleting(app); err != nil {
			return err
		}
		if err := checkApplicationDeleteIdle(tx, app, ""); err != nil {
			return err
		}
		if !until.After(time.Now()) {
			return errx.Conflict("应用删除清理领取已超时，请重试")
		}
		return tx.Model(app).UpdateColumn("external_write_until", until).Error
	})
}

// FinishLiveCleanupDelete 完成实时清理后的原子软删除：校验仍持有原 external_write_until 租约
// 且期间无新增活跃工作负载，随后与关联表同事务软删
func (r *ApplicationRepository) FinishLiveCleanupDelete(ctx context.Context, id string, until time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if err := checkApplicationNotDeleting(app); err != nil {
			return err
		}
		if app.ExternalWriteUntil == nil || !app.ExternalWriteUntil.Equal(until) || !unexpired(app.ExternalWriteUntil) {
			return errx.Conflict("应用删除清理租约已变化或过期，请重试")
		}
		if err := checkApplicationDeleteWorkloadsIdle(tx, app, ""); err != nil {
			return err
		}
		return deleteApplicationTx(tx, app)
	})
}

func (r *ApplicationRepository) ClaimDeletion(ctx context.Context, id, token string, until time.Time, audit *model.AuditLog) ([]model.ApplicationDeletionTarget, error) {
	var plan []model.ApplicationDeletionTarget
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if len(app.DeletionPlan) == 0 {
			return errx.Conflict("已暂停新的 ArgoCD 自动清理；可仅删除平台记录")
		}
		if unexpired(app.DeletionClaimUntil) {
			return errx.Conflict("该应用已在清理中")
		}
		plan = app.DeletionPlan
		if token != DeletionPlanToken(id, plan) {
			return errx.Conflict("清理清单已变化，请刷新后重新确认")
		}
		for _, target := range plan {
			if err := validateDeletionTarget(target); err != nil {
				return err
			}
		}
		exceptItem := ""
		if len(plan) == 1 && plan[0].TakeoverItemID != "" {
			exceptItem = plan[0].TakeoverItemID
			var item model.TakeoverItem
			if err := tx.Take(&item, "id = ? AND application_id = ?", exceptItem, app.ID).Error; err != nil {
				return err
			}
			if unexpired(item.CleanupClaimUntil) || item.SyncStatus == model.TakeoverSyncRunning || item.SyncStatus == model.TakeoverSyncUnknown {
				return errx.Conflict("接管仍在同步或清理中，不能删除")
			}
			if !TakeoverDeletionVerified(&item, app.ID, plan[0]) {
				return errx.Conflict("请先在原接管任务明细核验 ArgoCD 和 Git 清理结果，应用未删除")
			}
		}
		if err := checkApplicationDeleteIdle(tx, app, exceptItem); err != nil {
			return err
		}
		if _, err := lockLifecycleAdminTx(tx, audit, model.PermApplicationsDelete); err != nil {
			return err
		}
		return tx.Model(app).UpdateColumn("deletion_claim_until", until).Error
	})
	return plan, err
}

func checkReceiptEnvironmentTx(tx *gorm.DB, envID, argoURL, clusterURL, name string) error {
	var env model.Environment
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "name", "argocd_url", "k8s_cluster_url").Take(&env, "id = ?", envID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errx.Conflict("原环境已不可用，保留待核验记录")
	}
	if err != nil {
		return err
	}
	if strings.TrimRight(strings.TrimSpace(env.ArgoCDURL), "/") != argoURL || (clusterURL != "" && env.K8sClusterURL != clusterURL) || (name != "" && env.Name != name) {
		return errx.Conflict("原环境已变化，保留待核验记录")
	}
	return nil
}

func ownDeletion(app *model.Application, until time.Time) error {
	if app.DeletionClaimUntil == nil || !app.DeletionClaimUntil.Equal(until) || !unexpired(app.DeletionClaimUntil) {
		return errx.Conflict("应用删除操作权已变化，请刷新后重试")
	}
	return nil
}

func (r *ApplicationRepository) ReleaseDeletion(ctx context.Context, id string, until time.Time) error {
	return r.db.WithContext(ctx).Model(&model.Application{}).
		Where("id = ? AND deletion_claim_until = ?", id, until).UpdateColumn("deletion_claim_until", nil).Error
}

func (r *ApplicationRepository) FinishDeletion(ctx context.Context, id, token string, until time.Time, audit *model.AuditLog) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if err := ownDeletion(app, until); err != nil {
			return err
		}
		if len(app.DeletionPlan) == 0 || token != DeletionPlanToken(id, app.DeletionPlan) {
			return errx.Conflict("原清理清单已变化，应用未删除")
		}
		targets := make([]model.JSONValue, 0, len(app.DeletionPlan))
		for _, target := range app.DeletionPlan {
			if err := validateDeletionTarget(target); err != nil {
				return err
			}
			if err := checkReceiptEnvironmentTx(tx, target.EnvironmentID, target.Target.ArgoURL, target.Target.ClusterURL, ""); err != nil {
				return err
			}
			if target.TakeoverItemID != "" {
				var item model.TakeoverItem
				if err := tx.Take(&item, "id = ? AND application_id = ?", target.TakeoverItemID, app.ID).Error; err != nil {
					return err
				}
				if !TakeoverDeletionVerified(&item, app.ID, target) {
					return errx.Conflict("请先在原接管任务明细核验 ArgoCD 和 Git 清理结果，应用未删除")
				}
			}
			targets = append(targets, model.JSONValue{"environment_id": target.EnvironmentID, "argo_uid": target.Target.ArgoUID,
				"project": target.Target.Project, "argocd_application": target.Target.Name, "prior_state": target.State})
		}
		if err := recordLifecycleAuditTx(tx, audit, model.PermApplicationsDelete, model.JSONValue{"targets": targets}); err != nil {
			return err
		}
		return deleteApplicationTx(tx, app)
	})
}

func (r *ApplicationRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		app, err := lockApplication(tx, id)
		if err != nil {
			return err
		}
		if err := checkApplicationNotDeleting(app); err != nil {
			return err
		}
		if err := checkApplicationDeleteIdle(tx, app, ""); err != nil {
			return err
		}
		return deleteApplicationTx(tx, app)
	})
}

func deleteApplicationTx(tx *gorm.DB, app *model.Application) error {
	if result := tx.Delete(app); result.Error != nil {
		return result.Error
	} else if result.RowsAffected != 1 {
		return errx.NotFound("应用不存在")
	}
	// 按环境绑定行随应用一并软删：避免孤儿绑定残留（环境占用判定/位置展示引用本表），
	// 也防止应用重建时 (application_id, environment_id) 唯一索引冲突
	if err := tx.Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{}).Error; err != nil {
		return err
	}
	// 按环境构建配置随应用一并软删：避免凭证删除保护被已删应用的构建配置误阻断
	if err := tx.Where("application_id = ?", app.ID).Delete(&model.ApplicationBuildConfig{}).Error; err != nil {
		return err
	}
	// 应用加密业务 Secret 随应用一并软删：避免残留孤儿 application_secrets 记录及同名重建冲突
	if tx.Migrator().HasTable(&model.ApplicationSecret{}) {
		if err := tx.Where("application_id = ?", app.ID).Delete(&model.ApplicationSecret{}).Error; err != nil {
			return err
		}
	}
	if err := tx.Delete(&model.ApplicationMember{}, "application_id = ?", app.ID).Error; err != nil {
		return err
	}
	return tx.Delete(&model.Pipeline{}, "application_id = ?", app.ID).Error
}
