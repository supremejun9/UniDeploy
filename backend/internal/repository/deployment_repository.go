package repository

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type DeploymentListFilter struct {
	ApplicationID string
	EnvironmentID string
	Status        string
	// ApprovalStatus 按关联审批单状态筛选（pending/approved/rejected/expired）：
	// 部署审批通过后会立即流转 pending→running→success，不能仅靠 deployment_records.status='approved' 查询已通过历史
	ApprovalStatus string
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
	// ApproverUsername/ApproverRole/ApproverRoles 归属过滤的补充：非成员也可看到审批人名单
	// 含自己用户名或任一有效角色的待审批及历史审批记录（与审批事务的审批人判定同口径）
	ApproverUsername string
	ApproverRole     string
	ApproverRoles    []string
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

// ExistsByAppEnvCommitSHA 检查部署记录中是否已存在指定 (app_id, env_id, git_commit_sha)，
// 用于外部 GitLab 直改溯源（external_git）去重。
func (r *DeploymentRepository) ExistsByAppEnvCommitSHA(ctx context.Context, appID, envID, commitSHA string) (bool, error) {
	if commitSHA == "" {
		return false, nil
	}
	var n int64
	err := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("application_id = ? AND environment_id = ? AND git_commit_sha = ?", appID, envID, commitSHA).
		Count(&n).Error
	return n > 0, err
}

func (r *DeploymentRepository) Create(ctx context.Context, record *model.DeploymentRecord) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockCurrentDAGDeploymentAttempt(tx, record.IdempotencyKey); err != nil {
			return err
		}
		if err := guardDeploymentAdmission(tx, record); err != nil {
			return err
		}
		return tx.Create(record).Error
	})
}

func (r *DeploymentRepository) FindByID(ctx context.Context, id string) (*model.DeploymentRecord, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.ErrDeploymentNotFound
	}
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
	if filter.ApprovalStatus != "" {
		query = query.Where(
			"EXISTS (SELECT 1 FROM deployment_approvals da_filter "+
				"WHERE da_filter.deployment_id = deployment_records.id "+
				"AND da_filter.status = ? AND da_filter.deleted_at IS NULL)",
			filter.ApprovalStatus,
		)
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
		// 归属过滤：仅返回用户直属或项目组继承参与应用的部署记录，
		// 或该用户被指派审批的待审批记录
		memberClause := "EXISTS (SELECT 1 FROM application_members am " +
			"WHERE am.application_id = deployment_records.application_id " +
			"AND am.user_id = ? AND am.deleted_at IS NULL)"
		args := []any{filter.MemberUserID}
		if r.db.Migrator().HasTable(&model.ProjectGroup{}) && r.db.Migrator().HasTable(&model.ProjectGroupMember{}) {
			memberClause = "(" + memberClause + " OR EXISTS (" +
				"SELECT 1 FROM applications a_pg " +
				"JOIN project_groups pg ON pg.id = a_pg.project_id AND pg.deleted_at IS NULL " +
				"JOIN project_group_members pgm ON pgm.project_group_id = pg.id AND pgm.user_id = ? AND pgm.deleted_at IS NULL " +
				"WHERE a_pg.id = deployment_records.application_id AND a_pg.project_id IS NOT NULL))"
			args = append(args, filter.MemberUserID)
		}
		var approverChecks []string
		var approverArgs []any
		seenApproverKey := map[string]struct{}{}
		addApproverKey := func(name string) {
			if name == "" {
				return
			}
			if _, dup := seenApproverKey[name]; dup {
				return
			}
			seenApproverKey[name] = struct{}{}
			approverChecks = append(approverChecks, "jsonb_exists(da.approvers, ?::text)")
			approverArgs = append(approverArgs, name)
		}
		addApproverKey(filter.ApproverUsername)
		addApproverKey(filter.ApproverRole)
		for _, r := range filter.ApproverRoles {
			addApproverKey(r)
		}
		if len(approverChecks) > 0 {
			if filter.ApprovalStatus != "" && filter.ApprovalStatus != model.ApprovalStatusPending {
				// 审批历史页（已通过/已拒绝/已过期）：非成员审批人也可回看自己参与或被指派的审批单
				memberClause = "(" + memberClause + " OR EXISTS (" +
					"SELECT 1 FROM deployment_approvals da WHERE da.deployment_id = deployment_records.id " +
					"AND da.status = ? AND da.deleted_at IS NULL " +
					"AND (" + strings.Join(approverChecks, " OR ") + " OR da.approved_by = ? OR da.rejected_by = ?)))"
				args = append(args, filter.ApprovalStatus)
				args = append(args, approverArgs...)
				args = append(args, filter.ApproverUsername, filter.ApproverUsername)
			} else {
				memberClause = "(" + memberClause + " OR (deployment_records.status = ? AND EXISTS (" +
					"SELECT 1 FROM deployment_approvals da WHERE da.deployment_id = deployment_records.id " +
					"AND da.status = ? AND da.deleted_at IS NULL " +
					"AND (" + strings.Join(approverChecks, " OR ") + "))))"
				args = append(args, model.DeploymentStatusPendingApproval, model.ApprovalStatusPending)
				args = append(args, approverArgs...)
			}
		}
		query = query.Where(memberClause, args...)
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
	r.AttachPipelineRunIDs(ctx, items)
	return &DeploymentListResult{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// AttachPipelineRunIDs 为 DAG 触发的部署装配来源流水线运行 ID（非持久化）：批量从
// idempotency_key 反查 pipeline_run_nodes.run_id；查询失败降级不装配（仅展示用途）。
// 人工/非 DAG 部署（idempotency_key 为空）保持空值
func (r *DeploymentRepository) AttachPipelineRunIDs(ctx context.Context, items []model.DeploymentRecord) {
	nodeIDs := make([]string, 0, len(items))
	hit := make(map[string][]int, len(items)) // node_run_id -> 全部待装配 item 下标（同节点多次重试共享 node_run_id）
	for i := range items {
		key := items[i].IdempotencyKey
		if key == nil || !strings.HasPrefix(*key, "dag:") {
			continue
		}
		parts := strings.Split(*key, ":")
		if len(parts) != 3 || parts[1] == "" {
			continue
		}
		if _, seen := hit[parts[1]]; !seen {
			nodeIDs = append(nodeIDs, parts[1])
		}
		hit[parts[1]] = append(hit[parts[1]], i)
	}
	if len(nodeIDs) == 0 {
		return
	}
	var nodes []model.PipelineRunNode
	if err := r.db.WithContext(ctx).
		Select("id", "run_id").
		Where("id IN ?", nodeIDs).
		Find(&nodes).Error; err != nil {
		return
	}
	for _, n := range nodes {
		for _, idx := range hit[n.ID] {
			items[idx].PipelineRunID = n.RunID
		}
	}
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

func (r *DeploymentRepository) FindUnambiguousActiveByArgoName(ctx context.Context, argoName string) (*model.DeploymentRecord, error) {
	var records []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Preload("Application").Preload("Environment").
		Where("argocd_application_name = ? AND status IN ?", argoName, []string{
			model.DeploymentStatusPending,
			model.DeploymentStatusRunning,
		}).Limit(2).Find(&records).Error
	if err != nil || len(records) != 1 {
		return nil, err
	}
	return &records[0], nil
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

// FindActiveByApplication 查询该应用在任意环境的在途部署（用于存量跨环境共享单文件 values.yaml 的写互斥）。
func (r *DeploymentRepository) FindActiveByApplication(ctx context.Context, applicationID string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND status IN ?", applicationID, ActiveDeploymentStatuses()).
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

const activeDeploymentOlderThan = "COALESCE(applied_at, started_at, created_at) < ?"

func (r *DeploymentRepository) ListStaleActive(ctx context.Context, cutoff time.Time) ([]model.DeploymentRecord, error) {
	var items []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("status IN ?", StaleActiveDeploymentStatuses()).
		Where(activeDeploymentOlderThan, cutoff).
		Where(externalWriteNotUnconfirmed).
		Order("created_at ASC").
		Find(&items).Error
	return items, err
}

func (r *DeploymentRepository) ListTrackableOverdue(ctx context.Context, cutoff time.Time) ([]model.DeploymentRecord, error) {
	var items []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Preload("Application").Preload("Environment").
		Where("status IN ? AND COALESCE(applied_at, started_at) < ?", []string{model.DeploymentStatusPending, model.DeploymentStatusRunning}, cutoff).
		Where(deploymentCanObserve).
		Order("reconcile_checked_at ASC NULLS FIRST, COALESCE(applied_at, started_at) ASC, id ASC").
		Limit(50).
		Find(&items).Error
	return items, err
}

func (r *DeploymentRepository) MarkReconcileChecked(ctx context.Context, id string, previous *time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status IN ? AND reconcile_checked_at IS NOT DISTINCT FROM ?::timestamptz",
			id, []string{model.DeploymentStatusPending, model.DeploymentStatusRunning}, previous).
		Where(deploymentCanObserve).UpdateColumn("reconcile_checked_at", gorm.Expr("clock_timestamp()"))
	return res.RowsAffected == 1, res.Error
}

func latestAppliedDeployment(tx *gorm.DB) *gorm.DB {
	return tx.Model(&model.DeploymentRecord{}).Where("applied_at IS NOT NULL").Order("applied_at DESC, id DESC").Limit(1)
}

// UpdateStatusIfActive 仅当记录仍处于 pending/running 时更新状态（Webhook 与轮询并发写入时的保护），
// 返回是否有行被更新。finishedAt 非空时视为终态并计算 duration_seconds。
// 目标状态先经状态机校验：必须可从在途状态（pending/running）合法到达
func (r *DeploymentRepository) UpdateStatusIfActive(ctx context.Context, id string, status string, finishedAt *time.Time) (bool, error) {
	return r.UpdateStatusIfActiveWithMessage(ctx, id, status, finishedAt, "")
}

// UpdateStatusIfActiveWithMessage 同 UpdateStatusIfActive，并在 errorMessage 非空时落库失败原因
func (r *DeploymentRepository) UpdateStatusIfActiveWithMessage(ctx context.Context, id string, status string, finishedAt *time.Time, errorMessage string) (bool, error) {
	condition := ""
	if finishedAt != nil {
		condition = externalWriteNotUnconfirmed
	}
	return r.updateStatusIfActive(ctx, id, status, finishedAt, errorMessage, condition)
}

const rollbackSyncNotUnconfirmed = "(rollback_sync_sent_at IS NULL OR applied_at IS NOT NULL)"
const argoCreateSent = "target->>'argo_create_state' = '" + model.ArgoCreateSent + "'"
const externalWriteNotUnconfirmed = rollbackSyncNotUnconfirmed + " AND (NOT COALESCE(" + argoCreateSent + ", FALSE) OR applied_at IS NOT NULL)"
const deploymentCanObserve = "started_at IS NOT NULL AND (target IS NULL OR applied_at IS NOT NULL) AND " + externalWriteNotUnconfirmed

func (r *DeploymentRepository) UpdateObservedStatus(ctx context.Context, id string, status string, finishedAt *time.Time) (bool, error) {
	return r.UpdateObservedStatusWithMessage(ctx, id, status, finishedAt, "")
}

// UpdateObservedStatusWithMessage 同 UpdateObservedStatus，并在 errorMessage 非空时落库失败原因
func (r *DeploymentRepository) UpdateObservedStatusWithMessage(ctx context.Context, id string, status string, finishedAt *time.Time, errorMessage string) (bool, error) {
	condition := deploymentCanObserve
	if status == model.DeploymentStatusRunning {
		condition += " AND status = 'pending'"
	}
	return r.updateStatusIfActive(ctx, id, status, finishedAt, errorMessage, condition)
}

// ExpireUnappliedWithMessage 收敛长时间未应用的部署并落库失败原因
func (r *DeploymentRepository) ExpireUnappliedWithMessage(ctx context.Context, id string, started bool, cutoff, now time.Time, errorMessage string) (bool, error) {
	condition := "status = 'pending' AND started_at IS NULL AND created_at < ?"
	if started {
		condition = "started_at < ? AND target IS NOT NULL"
	}
	return r.updateStatusIfActive(ctx, id, model.DeploymentStatusFailed, &now, errorMessage,
		condition+" AND applied_at IS NULL AND "+externalWriteNotUnconfirmed, cutoff)
}

func (r *DeploymentRepository) updateStatusIfActive(ctx context.Context, id string, status string, finishedAt *time.Time, errorMessage string, condition string, args ...any) (bool, error) {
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
	if errorMessage != "" {
		updates["error_message"] = errorMessage
	}
	query := r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND status IN ?", id, []string{
			model.DeploymentStatusPending,
			model.DeploymentStatusRunning,
		})
	if condition != "" {
		query = query.Where(condition, args...)
	}
	res := query.Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	updated := res.RowsAffected > 0
	if updated && finishedAt != nil {
		metrics.IncDeploymentResult(status)
	}
	return updated, nil
}

func (r *DeploymentRepository) MarkApplied(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.activeUnappliedDeployment(ctx, id).Where(externalWriteNotUnconfirmed).Update("applied_at", now)
	return res.RowsAffected == 1, res.Error
}

// SaveTerminalSnapshot 首次写入部署终态只读快照（write-once，避免后续回滚或补偿覆盖发布当时现场）
func (r *DeploymentRepository) SaveTerminalSnapshot(ctx context.Context, id string, snap *model.DeploymentTerminalSnapshot) error {
	if snap == nil {
		return nil
	}
	return r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ? AND terminal_snapshot IS NULL", id).
		Update("terminal_snapshot", snap).Error
}

// UpdateGitCommitSHA 记录本次部署实际落库/命中的 GitOps values.yaml 提交 SHA（溯源与按 Commit 回滚用）
func (r *DeploymentRepository) UpdateGitCommitSHA(ctx context.Context, id, commitSHA string) error {
	sha := strings.TrimSpace(commitSHA)
	if sha == "" {
		return nil
	}
	return r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Update("git_commit_sha", sha).Error
}

// SaveDiagnosis 落库部署失败根因诊断结果。
func (r *DeploymentRepository) SaveDiagnosis(ctx context.Context, id string, diag *model.DeploymentDiagnosis) error {
	if diag == nil {
		return nil
	}
	return r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"diagnosis":  diag,
			"updated_at": time.Now(),
		}).Error
}

// UpdateCanaryStatus 更新金丝雀发布记录的验证状态（verifying -> promoted | aborted）。
func (r *DeploymentRepository) UpdateCanaryStatus(ctx context.Context, id, canaryStatus string) error {
	return r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"canary_status": canaryStatus,
			"updated_at":    time.Now(),
		}).Error
}

// FindVerifyingCanaryByAppAndEnv 查询同应用同环境当前仍处于验证中（canary_status='verifying'）的 1-Pod 金丝雀记录。
func (r *DeploymentRepository) FindVerifyingCanaryByAppAndEnv(ctx context.Context, applicationID, environmentID string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ? AND canary_enabled = ? AND canary_status = ?",
			applicationID, environmentID, true, model.CanaryStatusVerifying).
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

// CompleteApprovedCanary 审批通过的金丝雀部署在下发 1-Pod 金丝雀 Deployment 成功后收敛为 success + canary_status=verifying。
func (r *DeploymentRepository) CompleteApprovedCanary(ctx context.Context, id, gitOpsImage, canaryWorkloadName, namespace string, now time.Time) error {
	updates := map[string]any{
		"status":               model.DeploymentStatusSuccess,
		"canary_enabled":       true,
		"canary_status":        model.CanaryStatusVerifying,
		"canary_workload_name": canaryWorkloadName,
		"gitops_image":         gitOpsImage,
		"applied_at":           now,
		"finished_at":          now,
		"updated_at":           now,
		"duration_seconds": gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM (CAST(? AS timestamptz) - started_at))::int) ELSE 0 END",
			now,
		),
	}
	if strings.TrimSpace(namespace) != "" {
		updates["namespace"] = strings.TrimSpace(namespace)
	}
	res := r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(updates)
	if res.Error == nil && res.RowsAffected > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusSuccess)
	}
	return res.Error
}

// UpdatePostWatch 更新上线后 5 分钟稳定观察窗状态、截止时间与告警摘要。
func (r *DeploymentRepository) UpdatePostWatch(ctx context.Context, id, status string, until *time.Time, message string) error {
	updates := map[string]any{
		"post_watch_status":  status,
		"post_watch_message": message,
		"updated_at":         time.Now(),
	}
	if until != nil {
		updates["post_watch_until"] = *until
	}
	return r.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("id = ?", id).
		Updates(updates).Error
}

// FindExpiredPostWatches 查询已超过观察截止时间仍停留在 watching 状态的部署记录（进程重启补偿收敛用）。
func (r *DeploymentRepository) FindExpiredPostWatches(ctx context.Context, now time.Time) ([]model.DeploymentRecord, error) {
	var records []model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("post_watch_status = ? AND (post_watch_until IS NULL OR post_watch_until <= ?)",
			model.PostWatchStatusWatching, now).
		Order("post_watch_until ASC").
		Limit(100).
		Find(&records).Error
	return records, err
}

// FindLatestSuccessByAppAndEnv 查找应用在指定环境最近一次成功上线的部署记录（供组合发版单记录回滚基线）。
func (r *DeploymentRepository) FindLatestSuccessByAppAndEnv(ctx context.Context, appID, envID string) (*model.DeploymentRecord, error) {
	var record model.DeploymentRecord
	err := r.db.WithContext(ctx).
		Where("application_id = ? AND environment_id = ? AND status = ? AND canary_enabled = ?",
			appID, envID, model.DeploymentStatusSuccess, false).
		Order("created_at DESC").
		First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (r *DeploymentRepository) ClaimArgoApplicationCreate(ctx context.Context, id, helmDigest string) (bool, error) {
	res := r.activeUnappliedDeployment(ctx, id).
		Where("rollback_from IS NULL AND rollback_sync_sent_at IS NULL AND target->>'argo_create_state' = ? AND target->>'argo_uid' IS NULL", model.ArgoCreateAllowed).
		Update("target", gorm.Expr("target || jsonb_build_object('argo_create_state', ?::text, 'argo_create_helm_digest', ?::text)", model.ArgoCreateSent, helmDigest))
	return res.RowsAffected == 1, res.Error
}

func (r *DeploymentRepository) FailArgoCreateBeforeDispatchWithMessage(ctx context.Context, id string, finishedAt time.Time, errorMessage string) (bool, error) {
	return r.updateStatusIfActive(ctx, id, model.DeploymentStatusFailed, &finishedAt, errorMessage, argoCreateSent+" AND applied_at IS NULL")
}

func (r *DeploymentRepository) FailArgoCreateAfterAbsentWithMessage(ctx context.Context, id string, finishedAt, dispatchedBefore time.Time, errorMessage string) (bool, error) {
	return r.updateStatusIfActive(ctx, id, model.DeploymentStatusFailed, &finishedAt, errorMessage,
		argoCreateSent+" AND applied_at IS NULL AND rollback_from IS NULL AND rollback_sync_sent_at IS NULL AND started_at < ?", dispatchedBefore)
}

func (r *DeploymentRepository) activeUnappliedDeployment(ctx context.Context, id string) *gorm.DB {
	return r.db.WithContext(ctx).Model(&model.DeploymentRecord{}).
		Where("id = ? AND started_at IS NOT NULL AND applied_at IS NULL AND status IN ?", id,
			[]string{model.DeploymentStatusPending, model.DeploymentStatusRunning})
}

func (r *DeploymentRepository) ClaimRollbackSync(ctx context.Context, id string, now time.Time) (bool, error) {
	res := r.activeUnappliedDeployment(ctx, id).
		Where("rollback_from IS NOT NULL AND rollback_sync_sent_at IS NULL AND target->>'argo_uid' <> '' AND NOT COALESCE("+argoCreateSent+", FALSE)").
		Update("rollback_sync_sent_at", now)
	return res.RowsAffected == 1, res.Error
}

// ConfirmArgoWrite binds a read-back to the same dispatch snapshot before any observer can settle the deployment.
func (r *DeploymentRepository) ConfirmArgoWrite(ctx context.Context, seen *model.DeploymentRecord, uid string, audit *model.AuditLog) (bool, error) {
	kind := seen.UnconfirmedArgoWrite()
	if kind == "" || seen.Target == nil || uid == "" {
		return false, nil
	}
	var confirmed bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current model.DeploymentRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current, "id = ?", seen.ID).Error; err != nil {
			return err
		}
		if current.UnconfirmedArgoWrite() != kind || current.Target == nil || *current.Target != *seen.Target ||
			!current.StartedAt.Equal(*seen.StartedAt) || current.ApplicationID != seen.ApplicationID ||
			current.EnvironmentID != seen.EnvironmentID || current.Namespace != seen.Namespace ||
			current.ArgoCDApplicationName != seen.ArgoCDApplicationName || current.ImageTag != seen.ImageTag {
			return nil
		}
		updates := map[string]any{"applied_at": gorm.Expr("clock_timestamp()")}
		switch kind {
		case model.DeploymentWriteCreate:
			if current.Target.ArgoUID != "" || current.Target.ArgoCreateHelmDigest == "" || current.RollbackFrom != nil || current.RollbackSyncSentAt != nil {
				return nil
			}
			updates["target"] = gorm.Expr("jsonb_set(target - 'argo_create_state' - 'argo_create_helm_digest', '{argo_uid}', to_jsonb(?::text))", uid)
		case model.DeploymentWriteRollbackSync:
			if current.Target.ArgoUID != uid || current.RollbackFrom == nil || seen.RollbackFrom == nil ||
				*current.RollbackFrom != *seen.RollbackFrom || !current.RollbackSyncSentAt.Equal(*seen.RollbackSyncSentAt) {
				return nil
			}
		}
		var env model.Environment
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "argocd_url", "k8s_cluster_url", "is_active", "argocd_token").
			Take(&env, "id = ?", current.EnvironmentID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errx.Conflict("原部署环境已不可用，保留回执待核验状态")
			}
			return err
		}
		if seen.Environment == nil || !env.IsActive || env.ArgoCDToken != seen.Environment.ArgoCDToken ||
			strings.TrimRight(strings.TrimSpace(env.ArgoCDURL), "/") != current.Target.ArgoURL || env.K8sClusterURL != current.Target.ClusterURL {
			return errx.Conflict("原部署环境已变化，保留回执待核验状态")
		}
		if audit != nil {
			actor, err := lockLifecycleAdminTx(tx, audit, model.PermDeploymentsView)
			if err != nil {
				return err
			}
			entry := *audit
			entry.ActorUsername, entry.ActorRole = actor.Username, actor.Role
			entry.Detail = maps.Clone(audit.Detail)
			if entry.Detail == nil {
				entry.Detail = make(model.JSONValue)
			}
			entry.Detail["argo_uid"], entry.Detail["write_kind"] = uid, kind
			entry.Detail["environment_id"], entry.Detail["argocd_application"], entry.Detail["project"] = current.EnvironmentID, current.Target.Name, current.Target.Project
			if err := tx.Create(&entry).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&current).Updates(updates).Error; err != nil {
			return err
		}
		confirmed = true
		return nil
	})
	return confirmed && err == nil, err
}

// TransitionApprovedToPending claims execution before any cluster write.
func (r *DeploymentRepository) TransitionApprovedToPending(ctx context.Context, id string, startedAt time.Time) (bool, error) {
	var accepted bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var record model.DeploymentRecord
		if err := tx.Select("status", "idempotency_key").Take(&record, "id = ?", id).Error; err != nil {
			return err
		}
		if record.Status != model.DeploymentStatusApproved {
			return nil
		}
		if err := lockCurrentDAGDeploymentAttempt(tx, record.IdempotencyKey); err != nil {
			return err
		}
		res := tx.Model(&model.DeploymentRecord{}).
			Where("id = ? AND status = ?", id, model.DeploymentStatusApproved).
			Updates(map[string]any{
				"status":     model.DeploymentStatusPending,
				"started_at": startedAt,
				"updated_at": startedAt,
			})
		accepted = res.RowsAffected == 1
		return res.Error
	})
	return accepted && err == nil, err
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
func (r *DeploymentRepository) TransitionToFailed(ctx context.Context, id string, fromStatus string, finishedAt time.Time) (bool, error) {
	return r.TransitionToFailedWithMessage(ctx, id, fromStatus, finishedAt, "")
}

func (r *DeploymentRepository) TransitionToFailedWithMessage(ctx context.Context, id string, fromStatus string, finishedAt time.Time, errorMessage string) (bool, error) {
	return transitionDeploymentToFailed(r.db.WithContext(ctx), id, fromStatus, finishedAt, errorMessage)
}

func (r *DeploymentRepository) TransitionStaleToFailed(ctx context.Context, id string, fromStatus string, cutoff, finishedAt time.Time) (bool, error) {
	return r.TransitionStaleToFailedWithMessage(ctx, id, fromStatus, cutoff, finishedAt, "")
}

func (r *DeploymentRepository) TransitionStaleToFailedWithMessage(ctx context.Context, id string, fromStatus string, cutoff, finishedAt time.Time, errorMessage string) (bool, error) {
	return transitionDeploymentToFailed(r.db.WithContext(ctx).Where(activeDeploymentOlderThan, cutoff), id, fromStatus, finishedAt, errorMessage)
}

func transitionDeploymentToFailed(db *gorm.DB, id string, fromStatus string, finishedAt time.Time, errorMessage string) (bool, error) {
	updates := map[string]any{
		"status":      model.DeploymentStatusFailed,
		"finished_at": finishedAt,
		"updated_at":  finishedAt,
		"duration_seconds": gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM (CAST(? AS timestamptz) - started_at))::int) ELSE NULL END",
			finishedAt,
		),
	}
	if errorMessage != "" {
		updates["error_message"] = errorMessage
	}
	res := db.Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", id, fromStatus).
		Where(externalWriteNotUnconfirmed).
		Updates(updates)
	updated := res.Error == nil && res.RowsAffected == 1
	if updated {
		metrics.IncDeploymentResult(model.DeploymentStatusFailed)
	}
	return updated, res.Error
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
	return r.Create(ctx, record)
}

// ExpireStaleApproved 将超过 cutoff 仍停留在 approved 的部署记录收敛为 failed：
// 审批通过后执行 goroutine 丢失（进程崩溃、panic 漏网）时，记录会永久占用
// app+env 在途部署互斥唯一索引，导致该应用该环境无法再发起任何部署；
// 条件写仅命中 approved，避免覆盖其他状态
func (r *DeploymentRepository) ExpireStaleApproved(ctx context.Context, cutoff time.Time) (int64, error) {
	ids, err := r.ExpireStaleApprovedWithMessage(ctx, cutoff, "")
	return int64(len(ids)), err
}

// ExpireStaleApprovedWithMessage 同 ExpireStaleApproved，落库失败原因并返回被收敛记录 ID
// （服务层据此逐条发布终态事件）
func (r *DeploymentRepository) ExpireStaleApprovedWithMessage(ctx context.Context, cutoff time.Time, errorMessage string) ([]string, error) {
	now := time.Now()
	var ids []string
	res := r.db.WithContext(ctx).Raw(`
UPDATE deployment_records SET status = ?, finished_at = ?, updated_at = ?, error_message = ?
WHERE status = ? AND updated_at < ?
RETURNING id`,
		model.DeploymentStatusFailed, now, now, errorMessage, model.DeploymentStatusApproved, cutoff).Scan(&ids)
	if res.Error == nil && len(ids) > 0 {
		metrics.IncDeploymentResult(model.DeploymentStatusFailed)
		metrics.IncStaleApprovedConverged(int64(len(ids)))
	}
	return ids, res.Error
}

const dagDeploymentNodePattern = `^dag:([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}):[0-9]+$`

var dagDeploymentNodeKey = regexp.MustCompile(dagDeploymentNodePattern)

func lockCurrentDAGDeploymentAttempt(tx *gorm.DB, key *string) error {
	if key == nil || !strings.HasPrefix(*key, "dag:") {
		return nil
	}
	parts := dagDeploymentNodeKey.FindStringSubmatch(*key)
	if parts == nil {
		return model.ErrObsoleteDAGDeployment
	}
	var node model.PipelineRunNode
	if err := tx.Select("run_id").Take(&node, "id = ?", parts[1]).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrObsoleteDAGDeployment
		}
		return err
	}
	var run model.PipelineRun
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("provider", "status", "cancel_requested").Take(&run, "id = ?", node.RunID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrObsoleteDAGDeployment
		}
		return err
	}
	if run.Provider != model.PipelineProviderDAG || run.Status != model.PipelineRunStatusRunning || run.CancelRequested {
		return model.ErrObsoleteDAGDeployment
	}
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("status", "attempt", "node_type").Take(&node, "id = ?", parts[1]).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrObsoleteDAGDeployment
		}
		return err
	}
	if node.Status != model.NodeStatusRunning || node.NodeType != model.NodeTypeArgoCDDeploy || *key != "dag:"+parts[1]+":"+strconv.Itoa(node.Attempt) {
		return model.ErrObsoleteDAGDeployment
	}
	return nil
}

type dagDeploymentClosures struct {
	rejected int
	failed   int
}

func (c dagDeploymentClosures) observe() {
	for range c.rejected {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	for range c.failed {
		metrics.IncDeploymentResult(model.DeploymentStatusFailed)
	}
}

func closeUnclaimedDAGDeploymentsTx(tx *gorm.DB, runID string, now time.Time) (dagDeploymentClosures, error) {
	var closures dagDeploymentClosures
	query := `SELECT d.id, d.status FROM deployment_records d
		JOIN pipeline_run_nodes n ON n.id = substring(d.idempotency_key from ?)::uuid
		WHERE d.status IN ? AND `
	args := []any{dagDeploymentNodePattern, []string{model.DeploymentStatusPendingApproval, model.DeploymentStatusApproved}}
	if runID != "" {
		query += `n.run_id = ?`
		args = append(args, runID)
	} else {
		query += `(d.idempotency_key <> 'dag:' || n.id || ':' || n.attempt OR EXISTS (
			SELECT 1 FROM pipeline_runs r WHERE r.id = n.run_id AND (r.cancel_requested OR r.status IN ?)))`
		args = append(args, []string{model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted})
	}
	var records []model.DeploymentRecord
	if err := tx.Raw(query+` ORDER BY d.id FOR UPDATE OF d`, args...).Scan(&records).Error; err != nil {
		return closures, err
	}
	var pending, approved []string
	for _, record := range records {
		if record.Status == model.DeploymentStatusPendingApproval {
			pending = append(pending, record.ID)
		} else {
			approved = append(approved, record.ID)
		}
	}
	if len(pending) > 0 {
		if err := rejectPendingDeploymentsTx(tx, pending, "流水线已结束、取消或已重试", now); err != nil {
			return closures, err
		}
	}
	// Preserve completed approval decisions; only the unclaimed execution is canceled.
	if len(approved) > 0 {
		if err := tx.Model(&model.DeploymentRecord{}).Where("id IN ?", approved).
			Updates(map[string]any{
				"status":        model.DeploymentStatusFailed,
				"error_message": "流水线已结束、取消或已重试",
				"finished_at":   now,
				"updated_at":    now,
			}).Error; err != nil {
			return closures, err
		}
	}
	return dagDeploymentClosures{rejected: len(pending), failed: len(approved)}, nil
}

// CloseUnclaimedDAGDeployments settles abandoned approvals without touching accepted executions.
func (r *DeploymentRepository) CloseUnclaimedDAGDeployments(ctx context.Context, now time.Time) (int64, error) {
	var closures dagDeploymentClosures
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		closures, err = closeUnclaimedDAGDeploymentsTx(tx, "", now)
		return err
	})
	if err != nil {
		return 0, err
	}
	closures.observe()
	return int64(closures.rejected + closures.failed), nil
}

func (r *DeploymentRepository) WithdrawPendingApproval(ctx context.Context, deploymentID string, now time.Time) (bool, error) {
	var updated bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Raw(`SELECT id FROM deployment_records WHERE id = ? AND status = ? FOR UPDATE`, deploymentID,
			model.DeploymentStatusPendingApproval).Scan(&ids).Error; err != nil || len(ids) == 0 {
			return err
		}
		updated = true
		return rejectPendingDeploymentsTx(tx, ids, "部署申请已撤回", now)
	})
	if err == nil && updated {
		metrics.IncDeploymentResult(model.DeploymentStatusRejected)
	}
	return updated && err == nil, err
}

// Keep the deployment locks held until the approval head and its pending steps are closed.
func rejectPendingDeploymentsTx(tx *gorm.DB, deploymentIDs []string, reason string, now time.Time) error {
	var approvalIDs []string
	if err := tx.Raw(`
		UPDATE deployment_approvals SET status = ?, comment = ?, updated_at = ?
		WHERE deployment_id IN ? AND deleted_at IS NULL AND status = ? RETURNING id`,
		model.ApprovalStatusRejected, reason, now, deploymentIDs, model.ApprovalStatusPending).Scan(&approvalIDs).Error; err != nil {
		return err
	}
	if err := closePendingApprovalSteps(tx, approvalIDs, model.StepStatusSkipped, now); err != nil {
		return err
	}
	return tx.Model(&model.DeploymentRecord{}).Where("id IN ?", deploymentIDs).
		Updates(map[string]any{
			"status":        model.DeploymentStatusRejected,
			"error_message": reason,
			"finished_at":   now,
			"updated_at":    now,
		}).Error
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
		// 审批链步骤行（R22）无外键约束，审批单删除后成为永久孤儿——同批先删
		var approvalIDs []string
		if err := tx.Model(&model.DeploymentApproval{}).
			Select("id").
			Where("deployment_id IN ?", ids).
			Pluck("id", &approvalIDs).Error; err != nil {
			return err
		}
		if len(approvalIDs) > 0 {
			if err := tx.Unscoped().
				Where("approval_id IN ?", approvalIDs).
				Delete(&model.ApprovalStep{}).Error; err != nil {
				return err
			}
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
