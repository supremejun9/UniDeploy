package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type EnvironmentListFilter struct {
	IsActive *bool
}

type EnvironmentRepository struct {
	db *gorm.DB
}

func NewEnvironmentRepository(db *gorm.DB) *EnvironmentRepository {
	return &EnvironmentRepository{db: db}
}

func (r *EnvironmentRepository) List(ctx context.Context, filter EnvironmentListFilter) ([]model.Environment, error) {
	query := r.db.WithContext(ctx).Model(&model.Environment{})
	if filter.IsActive != nil {
		query = query.Where("is_active = ?", *filter.IsActive)
	}
	var envs []model.Environment
	if err := query.Order("sort_order ASC, created_at ASC").Find(&envs).Error; err != nil {
		return nil, err
	}
	return envs, nil
}

func (r *EnvironmentRepository) FindByID(ctx context.Context, id string) (*model.Environment, error) {
	var env model.Environment
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrEnvironmentNotFound
		}
		return nil, err
	}
	return &env, nil
}

// FindByIDs 批量按 ID 查询环境，避免并发路径中 N+1 查库或持锁查库。
func (r *EnvironmentRepository) FindByIDs(ctx context.Context, ids []string) ([]model.Environment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var envs []model.Environment
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&envs).Error; err != nil {
		return nil, err
	}
	return envs, nil
}

func (r *EnvironmentRepository) FindByName(ctx context.Context, name string) (*model.Environment, error) {
	var env model.Environment
	if err := r.db.WithContext(ctx).Where("name = ?", name).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrEnvironmentNotFound
		}
		return nil, err
	}
	return &env, nil
}

func (r *EnvironmentRepository) Create(ctx context.Context, env *model.Environment) error {
	return r.db.WithContext(ctx).Create(env).Error
}

func (r *EnvironmentRepository) Update(ctx context.Context, env *model.Environment) error {
	return r.db.WithContext(ctx).Model(env).
		Select(
			"name", "env_type", "host_tags", "build_env_id",
			"k8s_cluster_url", "k8s_kubeconfig",
			"argocd_url", "argocd_token", "argocd_destination_server", "argocd_project",
			"gitops_repo_id", "gitops_branch", "registry_url", "is_active",
			"require_approval", "default_approvers", "approval_steps_config", "rollback_require_approval", "is_production",
			"default_registry_credential_id", "default_registry_project", "default_namespace", "default_pipeline_template_id",
			"sort_order", "promote_from_env_id", "allow_create_namespace", "allow_pod_exec",
			"is_frozen", "freeze_reason", "allowed_deploy_roles", "require_promoted_artifact", "kubeconfig_expires_at",
			"updated_at",
		).
		Updates(env).Error
}

func (r *EnvironmentRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Environment{}, "id = ?", id).Error
}

// checkEnvironmentReferencesTx 在给定事务内校验环境是否存在在途部署、接管绑定、GitOps 绑定或关联流水线
func checkEnvironmentReferencesTx(tx *gorm.DB, id string, action string) error {
	var activeDeploys int64
	if err := tx.Model(&model.DeploymentRecord{}).
		Where("environment_id = ? AND status IN ?", id, ActiveDeploymentStatuses()).
		Count(&activeDeploys).Error; err != nil {
		return err
	}
	if activeDeploys > 0 {
		return errx.Conflict(fmt.Sprintf("环境存在 %d 条在途部署（待审批/执行中），请先取消或等待完成后再%s", activeDeploys, action))
	}

	var gitopsApps []model.Application
	if err := tx.Select("name").
		Where("id IN (SELECT application_id FROM application_gitops_bindings WHERE environment_id = ? AND deleted_at IS NULL)", id).
		Find(&gitopsApps).Error; err != nil {
		return err
	}
	if len(gitopsApps) > 0 {
		names := make([]string, 0, len(gitopsApps))
		for _, a := range gitopsApps {
			names = append(names, a.Name)
		}
		if len(names) > 5 {
			names = append(names[:5], "…")
		}
		return errx.Conflict(fmt.Sprintf("环境存在 %d 个 GitOps 绑定应用（%s），请先解绑或迁移这些应用后再%s", len(gitopsApps), strings.Join(names, "、"), action))
	}

	// 其他未删除的关联应用（如已部署至该环境的活跃应用、或存在按环境构建配置的应用）；
	// 已软删除应用的历史部署记录不阻断环境删除
	subqueries := []string{
		"SELECT DISTINCT application_id FROM deployment_records WHERE environment_id = ?",
	}
	args := []any{id}
	if tx.Migrator().HasTable(&model.ApplicationBuildConfig{}) {
		subqueries = append(subqueries, "SELECT DISTINCT application_id FROM application_build_configs WHERE environment_id = ? AND deleted_at IS NULL")
		args = append(args, id)
	}
	var relatedApps []model.Application
	if err := tx.Select("name").
		Where("id IN ("+strings.Join(subqueries, " UNION ")+")", args...).
		Find(&relatedApps).Error; err != nil {
		return err
	}
	if len(relatedApps) > 0 {
		names := make([]string, 0, len(relatedApps))
		for _, a := range relatedApps {
			names = append(names, a.Name)
		}
		if len(names) > 5 {
			names = append(names[:5], "…")
		}
		return errx.Conflict(fmt.Sprintf("环境存在 %d 个关联应用（%s），请先删除或迁移这些应用后再%s", len(relatedApps), strings.Join(names, "、"), action))
	}

	var pipelineCount int64
	if err := tx.Model(&model.Pipeline{}).
		Where("environment_id = ?", id).
		Count(&pipelineCount).Error; err != nil {
		return err
	}
	if pipelineCount > 0 {
		return errx.Conflict(fmt.Sprintf("环境存在 %d 条关联流水线，请先删除或调整相关流水线后再%s", pipelineCount, action))
	}
	return nil
}

// CheckRenameAllowed 校验环境重命名前置条件：存在绑定应用、关联流水线或在途部署时禁止改名，
// 避免 ArgoCD 应用名（<app>-<env>）、GitOps 目录路径（apps/<env>/<app>）与历史快照失配
func (r *EnvironmentRepository) CheckRenameAllowed(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var env model.Environment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&env, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.NotFound("环境不存在")
			}
			return err
		}
		return checkEnvironmentReferencesTx(tx, id, "重命名")
	})
}

// DeleteGuarded 在单事务内锁定环境行并执行全部前置引用校验（在途部署/接管应用/GitOps 绑定/流水线），
// 通过后同事务软删环境，消除检查与删除之间的 TOCTOU 窗口
func (r *EnvironmentRepository) DeleteGuarded(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var env model.Environment
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&env, "id = ?", id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.NotFound("环境不存在")
			}
			return err
		}
		if err := checkEnvironmentReferencesTx(tx, id, "删除"); err != nil {
			return err
		}
		return tx.Delete(&env).Error
	})
}

func (r *EnvironmentRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.Environment{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// UpdateConnectionStatus 持久化连通性测试结果（仪表盘复用）
func (r *EnvironmentRepository) UpdateConnectionStatus(ctx context.Context, id string, status string, at *time.Time) error {
	return r.db.WithContext(ctx).Model(&model.Environment{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"last_connection_status": status,
			"last_connection_at":     at,
			"updated_at":             time.Now(),
		}).Error
}

// ListExpiringKubeconfigs 返回 Kubeconfig 已过期或在 cutoff 之前到期的活跃环境。
func (r *EnvironmentRepository) ListExpiringKubeconfigs(ctx context.Context, cutoff time.Time) ([]model.Environment, error) {
	var envs []model.Environment
	err := r.db.WithContext(ctx).
		Where("kubeconfig_expires_at IS NOT NULL AND kubeconfig_expires_at <= ?", cutoff).
		Order("kubeconfig_expires_at ASC").
		Find(&envs).Error
	return envs, err
}

// ListByDefaultCredential 返回将指定镜像凭证设为默认凭证的活跃环境。
func (r *EnvironmentRepository) ListByDefaultCredential(ctx context.Context, credentialID string) ([]model.Environment, error) {
	var envs []model.Environment
	err := r.db.WithContext(ctx).
		Where("default_registry_credential_id = ?", credentialID).
		Order("sort_order ASC, name ASC").
		Find(&envs).Error
	return envs, err
}

// ListByGitOpsRepoID 返回绑定了指定 GitLab 配置仓的环境列表。
func (r *EnvironmentRepository) ListByGitOpsRepoID(ctx context.Context, repoID string) ([]model.Environment, error) {
	var envs []model.Environment
	err := r.db.WithContext(ctx).
		Where("gitops_repo_id = ?", repoID).
		Order("sort_order ASC, name ASC").
		Find(&envs).Error
	return envs, err
}
