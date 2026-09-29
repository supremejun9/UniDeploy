package repository

import (
	"context"
	"errors"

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
		return tx.Model(&item).Updates(map[string]any{"application_id": app.ID, "registration_error": ""}).Error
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
