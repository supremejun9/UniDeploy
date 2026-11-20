package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RegisterApplication atomically creates a fresh application and its ownership,
// or reuses an identical active registration. Soft-deleted records stay deleted.
func (r *TakeoverRepository) RegisterApplication(ctx context.Context, itemID string, binding model.TakeoverBinding) (*model.Application, error) {
	var app model.Application
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var item model.TakeoverItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&item, "id = ?", itemID).Error; err != nil {
			return err
		}
		if item.Status != model.TakeoverStatusSuccess {
			return errx.Conflict("仅成功接管的应用可以登记")
		}
		var task model.TakeoverTask
		if err := tx.First(&task, "id = ?", item.TaskID).Error; err != nil {
			return err
		}
		candidate := model.Application{Name: item.AppName, CreatedBy: task.CreatedBy, Takeover: &binding}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&candidate)
		if result.Error != nil {
			return result.Error
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("name = ?", item.AppName).First(&app).Error; err != nil {
			return err
		}
		if app.Takeover == nil || *app.Takeover != binding {
			return errx.Conflict("已有同名应用且配置不同，未覆盖；请人工核对应用归属")
		}
		if result.RowsAffected > 0 {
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
		return tx.Model(&item).Updates(map[string]any{
			"application_id":     app.ID,
			"registration_error": "",
			// 绑定快照：应用毕业清空 takeover 后，批次审计与展示仍依赖 item 自持
			"repo_url":       binding.RepoURL,
			"revision":       binding.Revision,
			"chart_path":     binding.ChartPath,
			"values_path":    binding.ValuesPath,
			"environment_id": binding.EnvironmentID,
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

// GraduateRegistration 归属转移（毕业）单事务：绑定迁 GitOps（含既有 ArgoCD 名）、
// 清 takeover、item 置 graduated_at。行锁后 takeover 判空——并发/重复触发幂等
// 返回 false，不视为错误（自动毕业钩子依赖此语义）。
func (r *TakeoverRepository) GraduateRegistration(ctx context.Context, appID string, gitops model.GitOpsBinding, registryURL string) (bool, error) {
	var graduated bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var app model.Application
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&app, "id = ?", appID).Error; err != nil {
			return err
		}
		if app.Takeover == nil {
			return nil
		}
		graduated = true
		app.GitOps = &gitops
		app.Takeover = nil
		app.RegistryURL = registryURL
		if err := tx.Model(&app).Select("GitOps", "Takeover", "RegistryURL", "UpdatedAt").Updates(&app).Error; err != nil {
			return err
		}
		return tx.Model(&model.TakeoverItem{}).
			Where("application_id = ? AND graduated_at IS NULL", appID).
			Update("graduated_at", time.Now()).Error
	})
	return graduated, err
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
