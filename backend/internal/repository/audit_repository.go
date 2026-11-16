package repository

import (
	"context"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AuditRepository 审计日志数据访问：审计中间件写入，管理页查询/导出
type AuditRepository struct {
	db *gorm.DB
}

func NewAuditRepository(db *gorm.DB) *AuditRepository {
	return &AuditRepository{db: db}
}

func (r *AuditRepository) Create(ctx context.Context, entry *model.AuditLog) error {
	return r.db.WithContext(ctx).Create(entry).Error
}

// CreateIdempotent 按主键幂等写入：发件箱重投时同 ID 行已存在则静默跳过
// （生产就绪第 15 项：投递「至少一次」语义下不产生重复可见审计）
func (r *AuditRepository) CreateIdempotent(ctx context.Context, entry *model.AuditLog) error {
	return r.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true}).
		Create(entry).Error
}

type AuditListFilter struct {
	Actor        string
	Action       string
	ResourceType string
	StartTime    *time.Time
	EndTime      *time.Time
	Page         int
	PageSize     int
}

type AuditListResult struct {
	Items    []model.AuditLog `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

func (r *AuditRepository) List(ctx context.Context, filter AuditListFilter) (*AuditListResult, error) {
	filter.Page = ClampPage(filter.Page)
	filter.PageSize = ClampPageSize(filter.PageSize, 20, 200)
	query := r.db.WithContext(ctx).Model(&model.AuditLog{})
	if filter.Actor != "" {
		query = query.Where("actor_username = ?", filter.Actor)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	if filter.ResourceType != "" {
		query = query.Where("resource_type = ?", filter.ResourceType)
	}
	if filter.StartTime != nil {
		query = query.Where("created_at >= ?", filter.StartTime)
	}
	if filter.EndTime != nil {
		query = query.Where("created_at <= ?", filter.EndTime)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.AuditLog
	if err := query.
		Order("created_at DESC").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	return &AuditListResult{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// ExportBatch 导出用游标分批拉取（R14 流式导出）：按 created_at DESC, id DESC 排序，
// afterCursor 为上一批最后一条记录的 (created_at, id) 游标；limit 单批行数（调用方按 500 批次循环）。
// 键集分页替代一次性全量载入，10 万行导出不再整块占用内存
func (r *AuditRepository) ExportBatch(ctx context.Context, afterCursor *time.Time, afterID string, limit int) ([]model.AuditLog, error) {
	if limit <= 0 {
		limit = 500
	}
	query := r.db.WithContext(ctx).Model(&model.AuditLog{}).
		Order("created_at DESC, id DESC").
		Limit(limit)
	if afterCursor != nil {
		query = query.Where("(created_at, id) < (?, ?)", *afterCursor, afterID)
	}
	var items []model.AuditLog
	err := query.Find(&items).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []model.AuditLog{}, nil
	}
	return items, err
}

// DeleteCreatedBefore 删除 created_at 早于 cutoff 的审计日志（R07 保留策略）。
// 单批最多 batchLimit 行（物理删除，审计表无软删列），返回本批删除数；0 表示无过期行。
// 走 0016 的 idx_audit_logs_created_at 索引，分批避免长事务锁表
func (r *AuditRepository) DeleteCreatedBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	res := r.db.WithContext(ctx).
		Where("id IN (?)", r.db.Model(&model.AuditLog{}).
			Select("id").
			Where("created_at < ?", cutoff).
			Order("created_at").
			Limit(batchLimit)).
		Delete(&model.AuditLog{})
	return res.RowsAffected, res.Error
}
