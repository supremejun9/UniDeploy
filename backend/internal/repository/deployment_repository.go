package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type DeploymentListFilter struct {
	ApplicationID string
	EnvironmentID string
	Status        string
	// Search 模糊匹配操作人/镜像 Tag/目标 revision/说明（部署历史工具栏搜索框）
	Search    string
	StartTime *time.Time
	EndTime   *time.Time
	Page      int
	PageSize  int
	// MemberUserID 归属过滤（R01）：非 admin 仅返回其参与应用的部署记录
	MemberUserID string
	// MemberIsAdmin 为 true 时跳过归属过滤（admin 全量）
	MemberIsAdmin bool
}

type DeploymentListResult struct {
	Items    []model.DeploymentRecord `json:"items"`
	Total    int64                    `json:"total"`
	Page     int                      `json:"page"`
	PageSize int                      `json:"page_size"`
}

type DeploymentRepository struct {
	db *gorm.DB
}

func NewDeploymentRepository(db *gorm.DB) *DeploymentRepository {
	return &DeploymentRepository{db: db}
}

func (r *DeploymentRepository) Create(ctx context.Context, record *model.DeploymentRecord) error {
	return r.db.WithContext(ctx).Create(record).Error
}

func (r *DeploymentRepository) FindByID(ctx context.Context, id string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	if err := r.db.WithContext(ctx).
		Preload("Application").
		Preload("Environment").
		Where("id = ?", id).
		First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrDeploymentNotFound
		}
		return nil, err
	}
	return &record, nil
}

// FindByIDs 批量加载部署记录（Preload 应用/环境），供通知派发等批处理避免逐条查询。
// 不存在的 ID 静默跳过，返回 map 以 ID 为键。
// FindByIdempotencyKey 凭 DAG 部署幂等键查记录（崩溃窗口恢复）；不存在返回 ErrDeploymentNotFound
func (r *DeploymentRepository) FindByIdempotencyKey(ctx context.Context, key string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	if err := r.db.WithContext(ctx).
		Preload("Application").
		Preload("Environment").
		Where("idempotency_key = ?", key).
		First(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrDeploymentNotFound
		}
		return nil, err
	}
	return &record, nil
}

func (r *DeploymentRepository) FindByIDs(ctx context.Context, ids []string) (map[string]*model.DeploymentRecord, error) {
	result := make(map[string]*model.DeploymentRecord, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var records []model.DeploymentRecord
	if err := r.db.WithContext(ctx).
		Preload("Application").
		Preload("Environment").
		Where("id IN ?", ids).
		Find(&records).Error; err != nil {
		return nil, err
	}
	for i := range records {
		result[records[i].ID] = &records[i]
	}
	return result, nil
}

func (r *DeploymentRepository) List(ctx context.Context, filter DeploymentListFilter) (*DeploymentListResult, error) {
	filter.Page = ClampPage(filter.Page)
	filter.PageSize = ClampPageSize(filter.PageSize, 10, 100)
	query := r.db.WithContext(ctx).Model(&model.DeploymentRecord{})
	if filter.ApplicationID != "" {
		// JOIN application_members 后 application_id 在两表同名，须显式限定表名
		query = query.Where("deployment_records.application_id = ?", filter.ApplicationID)
	}
	if filter.EnvironmentID != "" {
		query = query.Where("environment_id = ?", filter.EnvironmentID)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.Search != "" {
		like := "%" + filter.Search + "%"
		query = query.Where(
			"deployment_records.operator ILIKE ? "+
				"OR deployment_records.image_tag ILIKE ? "+
				"OR COALESCE(deployment_records.target_revision, '') ILIKE ? "+
				"OR deployment_records.description ILIKE ?",
			like, like, like, like,
		)
	}
	if filter.StartTime != nil {
		// JOIN application_members 后 created_at 在两表同名，须显式限定表名
		query = query.Where("deployment_records.created_at >= ?", filter.StartTime)
	}
	if filter.EndTime != nil {
		query = query.Where("deployment_records.created_at <= ?", filter.EndTime)
	}
	if filter.MemberUserID != "" && !filter.MemberIsAdmin {
		// 归属过滤：仅返回用户参与应用的部署记录（成员表软删记录被排除）
		query = query.Joins(
			"JOIN application_members ON application_members.application_id = deployment_records.application_id "+
				"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
			filter.MemberUserID,
		)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.DeploymentRecord
	if err := query.
		Preload("Application").
		Preload("Environment").
		Order("created_at DESC").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	// 排队位次装配（批次 3.5）：全局序（跨应用），member JOIN 过滤不改变位次语义。
	// 查询失败降级不装配（位次仅展示用途，列表可用性优先）
	if positions, err := r.QueuePositions(ctx); err == nil {
		for i := range items {
			items[i].QueuePosition = positions[items[i].ID]
		}
	}
	return &DeploymentListResult{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// QueuePositions 全局排队位次（批次 3.5）：status=pending 且 started_at 为空的
// 受理记录按 created_at 升序编号（1 起始），与全局执行信号量的 FIFO 消费序一致；
// 仅查询不落库，调用方装配到非持久化字段 QueuePosition
func (r *DeploymentRepository) QueuePositions(ctx context.Context) (map[string]int, error) {
	var ids []string
	if err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("status = ? AND started_at IS NULL", model.DeploymentStatusPending).
		Order("created_at ASC, id ASC").
		Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int, len(ids))
	for i, id := range ids {
		out[id] = i + 1
	}
	return out, nil
}

func (r *DeploymentRepository) FindLatestActiveByArgoName(ctx context.Context, argoName string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("argocd_application_name = ? AND status IN ?", argoName, []string{
			model.DeploymentStatusPending,
			model.DeploymentStatusRunning,
		}).
		Order("created_at DESC").
		First(&record).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrDeploymentNotFound
		}
		return nil, err
	}
	return &record, nil
}

// LatestNamespaceByApplication 按环境返回应用最近一次部署记录的命名空间
// （换绑镜像凭证后逐环境刷新拉取 Secret 的目标定位）。
// 记录 namespace 为空（极老记录）时由调用方回退应用默认命名空间
func (r *DeploymentRepository) LatestNamespaceByApplication(ctx context.Context, applicationID string) (map[string]string, error) {
	type row struct {
		EnvironmentID string
		Namespace     string
	}
	var rows []row
	// DISTINCT ON 取每环境 created_at 最新一条；环境软删后 kubeconfig 不可得，
	// 仅返回仍活跃环境的命名空间
	err := r.db.WithContext(ctx).
		Table("deployment_records AS dr").
		Select("DISTINCT ON (dr.environment_id) dr.environment_id, dr.namespace").
		Joins("JOIN environments AS e ON e.id = dr.environment_id AND e.deleted_at IS NULL").
		Where("dr.application_id = ?", applicationID).
		Order("dr.environment_id, dr.created_at DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(rows))
	for _, r := range rows {
		result[r.EnvironmentID] = r.Namespace
	}
	return result, nil
}

// CountRecreatedEnvHistory 统计同集群同名软删环境下共用 argoName 的历史部署记录数。
// 同名环境软删重建合法（部分唯一索引仅约束未软删环境），新旧记录 argoName/path 相同，
// 仅用于告警提示，不阻断部署；软删环境经 Unscoped 绕过 GORM 默认过滤
func (r *DeploymentRepository) CountRecreatedEnvHistory(ctx context.Context, envName string, clusterURL string, argoName string, currentEnvID string) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Unscoped().
		Table("deployment_records AS dr").
		Joins("JOIN environments AS e ON e.id = dr.environment_id").
		Where("e.name = ? AND e.k8s_cluster_url = ?", envName, clusterURL).
		Where("dr.argocd_application_name = ?", argoName).
		Where("dr.environment_id <> ?", currentEnvID).
		Where("e.deleted_at IS NOT NULL").
		Count(&count).Error
	return count, err
}

// ActiveDeploymentStatuses 在途状态集合：同应用同环境同时只允许一条
func ActiveDeploymentStatuses() []string {
	return []string{
		model.DeploymentStatusPendingApproval,
		model.DeploymentStatusApproved,
		model.DeploymentStatusPending,
		model.DeploymentStatusRunning,
	}
}

// StaleActiveDeploymentStatuses 在途清理的目标状态集合：pending/running/approved。
// pending_approval 不在其中——它由审批超时扫描（AutoExpire）按审批时限收敛，
// 7 天的清理阈值不应覆盖审批流程自身的生命周期
func StaleActiveDeploymentStatuses() []string {
	return []string{
		model.DeploymentStatusPending,
		model.DeploymentStatusRunning,
		model.DeploymentStatusApproved,
	}
}

// FindActiveByAppAndEnv 查询同应用同环境的在途部署（含审批流）；
// 无在途记录返回 (nil, nil)。部署并发互斥的第一道防线（硬约束为部分唯一索引）。
func (r *DeploymentRepository) FindActiveByAppAndEnv(ctx context.Context, applicationID string, environmentID string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ? AND status IN ?", applicationID, environmentID, ActiveDeploymentStatuses()).
		Order("created_at DESC").
		First(&record).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &record, nil
}

// IsDuplicateActiveDeployment 判断建表错误是否由在途部署唯一索引（并发兜底）触发
func IsDuplicateActiveDeployment(err error) bool {
	return err != nil && strings.Contains(err.Error(), "idx_deployments_active_app_env")
}

// ListByStatuses 按状态集合查询部署记录（进程重启后恢复在途部署用）
func (r *DeploymentRepository) ListByStatuses(ctx context.Context, statuses []string) ([]model.DeploymentRecord, error) {
	if len(statuses) == 0 {
		return []model.DeploymentRecord{}, nil
	}
	var items []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("status IN ?", statuses).
		Order("created_at ASC").
		Find(&items).Error
	return items, err
}

// ListStaleActive 查询超过 cutoff 仍在途（pending/running/approved）的部署记录：
// 存量记录轮询匹配依赖 GitOpsImage 字段，超期未收敛即轮询链路已失效的悬挂记录
// （第二步 C 在途清理）。超期基准与 RecoverActiveDeployments 一致取
// COALESCE(started_at, created_at)：started_at 仅在真正开始执行后写入，
// pending_approval/approved 阶段为 NULL，纯 started_at 判定会漏掉未开跑的记录
func (r *DeploymentRepository) ListStaleActive(ctx context.Context, cutoff time.Time) ([]model.DeploymentRecord, error) {
	var items []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("status IN ? AND COALESCE(started_at, created_at) < ?", StaleActiveDeploymentStatuses(), cutoff).
		Order("created_at ASC").
		Find(&items).Error
	return items, err
}

// ListRunningStale 查询 started_at 超过 cutoff 仍停留 running 的部署记录
// （3.5 终态收敛 reconciler：轮询超时停止跟踪后按集群实际状态收敛的候选）
func (r *DeploymentRepository) ListRunningStale(ctx context.Context, cutoff time.Time) ([]model.DeploymentRecord, error) {
	var items []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("status = ? AND started_at IS NOT NULL AND started_at < ?", model.DeploymentStatusRunning, cutoff).
		Order("started_at ASC").
		Limit(50).
		Find(&items).Error
	return items, err
}

// UpdateStatus 更新部署状态；finishedAt 非空时视为终态并计算 duration_seconds
func (r *DeploymentRepository) UpdateStatus(ctx context.Context, id string, status string, finishedAt *time.Time) error {
	updates := map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}
	if finishedAt != nil {
		updates["finished_at"] = *finishedAt
		updates["duration_seconds"] = gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - started_at))::int) ELSE NULL END",
			*finishedAt,
		)
	}
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(updates)
	if res.Error == nil && finishedAt != nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(status)
	}
	return res.Error
}

// UpdateStatusIfActive 仅当记录仍处于 pending/running 时更新状态（Webhook 与轮询并发写入时的保护），
// 返回是否有行被更新。finishedAt 非空时视为终态并计算 duration_seconds。
// 目标状态先经状态机校验：必须可从在途状态（pending/running）合法到达
func (r *DeploymentRepository) UpdateStatusIfActive(ctx context.Context, id string, status string, finishedAt *time.Time) (bool, error) {
	to := model.DeploymentStatus(status)
	if !model.CanTransition(model.DeploymentStatusPending, to) &&
		!model.CanTransition(model.DeploymentStatusRunning, to) {
		return false, model.ErrIllegalDeploymentTransition
	}
	updates := map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}
	if finishedAt != nil {
		updates["finished_at"] = *finishedAt
		updates["duration_seconds"] = gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - started_at))::int) ELSE NULL END",
			*finishedAt,
		)
	}
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status IN ?", id, []string{
			model.DeploymentStatusPending,
			model.DeploymentStatusRunning,
		}).
		Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	updated := res.RowsAffected > 0
	if updated && finishedAt != nil {
		metrics.IncDeploymentResult(status)
	}
	return updated, nil
}

// UpdateStatusOnly 仅修改状态字段，不动 finished_at / duration_seconds
func (r *DeploymentRepository) UpdateStatusOnly(ctx context.Context, id string, status string) error {
	return r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":     status,
			"updated_at": time.Now(),
		}).Error
}

// TransitionApprovedToPending 审批执行受理（3.3）：approved→pending 单条条件更新，
// 同时写 started_at。返回是否命中：0 行说明记录已不在 approved（被取消/并发已执行），
// 调用方必须放弃执行——本迁移同时充当执行互斥 CAS（并发重复执行仅一个命中）
func (r *DeploymentRepository) TransitionApprovedToPending(ctx context.Context, id string, startedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", id, model.DeploymentStatusApproved).
		Updates(map[string]any{
			"status":     model.DeploymentStatusPending,
			"started_at": startedAt,
			"updated_at": time.Now(),
		})
	return res.RowsAffected > 0, res.Error
}

// TransitionStatus 条件状态迁移：仅当当前状态在 fromStatuses 中时更新为 toStatus。
// 转移先经状态机校验：任一 from → to 不合法即整体拒绝
func (r *DeploymentRepository) TransitionStatus(ctx context.Context, id string, fromStatuses []string, toStatus string) error {
	to := model.DeploymentStatus(toStatus)
	for _, from := range fromStatuses {
		if !model.CanTransition(model.DeploymentStatus(from), to) {
			return model.ErrIllegalDeploymentTransition
		}
	}
	return r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status IN ?", id, fromStatuses).
		Updates(map[string]any{
			"status":     toStatus,
			"updated_at": time.Now(),
		}).Error
}

// TransitionToFailed 条件迁移到 failed 并写入终态时间：
// 审批执行失败/滞留收敛场景（approved → failed），与 TransitionStatus 不同的是
// 终态必须落 finished_at，否则耗时统计与超时判定会缺失依据
func (r *DeploymentRepository) TransitionToFailed(ctx context.Context, id string, fromStatuses []string, finishedAt time.Time) error {
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status IN ?", id, fromStatuses).
		Updates(map[string]any{
			"status":      model.DeploymentStatusFailed,
			"finished_at": finishedAt,
			"updated_at":  finishedAt,
		})
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusFailed)
	}
	return res.Error
}

// UpdateStartedAt 写入开始时间（审批通过后真正开始执行时刷新，用于耗时计算）
func (r *DeploymentRepository) UpdateStartedAt(ctx context.Context, id string, startedAt time.Time) error {
	return r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"started_at": startedAt,
			"updated_at": time.Now(),
		}).Error
}

// UpdateStartedAtIfPending 条件写开始时间（TOCTOU 闭环）：仅当记录仍为 pending
// 且 started_at 为空时写入，返回是否有行被更新——后台执行链复核通过后、ArgoCD
// 写入前记录被 Webhook 标终态的并发窗口内命中 0 行，调用方据此放弃执行
func (r *DeploymentRepository) UpdateStartedAtIfPending(ctx context.Context, id string, startedAt time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ? AND started_at IS NULL", id, model.DeploymentStatusPending).
		Updates(map[string]any{
			"started_at": startedAt,
			"updated_at": time.Now(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// CountActiveByEnvironment 统计环境内在途部署数（环境删除前置校验）
func (r *DeploymentRepository) CountActiveByEnvironment(ctx context.Context, environmentID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("environment_id = ? AND status IN ?", environmentID, ActiveDeploymentStatuses()).
		Count(&n).Error
	return n, err
}

// EnvironmentDeployStats 环境维度部署统计聚合行
type EnvironmentDeployStats struct {
	EnvironmentID string
	Total         int64
	Applications  int64
	Active        int64
}

// CountStatsByEnvironmentIDs 批量统计环境部署数据（环境列表装配 counts 用）：
// 总部署数、部署过去重应用数、在途部署数，单条 GROUP BY 聚合一次取回
func (r *DeploymentRepository) CountStatsByEnvironmentIDs(ctx context.Context, ids []string) (map[string]EnvironmentDeployStats, error) {
	out := make(map[string]EnvironmentDeployStats, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []EnvironmentDeployStats
	if err := r.db.WithContext(ctx).
		Table("deployment_records").
		Select("environment_id, COUNT(*) AS total, COUNT(DISTINCT application_id) AS applications, "+
			"COUNT(*) FILTER (WHERE status IN ?) AS active", ActiveDeploymentStatuses()).
		Where("environment_id IN ?", ids).
		Group("environment_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.EnvironmentID] = row
	}
	return out, nil
}

// FindEnvironmentIDsByApplication 返回该应用部署过（含历史）的去重环境 ID，按首次部署时间排序
func (r *DeploymentRepository) FindEnvironmentIDsByApplication(ctx context.Context, applicationID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Select("environment_id").
		Where("application_id = ?", applicationID).
		Group("environment_id").
		Order("MIN(created_at) ASC").
		Pluck("environment_id", &ids).Error
	return ids, err
}

// ManagedArgoAppRow 应用在管 ArgoCD Application 聚合行（删除确认展示用）
type ManagedArgoAppRow struct {
	Name          string `json:"name"`
	EnvironmentID string `json:"environment_id"`
}

// ListArgoNamesByApplication 按部署记录聚合应用出现过的 ArgoCD Application 与环境
func (r *DeploymentRepository) ListArgoNamesByApplication(ctx context.Context, applicationID string) ([]ManagedArgoAppRow, error) {
	var rows []ManagedArgoAppRow
	err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Select("DISTINCT argocd_application_name AS name, environment_id").
		Where("application_id = ? AND argocd_application_name <> ''", applicationID).
		Scan(&rows).Error
	return rows, err
}

// MarkLaterSuccessAsRolledBack 将同应用同环境下、晚于指定记录创建的成功部署标记为 rollback
// （回滚到历史版本后，其后的版本即被撤销）；excludeID 为发起回滚的记录自身，
// 防止其收敛 success 后被同批改写。仅在回滚记录真实收敛 success 后调用（3.1）
func (r *DeploymentRepository) MarkLaterSuccessAsRolledBack(ctx context.Context, applicationID string, environmentID string, after *model.DeploymentRecord, excludeID string) error {
	return markLaterSuccessAsRolledBack(r.db.WithContext(ctx), applicationID, environmentID, after, excludeID)
}

// markLaterSuccessAsRolledBack 标记实现
func markLaterSuccessAsRolledBack(tx *gorm.DB, applicationID string, environmentID string, after *model.DeploymentRecord, excludeID string) error {
	res := tx.Model(&model.DeploymentRecord{}).
		Where("application_id = ? AND environment_id = ? AND status = ? AND created_at > ? AND id != ?",
			applicationID, environmentID, model.DeploymentStatusSuccess, after.CreatedAt, excludeID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusRollback,
			"updated_at": time.Now(),
		})
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusRollback)
	}
	return res.Error
}

// CreateRollbackTx 回滚落库事务：仅创建 pending 回滚记录（占用 app+env 在途互斥唯一索引，
// 冲突错误原样上抛由服务层翻译 409）。
// 3.1：历史改写（其后成功部署标记 rollback）不在落库事务内预写——回滚尚未发生、
// 旧版本实际仍在运行；改写延迟到回滚记录收敛 success 后由服务层执行（settleRollbackHistory），
// 回滚失败时历史保持原样，杜绝「失败的历史显示已回滚」
func (r *DeploymentRepository) CreateRollbackTx(ctx context.Context, record *model.DeploymentRecord) error {
	return r.db.WithContext(ctx).Create(record).Error
}

// ExpireStaleApproved 将超过 cutoff 仍停留在 approved 的部署记录收敛为 failed：
// 审批通过后执行 goroutine 丢失（进程崩溃、panic 漏网）时，记录会永久占用
// app+env 在途部署互斥唯一索引，导致该应用该环境无法再发起任何部署；
// 条件写仅命中 approved，避免覆盖其他状态
func (r *DeploymentRepository) ExpireStaleApproved(ctx context.Context, cutoff time.Time) (int64, error) {
	now := time.Now()
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("status = ? AND updated_at < ?", model.DeploymentStatusApproved, cutoff).
		Updates(map[string]any{
			"status":      model.DeploymentStatusFailed,
			"finished_at": now,
			"updated_at":  now,
		})
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusFailed)
		metrics.IncStaleApprovedConverged(res.RowsAffected)
	}
	return res.RowsAffected, res.Error
}

// RejectDAGDeploymentsOfTerminalRuns 清理器兜底（发现 44）：DAG 部署节点创建的
// pending_approval 记录（幂等键 dag:<node_run_id>:<attempt>）所属运行已终态时，
// 节点执行器已退出、审批结果无人消费，记录悬挂并占用 app+env 在途互斥
// （新部署全部 409，未配审批超时的环境此前永久锁死）→ 批量拒绝释放。
// 经幂等键正则提取 node_run_id 关联运行行，不依赖节点行 external_ref（可能已丢失）
func (r *DeploymentRepository) RejectDAGDeploymentsOfTerminalRuns(ctx context.Context, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Exec(
		`UPDATE deployment_records SET status = ?, finished_at = ?, updated_at = ?
		 WHERE status = ? AND idempotency_key LIKE ?
		   AND EXISTS (
		       SELECT 1 FROM pipeline_run_nodes n
		       JOIN pipeline_runs r ON r.id = n.run_id
		       WHERE n.id = substring(idempotency_key from ?)::uuid
		         AND r.status IN (?, ?, ?))`,
		model.DeploymentStatusRejected, now, now,
		model.DeploymentStatusPendingApproval, "dag:%", `^dag:(.+):[0-9]+$`,
		model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted)
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	return res.RowsAffected, res.Error
}

func (r *DeploymentRepository) UpdateGitOpsImage(ctx context.Context, id, image string) error {
	return r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).Where("id = ?", id).Update("git_ops_image", image).Error
}

// DeleteTerminalRecordsBefore 分批删除 created_at 早于 cutoff 的终态部署记录及其关联审批单。
// deployment_approvals.deployment_id 外键无级联（migrations/0006）且带软删：
// 须先 Unscoped 物理删审批行（软删行同样占用外键引用，不删则记录删除违反外键），
// 同一事务内再删记录；非终态（pending/running/approved）记录不清理。
// 返回删除的记录数（审批行不计入）
func (r *DeploymentRepository) DeleteTerminalRecordsBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Model(&model.DeploymentRecord{}).
			Select("id").
			Where("status IN ? AND created_at < ?", []string{
				model.DeploymentStatusSuccess, model.DeploymentStatusFailed,
				model.DeploymentStatusRollback, model.DeploymentStatusRejected,
			}, cutoff).
			Order("created_at").
			Limit(batchLimit).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.Unscoped().
			Where("deployment_id IN ?", ids).
			Delete(&model.DeploymentApproval{}).Error; err != nil {
			return err
		}
		res := tx.Where("id IN ?", ids).Delete(&model.DeploymentRecord{})
		deleted = res.RowsAffected
		return res.Error
	})
	return deleted, err
}
