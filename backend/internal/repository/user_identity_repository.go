package repository

import (
	"context"
	"strings"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// 外部身份绑定的唯一索引名（migrations/0051 与 AutoMigrate 同名），唯一冲突按名判定
const (
	idxIdentityIssuerSubject = "uk_user_identities_issuer_subject"
	idxIdentityUserIssuer    = "uk_user_identities_user_issuer"
	idxUsersUsernameActive   = "idx_users_username_active"
)

// IsIdentitySubjectTaken 写入错误是否由 (issuer, subject) 已绑定其他账号触发
func IsIdentitySubjectTaken(err error) bool {
	return err != nil && strings.Contains(err.Error(), idxIdentityIssuerSubject)
}

// IsIdentityUserBound 写入错误是否由该账号已绑定本 issuer 触发
func IsIdentityUserBound(err error) bool {
	return err != nil && strings.Contains(err.Error(), idxIdentityUserIssuer)
}

// IsDuplicateUsername 写入错误是否由未删除用户同名唯一索引触发
func IsDuplicateUsername(err error) bool {
	return err != nil && strings.Contains(err.Error(), idxUsersUsernameActive)
}

// FindIdentity 按 (issuer, subject) 查外部身份绑定
func (r *UserRepository) FindIdentity(ctx context.Context, issuer, subject string) (*model.UserIdentity, error) {
	var ident model.UserIdentity
	if err := r.db.WithContext(ctx).
		Where("issuer = ? AND subject = ?", issuer, subject).
		First(&ident).Error; err != nil {
		return nil, err
	}
	return &ident, nil
}

// FindIdentityByUser 查账号在指定 issuer 下的绑定
func (r *UserRepository) FindIdentityByUser(ctx context.Context, userID, issuer string) (*model.UserIdentity, error) {
	var ident model.UserIdentity
	if err := r.db.WithContext(ctx).
		Where("user_id = ? AND issuer = ?", userID, issuer).
		First(&ident).Error; err != nil {
		return nil, err
	}
	return &ident, nil
}

// CreateWithIdentity 同一事务内创建账号与外部身份绑定（OAuth2 JIT 开通）：
// 任一唯一约束冲突整体回滚，不留无绑定的孤儿账号
func (r *UserRepository) CreateWithIdentity(ctx context.Context, u *model.User, ident *model.UserIdentity) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(u).Error; err != nil {
			return err
		}
		ident.UserID = u.ID
		return tx.Create(ident).Error
	})
}

// CreateIdentity 为已有账号写入外部身份绑定（管理员绑定）
func (r *UserRepository) CreateIdentity(ctx context.Context, ident *model.UserIdentity) error {
	return r.db.WithContext(ctx).Create(ident).Error
}

// DeleteIdentityAndRevoke 删除绑定并在同一事务递增 token_version：
// 解绑（绑错/身份可疑）必须同时吊销该账号全部已签发 JWT，否则已持有
// 合法会话的一方不受解绑影响，止损失效。返回 (删除绑定行数, 新 token_version)
func (r *UserRepository) DeleteIdentityAndRevoke(ctx context.Context, userID, issuer string) (int64, int, error) {
	var deleted int64
	var newVersion int
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Where("user_id = ? AND issuer = ?", userID, issuer).Delete(&model.UserIdentity{})
		if result.Error != nil {
			return result.Error
		}
		deleted = result.RowsAffected
		if deleted == 0 {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Model(&model.User{}).Where("id = ?", userID).
			UpdateColumn("token_version", gorm.Expr("token_version + 1")).Error; err != nil {
			return err
		}
		return tx.Raw("SELECT token_version FROM users WHERE id = ?", userID).Scan(&newVersion).Error
	})
	return deleted, newVersion, err
}
