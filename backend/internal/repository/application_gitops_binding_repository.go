package repository

import (
	"context"
	"errors"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

// ApplicationGitOpsBindingRepository 应用×环境 GitOps 绑定的持久化，镜像
// ApplicationBuildConfigRepository 的按环境模式。
type ApplicationGitOpsBindingRepository struct {
	db *gorm.DB
}

func NewApplicationGitOpsBindingRepository(db *gorm.DB) *ApplicationGitOpsBindingRepository {
	return &ApplicationGitOpsBindingRepository{db: db}
}

// Find 按（应用×环境）取绑定（v2.0 唯一权威事实源）；无行返回 (nil, nil)。
func (r *ApplicationGitOpsBindingRepository) Find(ctx context.Context, applicationID, environmentID string) (*model.ApplicationGitOpsBinding, error) {
	var row model.ApplicationGitOpsBinding
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ?", applicationID, environmentID).
		First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &row, nil
}

// ListByApp 列出应用全部未软删绑定（按环境升序），清理链路遍历用
func (r *ApplicationGitOpsBindingRepository) ListByApp(ctx context.Context, applicationID string) ([]model.ApplicationGitOpsBinding, error) {
	var rows []model.ApplicationGitOpsBinding
	err := r.db.WithContext(ctx).
		Where("application_id = ?", applicationID).
		Order("environment_id ASC").
		Find(&rows).Error
	return rows, err
}

// ListByAppIDs 批量取多个应用的绑定，供扫描占用判定一次性加载（避免 N+1）
func (r *ApplicationGitOpsBindingRepository) ListByAppIDs(ctx context.Context, applicationIDs []string) ([]model.ApplicationGitOpsBinding, error) {
	if len(applicationIDs) == 0 {
		return nil, nil
	}
	var rows []model.ApplicationGitOpsBinding
	err := r.db.WithContext(ctx).
		Where("application_id IN ?", applicationIDs).
		Find(&rows).Error
	return rows, err
}

// FindByEnvironment 列出落在该环境的「按环境绑定行」（不含 applications.gitops 主绑定）。
// 环境删除前置校验的完整口径请用 ApplicationRepository.FindGitOpsByEnvironment
// （SQL 子查询已 UNION 主绑定 + 本表）；本方法主要供位置 SQL / 绑定遍历等只关心
// 多绑定行的调用方使用。
func (r *ApplicationGitOpsBindingRepository) FindByEnvironment(ctx context.Context, environmentID string) ([]model.ApplicationGitOpsBinding, error) {
	var rows []model.ApplicationGitOpsBinding
	err := r.db.WithContext(ctx).
		Where("environment_id = ?", environmentID).
		Find(&rows).Error
	return rows, err
}

// ListRepoURLs 全量绑定的部署仓地址（GitLab 模板仓删除保护用；绑定行数有限，
// URL 归一化比较在 service 层做，SQL 端做 trim 不可移植）
func (r *ApplicationGitOpsBindingRepository) ListRepoURLs(ctx context.Context) ([]string, error) {
	var urls []string
	err := r.db.WithContext(ctx).
		Model(&model.ApplicationGitOpsBinding{}).
		Distinct("repo_url").
		Pluck("repo_url", &urls).Error
	return urls, err
}

// Save 按（应用×环境）upsert：存在覆盖全字段，不存在创建。非事务路径用（如初始化主绑定）。
func (r *ApplicationGitOpsBindingRepository) Save(ctx context.Context, row *model.ApplicationGitOpsBinding) error {
	existing, err := r.Find(ctx, row.ApplicationID, row.EnvironmentID)
	if err != nil {
		return err
	}
	return r.SaveWithExisting(ctx, row, existing)
}

// SaveWithExisting 调用方已读当前行时直接 upsert，避免一次重复 Find
func (r *ApplicationGitOpsBindingRepository) SaveWithExisting(ctx context.Context, row, existing *model.ApplicationGitOpsBinding) error {
	if existing == nil {
		return r.db.WithContext(ctx).Create(row).Error
	}
	row.ID = existing.ID
	row.CreatedAt = existing.CreatedAt
	return r.db.WithContext(ctx).Save(row).Error
}

// ListAllActive 返回全量未软删且所属应用/环境均活跃的绑定行（跨环境共享 ArgoCD / 同集群冲突防撞校验用）。
func (r *ApplicationGitOpsBindingRepository) ListAllActive(ctx context.Context) ([]model.ApplicationGitOpsBinding, error) {
	var rows []model.ApplicationGitOpsBinding
	err := r.db.WithContext(ctx).
		Table("application_gitops_bindings").
		Select("application_gitops_bindings.*").
		Joins("JOIN applications a ON a.id = application_gitops_bindings.application_id AND a.deleted_at IS NULL").
		Joins("JOIN environments e ON e.id = application_gitops_bindings.environment_id AND e.deleted_at IS NULL").
		Where("application_gitops_bindings.deleted_at IS NULL").
		Find(&rows).Error
	return rows, err
}

// DeleteByAppAndEnv 软删除应用在单个环境的 GitOps 绑定（单环境解绑或导入回滚用）。
func (r *ApplicationGitOpsBindingRepository) DeleteByAppAndEnv(ctx context.Context, applicationID, environmentID string) error {
	return r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ?", applicationID, environmentID).
		Delete(&model.ApplicationGitOpsBinding{}).Error
}

// DeleteByAppAndEnvTx 在事务内软删除单个环境的 GitOps 绑定。
func (r *ApplicationGitOpsBindingRepository) DeleteByAppAndEnvTx(ctx context.Context, tx *gorm.DB, applicationID, environmentID string) error {
	return tx.WithContext(ctx).
		Where("application_id = ? AND environment_id = ?", applicationID, environmentID).
		Delete(&model.ApplicationGitOpsBinding{}).Error
}

// UpdateLastSyncedCommitSHA 更新外部 Git 变更游标（不触发全字段覆盖，避免与并发配置更新冲突）。
func (r *ApplicationGitOpsBindingRepository) UpdateLastSyncedCommitSHA(ctx context.Context, bindingID, sha string) error {
	return r.db.WithContext(ctx).Model(&model.ApplicationGitOpsBinding{}).
		Where("id = ?", bindingID).
		Update("last_synced_commit_sha", sha).Error
}

// UpdateLastNonzeroReplicas 更新停机休眠前的非零副本数快照。
func (r *ApplicationGitOpsBindingRepository) UpdateLastNonzeroReplicas(ctx context.Context, bindingID string, replicas int) error {
	if replicas <= 0 {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.ApplicationGitOpsBinding{}).
		Where("id = ?", bindingID).
		Update("last_nonzero_replicas", replicas).Error
}

// GitOpsBindingAppEnvRef 活跃 GitOps 绑定及其应用/环境名称（凭证/GitLab 仓引用反查用）。
type GitOpsBindingAppEnvRef struct {
	BindingID       string `gorm:"column:binding_id"`
	ApplicationID   string `gorm:"column:application_id"`
	ApplicationName string `gorm:"column:application_name"`
	EnvironmentID   string `gorm:"column:environment_id"`
	EnvironmentName string `gorm:"column:environment_name"`
	Namespace       string `gorm:"column:namespace"`
	RepoURL         string `gorm:"column:repo_url"`
	KustomizePath   string `gorm:"column:kustomize_path"`
}

// ListActiveWithAppEnv 返回全部活跃绑定的应用/环境/仓库信息。
func (r *ApplicationGitOpsBindingRepository) ListActiveWithAppEnv(ctx context.Context) ([]GitOpsBindingAppEnvRef, error) {
	var rows []GitOpsBindingAppEnvRef
	err := r.db.WithContext(ctx).
		Table("application_gitops_bindings b").
		Select("b.id::text AS binding_id, b.application_id::text AS application_id, a.name AS application_name, b.environment_id::text AS environment_id, e.name AS environment_name, b.namespace, b.repo_url, b.kustomize_path").
		Joins("JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL").
		Joins("JOIN environments e ON e.id = b.environment_id AND e.deleted_at IS NULL").
		Where("b.deleted_at IS NULL").
		Order("a.name ASC, e.sort_order ASC, e.name ASC").
		Scan(&rows).Error
	return rows, err
}

// UpsertTx 在给定事务内 upsert（新建/接入环境/存量导入同事务原子登记绑定行）。
func (r *ApplicationGitOpsBindingRepository) UpsertTx(ctx context.Context, tx *gorm.DB, row *model.ApplicationGitOpsBinding) error {
	var existing model.ApplicationGitOpsBinding
	err := tx.WithContext(ctx).
		Where("application_id = ? AND environment_id = ?", row.ApplicationID, row.EnvironmentID).
		First(&existing).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tx.WithContext(ctx).Create(row).Error
	}
	row.ID = existing.ID
	row.CreatedAt = existing.CreatedAt
	return tx.WithContext(ctx).Save(row).Error
}
