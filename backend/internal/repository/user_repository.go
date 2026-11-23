package repository

import (
	"context"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type UserRepository struct {
	db *gorm.DB
}

func NewUserRepository(db *gorm.DB) *UserRepository {
	return &UserRepository{db: db}
}

func (r *UserRepository) FindByUsername(ctx context.Context, username string) (*model.User, error) {
	var u model.User
	if err := r.db.WithContext(ctx).Where("username = ?", username).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *UserRepository) FindByID(ctx context.Context, id string) (*model.User, error) {
	var u model.User
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// ExistsByID 判断用户 ID 是否存在（未删除），供成员添加前的目标用户校验
func (r *UserRepository) ExistsByID(ctx context.Context, id string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Count(&n).Error
	return n > 0, err
}

func (r *UserRepository) Create(ctx context.Context, u *model.User) error {
	return r.db.WithContext(ctx).Create(u).Error
}

func (r *UserRepository) UpdateEmail(ctx context.Context, id, email string) error {
	return r.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", id).Update("email", email).Error
}

// UpdateCredentials 更新密码哈希并写入新的 Token 版本（旧 Token 全部吊销）
func (r *UserRepository) UpdateCredentials(ctx context.Context, id string, passwordHash string, tokenVersion int) error {
	return r.db.WithContext(ctx).Model(&model.User{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"password_hash": passwordHash,
			"token_version": tokenVersion,
			"updated_at":    time.Now(),
		}).Error
}

func (r *UserRepository) Count(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.User{}).Count(&n).Error
	return n, err
}

type UserListFilter struct {
	Role string
}

func (r *UserRepository) List(ctx context.Context, filter UserListFilter) ([]model.User, error) {
	query := r.db.WithContext(ctx).Model(&model.User{})
	if filter.Role != "" {
		query = query.Where("role = ?", filter.Role)
	}
	var users []model.User
	err := query.Order("created_at DESC").Find(&users).Error
	return users, err
}

func (r *UserRepository) ExistsByName(ctx context.Context, username string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.User{}).Where("username = ?", username)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// Delete 删除用户（软删除）并在同一事务清理 SSO 身份绑定：
// 软删不触发 user_identities 的 ON DELETE CASCADE，残留绑定会让该 subject
// 永久 403 且无法重新绑定到其他账号（唯一索引仍占用）
func (r *UserRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.User{}, "id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&model.UserIdentity{}).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", id).Delete(&model.UserRole{}).Error
	})
}
