package repository

import (
	"context"
	"errors"
	"time"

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

// FindGitTokenByHost 按私仓 host 查找最新的 git_token 构建凭证（大小写不敏感）。
// S2 凭证中心收敛：源码克隆与分支/Tag 下拉优先复用构建凭证中的 git_token，
// 未命中返回 (nil, nil) 供调用方平滑回退存量 gitlab_repos(purpose=clone)。
func (r *BuildCredentialRepository) FindGitTokenByHost(ctx context.Context, host string) (*model.BuildCredential, error) {
	if host == "" {
		return nil, nil
	}
	var cred model.BuildCredential
	err := r.db.WithContext(ctx).
		Where("type = ? AND LOWER(host) = LOWER(?)", model.BuildCredentialTypeGitToken, host).
		Order("created_at DESC").
		First(&cred).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &cred, nil
}

// CountBoundPipelines 统计绑定该凭证的流水线与 DAG 节点数量（删除前提示用）。
// 联合扫描 pipelines.native_config 与未归档 pipeline_nodes.config 中的 build_credential_ids
// （支持逗号分隔字符串与 JSON 数组两种存储形态），避免误删 DAG buildkit 节点正在引用的凭证；
// Model 驱动以注入软删作用域：应用删除级联软删的流水线不计为绑定
func (r *BuildCredentialRepository) CountBoundPipelines(ctx context.Context, credID string) (int64, error) {
	var pipelineCount int64
	if err := r.db.WithContext(ctx).
		Model(&model.Pipeline{}).
		Where("(',' || COALESCE(native_config->>'build_credential_ids', '') || ',') LIKE ?", "%,"+credID+",%").
		Count(&pipelineCount).Error; err != nil {
		return 0, err
	}
	var dagNodeCount int64
	if err := r.db.WithContext(ctx).
		Model(&model.PipelineNode{}).
		Where("archived = FALSE AND node_type = ?", model.NodeTypeBuildKit).
		Where("EXISTS (SELECT 1 FROM pipelines p WHERE p.id = pipeline_nodes.pipeline_id AND p.deleted_at IS NULL)").
		Where(
			"(jsonb_typeof(config->'build_credential_ids') = 'array' AND jsonb_exists(config->'build_credential_ids', ?::text)) "+
				"OR (jsonb_typeof(config->'build_credential_ids') = 'string' AND (',' || (config->>'build_credential_ids') || ',') LIKE ?)",
			credID, "%,"+credID+",%",
		).
		Count(&dagNodeCount).Error; err != nil {
		return 0, err
	}
	return pipelineCount + dagNodeCount, nil
}

// BuildCredentialPipelineRef 构建凭证被流水线或 DAG buildkit 节点引用的明细。
type BuildCredentialPipelineRef struct {
	PipelineID      string `gorm:"column:pipeline_id"`
	ApplicationID   string `gorm:"column:application_id"`
	ApplicationName string `gorm:"column:application_name"`
	EnvironmentID   string `gorm:"column:environment_id"`
	EnvironmentName string `gorm:"column:environment_name"`
	NodeName        string `gorm:"column:node_name"`
}

// ListBoundPipelinesWithDetails 返回引用指定构建凭证的全部活跃流水线与 DAG 节点明细。
func (r *BuildCredentialRepository) ListBoundPipelinesWithDetails(ctx context.Context, credID string) ([]BuildCredentialPipelineRef, error) {
	var out []BuildCredentialPipelineRef
	var directRows []BuildCredentialPipelineRef
	if err := r.db.WithContext(ctx).
		Table("pipelines p").
		Select("p.id::text AS pipeline_id, p.application_id::text AS application_id, a.name AS application_name, COALESCE(p.environment_id::text, '') AS environment_id, COALESCE(e.name, '') AS environment_name, '' AS node_name").
		Joins("JOIN applications a ON a.id = p.application_id AND a.deleted_at IS NULL").
		Joins("LEFT JOIN environments e ON e.id = p.environment_id AND e.deleted_at IS NULL").
		Where("p.deleted_at IS NULL AND (',' || COALESCE(p.native_config->>'build_credential_ids', '') || ',') LIKE ?", "%,"+credID+",%").
		Order("a.name ASC, e.name ASC").
		Scan(&directRows).Error; err != nil {
		return nil, err
	}
	out = append(out, directRows...)

	var nodeRows []BuildCredentialPipelineRef
	if err := r.db.WithContext(ctx).
		Table("pipeline_nodes n").
		Select("p.id::text AS pipeline_id, p.application_id::text AS application_id, a.name AS application_name, COALESCE(p.environment_id::text, '') AS environment_id, COALESCE(e.name, '') AS environment_name, n.node_name AS node_name").
		Joins("JOIN pipelines p ON p.id = n.pipeline_id AND p.deleted_at IS NULL").
		Joins("JOIN applications a ON a.id = p.application_id AND a.deleted_at IS NULL").
		Joins("LEFT JOIN environments e ON e.id = p.environment_id AND e.deleted_at IS NULL").
		Where("n.archived = FALSE AND n.node_type = ?", model.NodeTypeBuildKit).
		Where(
			"(jsonb_typeof(n.config->'build_credential_ids') = 'array' AND jsonb_exists(n.config->'build_credential_ids', ?::text)) "+
				"OR (jsonb_typeof(n.config->'build_credential_ids') = 'string' AND (',' || (n.config->>'build_credential_ids') || ',') LIKE ?)",
			credID, "%,"+credID+",%",
		).
		Order("a.name ASC, e.name ASC").
		Scan(&nodeRows).Error; err != nil {
		return nil, err
	}
	out = append(out, nodeRows...)
	return out, nil
}

// ListExpiring 返回已过期或在 cutoff 之前到期的构建凭证。
func (r *BuildCredentialRepository) ListExpiring(ctx context.Context, cutoff time.Time) ([]model.BuildCredential, error) {
	var creds []model.BuildCredential
	err := r.db.WithContext(ctx).
		Where("expires_at IS NOT NULL AND expires_at <= ?", cutoff).
		Order("expires_at ASC").
		Find(&creds).Error
	return creds, err
}
