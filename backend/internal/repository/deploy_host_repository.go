package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type DeployHostRepository struct {
	db *gorm.DB
}

func NewDeployHostRepository(db *gorm.DB) *DeployHostRepository {
	return &DeployHostRepository{db: db}
}

// deployHostSummaryColumns 不含密码/私钥列的投影，供下拉选项与标签匹配跳过 AfterFind AES 解密开销。
var deployHostSummaryColumns = []string{
	"id", "name", "host", "port", "username", "auth_type", "known_hosts",
	"tags", "remarks", "last_connection_status", "last_connection_at",
	"created_by", "created_at", "updated_at",
}

func (r *DeployHostRepository) List(ctx context.Context) ([]model.DeployHost, error) {
	var hosts []model.DeployHost
	if err := r.db.WithContext(ctx).Order("created_at DESC").Find(&hosts).Error; err != nil {
		return nil, err
	}
	return hosts, nil
}

// ListSummary 返回不含 SSH 凭证的轻量主机列表（避免非连接路径批量执行 AES-GCM 解密）。
func (r *DeployHostRepository) ListSummary(ctx context.Context) ([]model.DeployHost, error) {
	var hosts []model.DeployHost
	if err := r.db.WithContext(ctx).Select(deployHostSummaryColumns).Order("created_at DESC").Find(&hosts).Error; err != nil {
		return nil, err
	}
	return hosts, nil
}

func (r *DeployHostRepository) FindByID(ctx context.Context, id string) (*model.DeployHost, error) {
	var host model.DeployHost
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&host).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrDeployHostNotFound
		}
		return nil, err
	}
	return &host, nil
}

func (r *DeployHostRepository) FindByIDs(ctx context.Context, ids []string) ([]model.DeployHost, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var hosts []model.DeployHost
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&hosts).Error; err != nil {
		return nil, err
	}
	return hosts, nil
}

// FindByIDsSummary 按 ID 批量查询不含 SSH 凭证的轻量主机实体（供节点保存校验等无需连 SSH 的路径）。
func (r *DeployHostRepository) FindByIDsSummary(ctx context.Context, ids []string) ([]model.DeployHost, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var hosts []model.DeployHost
	if err := r.db.WithContext(ctx).Select(deployHostSummaryColumns).Where("id IN ?", ids).Find(&hosts).Error; err != nil {
		return nil, err
	}
	return hosts, nil
}

func (r *DeployHostRepository) Create(ctx context.Context, host *model.DeployHost) error {
	return r.db.WithContext(ctx).Create(host).Error
}

func (r *DeployHostRepository) Update(ctx context.Context, host *model.DeployHost) error {
	return r.db.WithContext(ctx).Save(host).Error
}

func (r *DeployHostRepository) Delete(ctx context.Context, id string) error {
	res := r.db.WithContext(ctx).Delete(&model.DeployHost{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return model.ErrDeployHostNotFound
	}
	return nil
}

func (r *DeployHostRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	q := r.db.WithContext(ctx).Model(&model.DeployHost{}).Where("name = ?", name)
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err := q.Count(&n).Error
	return n > 0, err
}

func (r *DeployHostRepository) UpdateConnectionStatus(ctx context.Context, id, status string, at *time.Time) error {
	return r.db.WithContext(ctx).Model(&model.DeployHost{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"last_connection_status": status,
			"last_connection_at":     at,
		}).Error
}

// CountReferencingNodes 统计仍引用该主机的未归档 ssh_deploy 节点数（删除前保护）
func (r *DeployHostRepository) CountReferencingNodes(ctx context.Context, hostID string) (int64, error) {
	var n int64
	// 查未归档且所属流水线未软删的 ssh_deploy 节点，config->'host_ids' 包含该 UUID
	err := r.db.WithContext(ctx).
		Table("pipeline_nodes AS pn").
		Joins("JOIN pipelines p ON p.id = pn.pipeline_id AND p.deleted_at IS NULL").
		Where("pn.archived = FALSE AND pn.node_type = ?", model.NodeTypeSSHDeploy).
		Where("pn.config->'host_ids' @> ?::jsonb", `["`+hostID+`"]`).
		Count(&n).Error
	return n, err
}
