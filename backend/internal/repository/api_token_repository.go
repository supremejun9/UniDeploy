package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// APITokenRepository 个人 API Token 存储（R21）
type APITokenRepository struct {
	db *gorm.DB
}

func NewAPITokenRepository(db *gorm.DB) *APITokenRepository {
	return &APITokenRepository{db: db}
}

func (r *APITokenRepository) Create(ctx context.Context, token *model.APIToken) error {
	return r.db.WithContext(ctx).Create(token).Error
}

// ListByUser 用户自己的 token 列表（按创建时间倒序）
func (r *APITokenRepository) ListByUser(ctx context.Context, userID string) ([]model.APIToken, error) {
	tokens := make([]model.APIToken, 0, 8)
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC").
		Find(&tokens).Error
	return tokens, err
}

// FindByHash 认证路径按哈希查 token（idx_api_tokens_hash）
func (r *APITokenRepository) FindByHash(ctx context.Context, hash string) (*model.APIToken, error) {
	var token model.APIToken
	if err := r.db.WithContext(ctx).
		Where("token_hash = ?", hash).
		First(&token).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrAPITokenNotFound
		}
		return nil, err
	}
	return &token, nil
}

// Delete 软删 token（仅本人；删除后唯一索引释放，同名 token 可重建）
func (r *APITokenRepository) Delete(ctx context.Context, id string, userID string) error {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&model.APIToken{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return model.ErrAPITokenNotFound
	}
	return nil
}

// TouchUsed 更新 last_used_at（认证路径每次调用；单行主键 UPDATE）
func (r *APITokenRepository) TouchUsed(ctx context.Context, id string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&model.APIToken{}).
		Where("id = ?", id).
		Update("last_used_at", at).Error
}
