package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type BuildCredentialRepository struct {
	db *gorm.DB
}

func NewBuildCredentialRepository(db *gorm.DB) *BuildCredentialRepository {
	return &BuildCredentialRepository{db: db}
}

// List 返回全部构建凭证（按创建时间倒序，Secret 经 AfterFind 解密）
func (r *BuildCredentialRepository) List(ctx context.Context) ([]model.BuildCredential, error) {
	var creds []model.BuildCredential
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&creds).Error; err != nil {
		return nil, err
	}
	return creds, nil
}

// FindByID 单条查询；未软删记录不存在时返回 model.ErrBuildCredentialNotFound
func (r *BuildCredentialRepository) FindByID(ctx context.Context, id string) (*model.BuildCredential, error) {
	var cred model.BuildCredential
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&cred).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrBuildCredentialNotFound
		}
		return nil, err
	}
	return &cred, nil
}

// FindByIDs 按主键批量查询（流水线绑定的 build_credential_ids 解析用）；
// 返回顺序不保证与入参一致，部分命中不报错（调用方按需校验数量）
func (r *BuildCredentialRepository) FindByIDs(ctx context.Context, ids []string) ([]model.BuildCredential, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var creds []model.BuildCredential
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&creds).Error; err != nil {
		return nil, err
	}
	return creds, nil
}

func (r *BuildCredentialRepository) Create(ctx context.Context, cred *model.BuildCredential) error {
	return r.db.WithContext(ctx).Create(cred).Error
}

func (r *BuildCredentialRepository) Update(ctx context.Context, cred *model.BuildCredential) error {
	return r.db.WithContext(ctx).Save(cred).Error
}

func (r *BuildCredentialRepository) Delete(ctx context.Context, id string) error {
	result := r.db.WithContext(ctx).Delete(&model.BuildCredential{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return model.ErrBuildCredentialNotFound
	}
	return nil
}

func (r *BuildCredentialRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.BuildCredential{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// CountBoundPipelines 统计绑定该凭证的流水线数量（删除前提示用）。
// build_credential_ids 为逗号分隔字符串（ParamMap 值仅支持 string），
// 两侧补逗号后精确匹配，规避子串误报（UUID 不含逗号，边界安全）；
// Model 驱动以注入软删作用域：应用删除级联软删的流水线不计为绑定
func (r *BuildCredentialRepository) CountBoundPipelines(ctx context.Context, credID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&model.Pipeline{}).
		Where("(',' || COALESCE(native_config->>'build_credential_ids', '') || ',') LIKE ?", "%,"+credID+",%").
		Count(&n).Error
	return n, err
}
