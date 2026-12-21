package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// ApplicationMemberView 应用成员列表项（附用户名供前端展示）
type ApplicationMemberView struct {
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// ApplicationMemberRepository 应用成员归属表访问。
// 全部查询经 GORM 软删过滤：成员记录被软删即视为无归属
type ApplicationMemberRepository struct {
	db *gorm.DB
}

func NewApplicationMemberRepository(db *gorm.DB) *ApplicationMemberRepository {
	return &ApplicationMemberRepository{db: db}
}

// IsMember 判断用户是否为应用成员（软删记录不算）
func (r *ApplicationMemberRepository) IsMember(ctx context.Context, applicationID string, userID string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.ApplicationMember{}).
		Where("application_id = ? AND user_id = ?", applicationID, userID).
		Count(&n).Error
	return n > 0, err
}

// RoleOf 返回用户在应用内的成员角色；非成员时 ok=false
func (r *ApplicationMemberRepository) RoleOf(ctx context.Context, applicationID string, userID string) (string, bool, error) {
	var m model.ApplicationMember
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND user_id = ?", applicationID, userID).
		First(&m).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return m.Role, true, nil
}

// ListByUser 返回用户参与的全部应用成员记录
func (r *ApplicationMemberRepository) ListByUser(ctx context.Context, userID string) ([]model.ApplicationMember, error) {
	var members []model.ApplicationMember
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Find(&members).Error
	return members, err
}

// ListByApplication 返回应用成员列表（JOIN 活跃 users 取用户名，过滤已软删用户）
func (r *ApplicationMemberRepository) ListByApplication(ctx context.Context, applicationID string) ([]ApplicationMemberView, error) {
	var members []ApplicationMemberView
	err := r.db.WithContext(ctx).Model(&model.ApplicationMember{}).
		Select("application_members.user_id, users.username, application_members.role, application_members.created_at").
		Joins("JOIN users ON users.id = application_members.user_id AND users.deleted_at IS NULL").
		Where("application_members.application_id = ?", applicationID).
		Order("application_members.created_at ASC").
		Scan(&members).Error
	return members, err
}

// Add 添加（或恢复被软删的）成员记录；role 由调用方校验
func (r *ApplicationMemberRepository) Add(ctx context.Context, applicationID string, userID string, role string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardApplicationNotDeleting(tx, applicationID); err != nil {
			return err
		}
		var existing model.ApplicationMember
		err := tx.Unscoped().Take(&existing, "application_id = ? AND user_id = ?", applicationID, userID).Error
		if err == nil {
			return tx.Unscoped().Model(&existing).Updates(map[string]any{"role": role, "deleted_at": nil}).Error
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return tx.Create(&model.ApplicationMember{ApplicationID: applicationID, UserID: userID, Role: role}).Error
	})
}

// Remove 移除成员（软删，保留历史审计线索）；记录不存在时静默成功
func (r *ApplicationMemberRepository) Remove(ctx context.Context, applicationID string, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardApplicationNotDeleting(tx, applicationID); err != nil {
			return err
		}
		return tx.Delete(&model.ApplicationMember{}, "application_id = ? AND user_id = ?", applicationID, userID).Error
	})
}

// DeleteByApplication 按应用软删全部成员（应用删除级联）
func (r *ApplicationMemberRepository) DeleteByApplication(ctx context.Context, applicationID string) error {
	return r.db.WithContext(ctx).Delete(&model.ApplicationMember{}, "application_id = ?", applicationID).Error
}
