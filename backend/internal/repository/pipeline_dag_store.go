package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 编译期接口满足性检查：PipelineRepository 同时承担 DAG 引擎的持久化契约
var _ pipeline.RunStore = (*PipelineRepository)(nil)

// ErrRunSnapshotIncomplete 运行节点缺少初始化快照且定义行已缺失：
// 与 pipeline.ErrRunSnapshotIncomplete 共享同一哨兵，便于引擎直接按 errors.Is 收口失败终态
var ErrRunSnapshotIncomplete = pipeline.ErrRunSnapshotIncomplete

// errRunNodesInitialized init 事务复查发现 run_nodes 已被并发请求初始化（或唯一索引
// 判定并发双写）：调用方改走快照重建路径，不视为错误
var errRunNodesInitialized = errors.New("pipeline run nodes already initialized")

// errRunRetryTaken 主行 CAS 命中 0 行：并发另一方已抢到重试执行权（内部哨兵，
// 对外收敛为 false 不视为错误）
var errRunRetryTaken = errors.New("pipeline run retry already taken")

// LoadRunGraph 加载运行记录、节点定义与运行时节点行。
// run_nodes 为空（首次执行）时按 defs 初始化全部行：pending + name/type/config/
// depends_on/timeout 全量快照，并把合并参数（触发参数打底 pipeline.variables）
// 与快照行同事务冻结进 run.Parameters——初始化与定格原子提交，重放只读冻结值。
// run_nodes 已存在（恢复重放/重试）时从快照行重建 defs，不再读活定义——
// 定义被编辑、归档或新增均不影响已触发运行的图拓扑，参数也不再吸收图级变量修改
func (r *PipelineRepository) LoadRunGraph(ctx context.Context, runID uuid.UUID) (*model.PipelineRun, []*model.PipelineNode, []*model.PipelineRunNode, error) {
	run, err := r.FindRunByID(ctx, runID.String())
	if err != nil {
		return nil, nil, nil, err
	}
	runNodes, err := r.findRunNodes(ctx, run.ID)
	if err != nil {
		return nil, nil, nil, err
	}

	var defs []*model.PipelineNode
	var frozen model.ParamMap
	// firstExecution：run_nodes 尚未初始化（含首次初始化空定义的极端态）。
	// init 事务内复查并发初始化（errRunNodesInitialized / 唯一索引冲突）时降级重放
	firstExecution := len(runNodes) == 0
	if firstExecution {
		if defs, runNodes, frozen, err = r.initRunNodesFromDefs(ctx, run); err != nil {
			if !errors.Is(err, errRunNodesInitialized) {
				return nil, nil, nil, err
			}
			// 并发另一方已初始化：按其快照行重建（唯一索引保证行完整）。
			// 参数与其冻结同事务提交，重读运行行避免拿到初始化前的陈旧值
			if runNodes, err = r.findRunNodes(ctx, run.ID); err != nil {
				return nil, nil, nil, err
			}
			if run, err = r.FindRunByID(ctx, runID.String()); err != nil {
				return nil, nil, nil, err
			}
			if defs, err = r.rebuildDefsFromRunNodes(ctx, run, runNodes); err != nil {
				return nil, nil, nil, err
			}
		}
	} else {
		if defs, err = r.rebuildDefsFromRunNodes(ctx, run, runNodes); err != nil {
			return nil, nil, nil, err
		}
	}

	if err := requireVerifiedApprovalHistory(r.db.WithContext(ctx), run.ID); err != nil {
		return nil, nil, nil, err
	}
	params := model.ParamMap{}
	for k, v := range run.Parameters {
		params[k] = v
	}
	if frozen != nil {
		params = frozen
	} else if run.Status == model.PipelineRunStatusPending && len(params) == 0 && run.Pipeline != nil {
		// 冻结救济：升级前已初始化 run_nodes 但参数未合并的存量 pending 运行，
		// 首次加载补冻结（幂等；已冻结的运行参数非空，不会进入本分支被改写）
		for k, v := range run.Pipeline.Variables {
			params[k] = fmt.Sprintf("%v", v)
		}
		if err := r.db.WithContext(ctx).Model(&model.PipelineRun{}).
			Where("id = ? AND status = ? AND NOT cancel_requested AND parameters = '{}'::jsonb", run.ID, model.PipelineRunStatusPending).
			Update("parameters", params).Error; err != nil {
			return nil, nil, nil, err
		}
	}
	snapshot := *run
	snapshot.Parameters = params
	return &snapshot, defs, runNodes, nil
}

// findRunNodes 读取运行节点行（LoadRunGraph 与并发初始化降级路径共用）
func (r *PipelineRepository) findRunNodes(ctx context.Context, runID string) ([]*model.PipelineRunNode, error) {
	var runNodes []*model.PipelineRunNode
	if err := r.db.WithContext(ctx).
		Where("run_id = ?", runID).
		Order("created_at ASC, node_name ASC").
		Find(&runNodes).Error; err != nil {
		return nil, err
	}
	return runNodes, nil
}

// initRunNodesFromDefs 首次执行初始化：读取活定义并在同一事务内批量落 run_nodes
// 全量快照（name/type/config/depends_on/timeout），同时把合并参数
// （pipeline.variables 打底、触发参数覆盖）冻结进 run.Parameters——
// 拓扑快照与变量定格原子提交。定义读取与快照写入同事务，
// 消除「读定义 → 落快照」窗口内定义被改写的漂移。
// 事务内复查 run_nodes 已存在（并发首载竞态）返回 errRunNodesInitialized；
// 唯一索引 uk_pipeline_run_nodes_run_node 拦截复查窗口内仍并发落库的双方。
// 返回 frozen 为本次事务冻结落库的合并参数（调用方直接用作本次加载的参数基底）
func (r *PipelineRepository) initRunNodesFromDefs(ctx context.Context, run *model.PipelineRun) ([]*model.PipelineNode, []*model.PipelineRunNode, model.ParamMap, error) {
	var defs []*model.PipelineNode
	created := make([]*model.PipelineRunNode, 0)
	frozen := model.ParamMap{}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current model.PipelineRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status", "provider", "cancel_requested", "parameters").
			Take(&current, "id = ?", run.ID).Error; err != nil {
			return err
		}
		if current.Provider != model.PipelineProviderDAG || current.CancelRequested ||
			(current.Status != model.PipelineRunStatusPending && current.Status != model.PipelineRunStatusRunning) {
			return fmt.Errorf("%w: run %s", pipeline.ErrRunNotRunnable, run.ID)
		}
		// Cancellation and first initialization serialize on the same run row.
		var existing int64
		if err := tx.Model(&model.PipelineRunNode{}).
			Where("run_id = ?", run.ID).Limit(1).Count(&existing).Error; err != nil {
			return err
		}
		if existing > 0 {
			return errRunNodesInitialized
		}
		if err := tx.
			Where("pipeline_id = ? AND archived = FALSE", run.PipelineID).
			Order("created_at ASC, node_name ASC").
			Find(&defs).Error; err != nil {
			return err
		}
		if len(defs) == 0 {
			// 无活定义（触发预检被绕过）：显式失败而非静默空图——
			// 空图会让引擎立即收敛 success，掩盖配置错误
			return fmt.Errorf("%w: 流水线 %s 无可执行节点定义，拒绝初始化空图",
				ErrRunSnapshotIncomplete, run.PipelineID)
		}
		for _, def := range defs {
			// 顶层克隆：ConfigSnapshot 与 def.Config 脱离引用关系——落库加密钩子
			// 就地改 map，共享引用会把刚解密的定义 config 逆向污染回密文
			snapshot := make(model.JSONMap, len(def.Config))
			for k, v := range def.Config {
				snapshot[k] = v
			}
			deps := make(model.StringSlice, len(def.DependsOn))
			copy(deps, def.DependsOn)
			// 超时指针同样克隆，不与定义行共享 *int
			var timeout *int
			if def.TimeoutSeconds != nil {
				ts := *def.TimeoutSeconds
				timeout = &ts
			}
			created = append(created, &model.PipelineRunNode{
				RunID:                  run.ID,
				NodeID:                 def.ID,
				NodeName:               def.NodeName,
				NodeType:               def.NodeType,
				ConfigSnapshot:         snapshot,
				DependsOnSnapshot:      &deps,
				TimeoutSecondsSnapshot: timeout,
				Status:                 model.NodeStatusPending,
				Outputs:                model.JSONMap{},
			})
		}
		if err := tx.Create(&created).Error; err != nil {
			// 复查窗口内另一方抢先提交：唯一索引冲突，降级重放路径
			if strings.Contains(err.Error(), "uk_pipeline_run_nodes_run_node") {
				return errRunNodesInitialized
			}
			return err
		}
		// 参数冻结与快照初始化同事务提交：pipeline.variables 打底、触发参数覆盖
		if run.Pipeline != nil {
			for k, v := range run.Pipeline.Variables {
				frozen[k] = fmt.Sprintf("%v", v)
			}
		}
		for k, v := range current.Parameters {
			frozen[k] = v
		}
		if err := tx.Model(&model.PipelineRun{}).
			Where("id = ?", run.ID).
			Update("parameters", frozen).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	// BeforeCreate 钩子已就地把快照加密落库；返回的 runNodes 与重读路径
	// （Find 触发 AfterFind 解密）保持同一明文语义
	for _, rn := range created {
		if err := model.DecryptConfigSecrets(rn.ConfigSnapshot); err != nil {
			return nil, nil, nil, err
		}
	}
	return defs, created, frozen, nil
}

// rebuildDefsFromRunNodes 恢复重放：从 run_nodes 快照重建 defs（重放唯一事实源）。
// depends_on 快照为 NULL 的迁移前历史行回退定义行（含 archived 化石——软删行的
// 原依赖仍是该运行初始化时的最近似事实）；定义行也缺失时明确失败。
// 顺序沿用 run_nodes 行序（created_at ASC, node_name ASC，与运行视图查询一致），
// 单次批量初始化的行同 created_at，序即 node_name ASC，重放确定性成立
func (r *PipelineRepository) rebuildDefsFromRunNodes(ctx context.Context, run *model.PipelineRun, runNodes []*model.PipelineRunNode) ([]*model.PipelineNode, error) {
	legacyIDs := make([]string, 0)
	for _, rn := range runNodes {
		if rn.DependsOnSnapshot == nil {
			legacyIDs = append(legacyIDs, rn.NodeID)
		}
	}
	legacyDefs := make(map[string]*model.PipelineNode, len(legacyIDs))
	if len(legacyIDs) > 0 {
		var rows []*model.PipelineNode
		// 不带 archived 过滤：历史行回退的是外键指向的定义行本身
		if err := r.db.WithContext(ctx).
			Where("pipeline_id = ? AND id IN ?", run.PipelineID, legacyIDs).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			legacyDefs[row.ID] = row
		}
	}

	defs := make([]*model.PipelineNode, 0, len(runNodes))
	for _, rn := range runNodes {
		def := &model.PipelineNode{
			ID:         rn.NodeID,
			PipelineID: run.PipelineID,
			NodeName:   rn.NodeName,
			NodeType:   rn.NodeType,
			// 克隆：executor 与重建 defs 不共享快照 map 引用
			Config: make(model.JSONMap, len(rn.ConfigSnapshot)),
		}
		for k, v := range rn.ConfigSnapshot {
			def.Config[k] = v
		}
		if rn.DependsOnSnapshot != nil {
			// 快照行：空数组是真实的「根节点」声明，不可与缺失混淆
			deps := make(model.StringSlice, len(*rn.DependsOnSnapshot))
			copy(deps, *rn.DependsOnSnapshot)
			def.DependsOn = deps
			def.TimeoutSeconds = rn.TimeoutSecondsSnapshot
		} else {
			// 历史行：依赖与超时一并回退定义行
			legacy := legacyDefs[rn.NodeID]
			if legacy == nil {
				return nil, fmt.Errorf("%w: 运行 %s 节点 %s（node_id %s）缺少初始化快照且定义已缺失，无法重放，请检查该定义是否被旁路删除或篡改",
					ErrRunSnapshotIncomplete, run.ID, rn.NodeName, rn.NodeID)
			}
			deps := make(model.StringSlice, len(legacy.DependsOn))
			copy(deps, legacy.DependsOn)
			def.DependsOn = deps
			def.TimeoutSeconds = legacy.TimeoutSeconds
		}
		defs = append(defs, def)
	}
	return defs, nil
}

// MarkRunStarted pending → running（fencing：owner/generation 不匹配或已终态 0 行 →
// ErrLeaseLost；started_at 已有值时保留原值——重放场景不重置计时起点）
func (r *PipelineRepository) MarkRunStarted(ctx context.Context, runID uuid.UUID, startedAt time.Time, lease pipeline.RunLease) error {
	res := r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ? AND lease_owner = ? AND lease_generation = ? AND NOT cancel_requested AND status IN ?",
			runID.String(), lease.Owner, lease.Generation, []string{
				model.PipelineRunStatusPending,
				model.PipelineRunStatusRunning,
			}).
		Updates(map[string]any{
			"status":     model.PipelineRunStatusRunning,
			"started_at": gorm.Expr("COALESCE(started_at, ?)", startedAt),
			"updated_at": time.Now(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		var cancelled bool
		if err := r.db.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM pipeline_runs
			WHERE id = ? AND lease_owner = ? AND lease_generation = ? AND cancel_requested)`,
			runID.String(), lease.Owner, lease.Generation).Scan(&cancelled).Error; err != nil {
			return err
		}
		if cancelled {
			return pipeline.ErrRunCancellationRequested
		}
		return fmt.Errorf("%w: run %s MarkRunStarted", pipeline.ErrLeaseLost, runID)
	}
	return nil
}

func (r *PipelineRepository) fencedNodeUpdate(ctx context.Context, nodeRunID uuid.UUID, lease pipeline.RunLease, updates map[string]any, from []string, stopOnCancel bool, eventStatus string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the run first to serialize with approval decisions, cancellation and lease transfers.
		row := tx.Raw(`SELECT pr.id, pr.pipeline_id, pr.cancel_requested FROM pipeline_runs pr
			JOIN pipeline_run_nodes pn ON pn.run_id = pr.id
			WHERE pn.id = ? AND pr.lease_owner = ? AND pr.lease_generation = ? AND pr.status = ?
			FOR SHARE OF pr`, nodeRunID.String(), lease.Owner, lease.Generation, model.PipelineRunStatusRunning).Row()
		var run model.PipelineRun
		if err := row.Scan(&run.ID, &run.PipelineID, &run.CancelRequested); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: node %s 落库被拒", pipeline.ErrLeaseLost, nodeRunID)
			}
			return err
		}
		if run.CancelRequested && stopOnCancel {
			return pipeline.ErrRunCancellationRequested
		}
		q := tx.Model(&model.PipelineRunNode{}).Where("id = ?", nodeRunID.String())
		if len(from) > 0 {
			q = q.Where("status IN ?", from)
		}
		res := q.Updates(updates)
		if res.Error != nil {
			// 在途互斥部分唯一索引（migrations/0070）：已有同流水线活跃运行时重试转 409 冲突
			var pgErr *pgconn.PgError
			if errors.As(res.Error, &pgErr) && pgErr.Code == "23505" {
				return model.ErrPipelineRunActiveConflict
			}
			return res.Error
		}
		if res.RowsAffected == 0 {
			return pipeline.ErrNodeStateChanged
		}
		if eventStatus == "" || r.eventSink == nil {
			return nil
		}
		var definition model.Pipeline
		if err := tx.Unscoped().Select("application_id").Take(&definition, "id = ?", run.PipelineID).Error; err != nil {
			return err
		}
		return publishDAGNodeStatusTx(tx, r.eventSink, run.ID, definition.ApplicationID, nodeRunID.String(), eventStatus)
	})
}

func publishDAGNodeStatusTx(tx *gorm.DB, sink EventSink, runID, appID, nodeID, status string) error {
	return sink.PublishEventTx(tx, model.TopicPipelineNodeStatus, model.AggregatePipeline, runID, model.JSONValue{
		"run_id": runID, "node_run_id": nodeID, "application_id": appID, "status": status,
	})
}

// UpdateNodeStatus 落节点状态（fencing）；startedAt/finishedAt 非 nil 才更新，
// externalRef 非空才覆盖；duration_seconds 由起止时间在 SQL 内推算
func (r *PipelineRepository) UpdateNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string, lease pipeline.RunLease) error {
	updates := map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}
	if startedAt != nil {
		updates["started_at"] = *startedAt
	}
	if finishedAt != nil {
		updates["finished_at"] = *finishedAt
		updates["duration_seconds"] = gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM (?::timestamptz - started_at))::int) ELSE NULL END",
			*finishedAt,
		)
	}
	if externalRef != "" {
		updates["external_ref"] = externalRef
	}
	from := []string{model.NodeStatusRunning}
	eventStatus := status
	switch status {
	case model.NodeStatusRunning:
		if startedAt != nil {
			from = append(from, model.NodeStatusPending)
		} else {
			eventStatus = "" // Persisting an external reference is not a status transition.
		}
	case model.NodeStatusSkipped:
		from = []string{model.NodeStatusPending}
	}
	stopOnCancel := (status == model.NodeStatusRunning && startedAt != nil) ||
		status == model.NodeStatusFailed ||
		status == model.NodeStatusSuccess ||
		status == model.NodeStatusWarning
	return r.fencedNodeUpdate(ctx, nodeRunID, lease, updates, from, stopOnCancel, eventStatus)
}

// logSnapshotMaxChars 节点日志快照字符上限：超限后保留尾部（最新日志对排障价值更高），
// 防止失控刷屏的节点把单行 JSONB 撑爆（PG 字段无限制，读端与前端才是受害者）
const logSnapshotMaxChars = 262144

// AppendNodeLog 节点日志追加（fencing）：单条 UPDATE 原位拼接（log_snapshot || ?），
// 不读回快照，避免读改写竞态与整段重写放大；
// 超过 logSnapshotMaxChars 后滚动保留尾部。content 原样追加（调用方保证批次以换行结尾）
func (r *PipelineRepository) AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string, lease pipeline.RunLease) error {
	return r.fencedNodeUpdate(ctx, nodeRunID, lease, map[string]any{
		"log_snapshot": gorm.Expr(
			"CASE WHEN COALESCE(LENGTH(log_snapshot), 0) + LENGTH(?) > ? "+
				"THEN RIGHT(COALESCE(log_snapshot, '') || ?, ?) "+
				"ELSE COALESCE(log_snapshot, '') || ? END",
			content, logSnapshotMaxChars, content, logSnapshotMaxChars, content,
		),
		"updated_at": time.Now(),
	}, nil, false, "")
}

// SaveNodeOutputs 覆盖写当前执行的节点产出。
func (r *PipelineRepository) SaveNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap, lease pipeline.RunLease) error {
	return r.fencedNodeUpdate(ctx, nodeRunID, lease, map[string]any{
		"outputs":    outputs,
		"updated_at": time.Now(),
	}, []string{model.NodeStatusRunning}, true, "")
}

// SkipNodePassThrough 原子将 pending 节点置为条件直通跳过（skipped）并记录跳过元数据供重启重放与前端检查器使用。
func (r *PipelineRepository) SkipNodePassThrough(ctx context.Context, nodeRunID uuid.UUID, reason string, finishedAt time.Time, lease pipeline.RunLease) error {
	return r.fencedNodeUpdate(ctx, nodeRunID, lease, map[string]any{
		"status":           model.NodeStatusSkipped,
		"finished_at":      finishedAt,
		"duration_seconds": 0,
		"outputs": model.JSONMap{
			"__skip_mode":   "pass_through",
			"__skip_reason": reason,
		},
		"updated_at": finishedAt,
	}, []string{model.NodeStatusPending}, true, model.NodeStatusSkipped)
}

// FinishRun 聚合终态落 pipeline_runs（fencing：仅本租约持有者且 active 可收敛，
// 幂等防覆盖）；同时消费持久化取消请求（cancel_requested 清 false）并释放租约。
// 同事务收敛附属状态（发现 44）：仍 pending/running 的节点行按引擎级联语义
// 收敛（pending → skipped、running → aborted）、未决审批单收敛 expired——
// 自杀/取消路径的收敛写库可能撞上 DB 故障丢失，终态写入点做最后一道兜底。
// duration_seconds 由 finished_at - started_at 推算。
// failed 时从首个失败节点日志提取 [失败] 摘要生成 FailureDetail，供前端失败诊断展示
func (r *PipelineRepository) FinishRun(ctx context.Context, runID uuid.UUID, status string, lease pipeline.RunLease) (string, error) {
	now := time.Now()
	var closures dagDeploymentClosures
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.PipelineRun
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "pipeline_id", "cancel_requested").
			Where("lease_owner = ? AND lease_generation = ? AND status IN ?", lease.Owner, lease.Generation,
				[]string{model.PipelineRunStatusPending, model.PipelineRunStatusRunning}).Take(&run, "id = ?", runID.String()).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: run %s FinishRun(%s)", pipeline.ErrLeaseLost, runID, status)
			}
			return err
		}
		var err error
		status, closures, err = r.finishDAGRunTx(tx, &run, status, now)
		return err
	})
	if err != nil {
		return "", err
	}
	closures.observe()
	return status, nil
}

// Called with the run row locked: failure committed before cancellation takes precedence.
func (r *PipelineRepository) finishDAGRunTx(tx *gorm.DB, run *model.PipelineRun, status string, now time.Time) (string, dagDeploymentClosures, error) {
	detail, failedNodeID, err := dagFailureDetail(tx, run.ID)
	if err != nil {
		return "", dagDeploymentClosures{}, err
	}
	if detail != nil {
		status = model.PipelineRunStatusFailed
		// 诊断同步回写失败节点行：前端节点详情/日志 Dock 的结构化失败摘要来源
		if err := tx.Model(&model.PipelineRunNode{}).Where("id = ?", failedNodeID).
			Update("failure_detail", detail).Error; err != nil {
			return "", dagDeploymentClosures{}, err
		}
	} else if run.CancelRequested {
		status = model.PipelineRunStatusAborted
	}
	var warningCount int64
	if err := tx.Model(&model.PipelineRunNode{}).
		Where("run_id = ? AND status = ?", run.ID, model.NodeStatusWarning).
		Count(&warningCount).Error; err != nil {
		return "", dagDeploymentClosures{}, err
	}
	updates := map[string]any{
		"status": status, "finished_at": now, "updated_at": now, "failure_detail": detail,
		"has_warning": warningCount > 0, "warning_count": int(warningCount),
		"duration_seconds": gorm.Expr("CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM (?::timestamptz - started_at))::int) END", now),
		"cancel_requested": false, "lease_owner": nil, "lease_expires_at": nil,
	}
	if err := tx.Model(run).Updates(updates).Error; err != nil {
		return "", dagDeploymentClosures{}, err
	}
	var nodes []struct{ ID, Status string }
	if err := tx.Raw(`UPDATE pipeline_run_nodes SET status = CASE WHEN status = ? THEN ? ELSE ? END,
		finished_at = ?, updated_at = ?, duration_seconds = GREATEST(0,
		EXTRACT(EPOCH FROM (?::timestamptz - COALESCE(started_at, created_at)))::int)
		WHERE run_id = ? AND status IN ? RETURNING id, status`,
		model.NodeStatusPending, model.NodeStatusSkipped, model.NodeStatusAborted, now, now, now, run.ID,
		[]string{model.NodeStatusPending, model.NodeStatusRunning}).Scan(&nodes).Error; err != nil {
		return "", dagDeploymentClosures{}, err
	}
	if err := tx.Model(&model.PipelineApproval{}).Where("run_id = ? AND status = ?", run.ID, model.ApprovalStatusPending).
		Updates(map[string]any{"status": model.ApprovalStatusExpired, "updated_at": now}).Error; err != nil {
		return "", dagDeploymentClosures{}, err
	}
	closures, err := closeUnclaimedDAGDeploymentsTx(tx, run.ID, now)
	if err != nil || r.eventSink == nil {
		return status, closures, err
	}
	var definition model.Pipeline
	if err := tx.Unscoped().Select("application_id").Take(&definition, "id = ?", run.PipelineID).Error; err != nil {
		return "", closures, err
	}
	for _, node := range nodes {
		if err := publishDAGNodeStatusTx(tx, r.eventSink, run.ID, definition.ApplicationID, node.ID, node.Status); err != nil {
			return "", closures, err
		}
	}
	topic := model.TopicPipelineFailed
	switch status {
	case model.PipelineRunStatusSuccess:
		topic = model.TopicPipelineSucceeded
	case model.PipelineRunStatusAborted:
		topic = model.TopicPipelineAborted
	}
	return status, closures, r.eventSink.PublishEventTx(tx, topic, model.AggregatePipeline, run.ID, model.JSONValue{
		"run_id": run.ID, "application_id": definition.ApplicationID, "status": status,
	})
}

// AbortUnleasedDAGRun leaves a run with a live owner for that owner to cancel.
func (r *PipelineRepository) AbortUnleasedDAGRun(ctx context.Context, runID string) (bool, error) {
	now := time.Now()
	var updated bool
	var closures dagDeploymentClosures
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.PipelineRun
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "pipeline_id", "cancel_requested").
			Where("id = ? AND provider = ? AND status IN ?", runID, model.PipelineProviderDAG,
				[]string{model.PipelineRunStatusPending, model.PipelineRunStatusRunning}).
			Where("(status = ? OR cancel_requested) AND (lease_expires_at IS NULL OR lease_expires_at < now())", model.PipelineRunStatusPending).
			Take(&run).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		updated = true
		_, closures, err = r.finishDAGRunTx(tx, &run, model.PipelineRunStatusAborted, now)
		return err
	})
	if err == nil {
		closures.observe()
	}
	return updated && err == nil, err
}

// ExpirePendingOfTerminalRuns 清理器兜底（发现 39/44）：所属运行已终态的
// pending 审批单永不再被执行器消费（执行器随运行终态退出），批量收敛 expired
func (r *PipelineRepository) ExpirePendingOfTerminalRuns(ctx context.Context, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Exec(
		`UPDATE pipeline_approvals SET status = ?, updated_at = ?
		 WHERE status = ?
		   AND EXISTS (SELECT 1 FROM pipeline_runs r
		               WHERE r.id = pipeline_approvals.run_id AND r.status IN (?, ?, ?))`,
		model.ApprovalStatusExpired, now, model.ApprovalStatusPending,
		model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted)
	return res.RowsAffected, res.Error
}

// ConvergeNodesOfTerminalRuns 清理器兜底（发现 44）：所属运行已终态但节点行
// 仍 pending/running（终态写入撞上 DB 故障永久丢失的收敛）批量收敛——
// pending → skipped、running → aborted
func (r *PipelineRepository) ConvergeNodesOfTerminalRuns(ctx context.Context, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Exec(
		`UPDATE pipeline_run_nodes SET status = CASE WHEN status = ? THEN ? ELSE ? END,
		        finished_at = ?,
		        duration_seconds = GREATEST(0,
		            EXTRACT(EPOCH FROM (?::timestamptz - COALESCE(started_at, created_at)))::int),
		        updated_at = ?
		 WHERE status IN (?, ?)
		   AND EXISTS (SELECT 1 FROM pipeline_runs r
		               WHERE r.id = pipeline_run_nodes.run_id AND r.status IN (?, ?, ?))`,
		model.NodeStatusPending, model.NodeStatusSkipped, model.NodeStatusAborted,
		now, now, now,
		model.NodeStatusPending, model.NodeStatusRunning,
		model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted)
	return res.RowsAffected, res.Error
}

func requireVerifiedApprovalHistory(tx *gorm.DB, runID string) error {
	var unverified bool
	err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM pipeline_run_nodes n
		WHERE n.run_id = ? AND n.node_type = ? AND n.status = ?
		AND NOT EXISTS (SELECT 1 FROM pipeline_approvals a WHERE a.run_id = n.run_id
			AND a.node_run_id = n.id AND a.attempt = n.attempt AND a.attempt >= 0 AND a.status = ?))`,
		runID, model.NodeTypeApproval, model.NodeStatusSuccess, model.ApprovalStatusApproved).Scan(&unverified).Error
	if err == nil && unverified {
		return pipeline.ErrApprovalHistoryUnverified
	}
	return err
}

// PrepareRunRetry 失败重试前置：run 置回 running 并清 failure_detail；
// 非 success 的 run_nodes 重置为 pending（清日志/产出/外部引用/起止时间），
// 使重试后的失败诊断只反映本轮执行。success 节点原样保留（断点续跑的事实源）。
// 仅 failed/aborted 的 run 生效，返回是否发生重置。
// 主行 CAS 先行且 RowsAffected 必须为 1，为 0（并发另一方已抢到重试）整体回滚、
// 节点一字不动返回 false——重试的唯一执行权由本 CAS 裁定
func (r *PipelineRepository) PrepareRunRetry(ctx context.Context, runID uuid.UUID) (bool, error) {
	var run model.PipelineRun
	if err := r.db.WithContext(ctx).Where("id = ?", runID.String()).First(&run).Error; err != nil {
		return false, err
	}
	if run.Status != model.PipelineRunStatusFailed && run.Status != model.PipelineRunStatusAborted {
		return false, nil
	}
	now := time.Now()
	var closures dagDeploymentClosures
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardPipelineMutation(tx, run.PipelineID); err != nil {
			return err
		}
		res := tx.Model(&model.PipelineRun{}).
			Where("id = ? AND status IN ?", runID.String(), []string{
				model.PipelineRunStatusFailed,
				model.PipelineRunStatusAborted,
			}).
			Updates(map[string]any{
				"status":           model.PipelineRunStatusRunning,
				"failure_detail":   nil,
				"has_warning":      false,
				"warning_count":    0,
				"cancel_requested": false,
				"lease_owner":      nil,
				"lease_expires_at": nil,
				"updated_at":       now,
			})
		if res.Error != nil {
			// 在途互斥部分唯一索引（migrations/0070）：已有同流水线活跃运行时重试转 409 冲突
			var pgErr *pgconn.PgError
			if errors.As(res.Error, &pgErr) && pgErr.Code == "23505" {
				return model.ErrPipelineRunActiveConflict
			}
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errRunRetryTaken
		}
		if err := requireVerifiedApprovalHistory(tx, runID.String()); err != nil {
			return err
		}
		if err := tx.Model(&model.PipelineRunNode{}).
			Where("run_id = ? AND status NOT IN ?", runID.String(), []string{model.NodeStatusSuccess, model.NodeStatusWarning}).
			Updates(map[string]any{
				"status":           model.NodeStatusPending,
				"log_snapshot":     nil,
				"failure_detail":   nil,
				"outputs":          model.JSONMap{},
				"external_ref":     "",
				"started_at":       nil,
				"finished_at":      nil,
				"duration_seconds": nil,
				"attempt":          gorm.Expr("attempt + 1"),
				"updated_at":       now,
			}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.PipelineApproval{}).Where("run_id = ? AND status = ?", runID.String(), model.ApprovalStatusPending).
			Updates(map[string]any{"status": model.ApprovalStatusExpired, "updated_at": now}).Error; err != nil {
			return err
		}
		var err error
		closures, err = closeUnclaimedDAGDeploymentsTx(tx, runID.String(), now)
		return err
	})
	if err != nil {
		if errors.Is(err, errRunRetryTaken) {
			return false, nil
		}
		return false, err
	}
	closures.observe()
	return true, nil
}

// dagFailureDetail 聚合 DAG 失败详情：取最早终态的失败节点，
// 摘要取节点日志最后一行 [失败] 前缀（执行器统一写入格式），缺失时退化为节点名提示；
// 同时返回该节点 ID 供 finishDAGRunTx 把诊断回写到节点行（前端节点级诊断摘要数据源）
func dagFailureDetail(tx *gorm.DB, runID string) (*model.FailureDetail, string, error) {
	var nodes []model.PipelineRunNode
	if err := tx.Select("id", "node_name", "log_snapshot").
		Where("run_id = ? AND status = ?", runID, model.NodeStatusFailed).
		Order("finished_at ASC NULLS LAST, created_at ASC, id ASC").
		Limit(1).
		Find(&nodes).Error; err != nil || len(nodes) == 0 {
		return nil, "", err
	}
	n := nodes[0]
	summary := ""
	logText := ""
	if n.LogSnapshot != nil {
		logText = *n.LogSnapshot
	}
	for _, line := range strings.Split(logText, "\n") {
		if s := strings.TrimSpace(line); strings.HasPrefix(s, "[失败]") {
			summary = strings.TrimSpace(strings.TrimPrefix(s, "[失败]"))
		}
	}
	if summary == "" {
		summary = "节点 " + n.NodeName + " 执行失败，详情见节点日志"
	}
	return &model.FailureDetail{
		Stage:      "执行节点 " + n.NodeName,
		Category:   "server",
		Summary:    summary,
		Suggestion: "查看该节点的完整日志定位根因，修正后重新触发构建",
		Source:     model.SourcePlatform,
		OccurredAt: time.Now(),
	}, n.ID, nil
}

// FindNodesByPipeline 返回流水线的节点定义（编排预检与 LoadRunGraph 共用）；
// archived 行为被引用节点的软删化石，对编排不可见
func (r *PipelineRepository) FindNodesByPipeline(ctx context.Context, pipelineID string) ([]*model.PipelineNode, error) {
	var defs []*model.PipelineNode
	err := r.db.WithContext(ctx).
		Where("pipeline_id = ? AND archived = FALSE", pipelineID).
		Order("created_at ASC, node_name ASC").
		Find(&defs).Error
	return defs, err
}

// FindRunNodesByRun 返回运行的节点明细（节点视图查询）
func (r *PipelineRepository) FindRunNodesByRun(ctx context.Context, runID string) ([]model.PipelineRunNode, error) {
	var items []model.PipelineRunNode
	err := r.db.WithContext(ctx).
		Where("run_id = ?", runID).
		Order("created_at ASC, node_name ASC").
		Find(&items).Error
	return items, err
}

// FindRunNodeByID 按运行节点 ID 取单行（节点日志 WS 定位用）
func (r *PipelineRepository) FindRunNodeByID(ctx context.Context, id string) (*model.PipelineRunNode, error) {
	// 非法 UUID（路径参数伪造）直接按不存在处理，避免 PG 类型错误穿透为 500
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.ErrPipelineRunNodeNotFound
	}
	var item model.PipelineRunNode
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineRunNodeNotFound
		}
		return nil, err
	}
	return &item, nil
}

// ReplaceNodes 编排全量保存（画布语义——请求体为唯一事实源）。
// 同名节点沿用旧 ID 原位更新：pipeline_run_nodes.node_id 外键引用节点行，
// 且运行视图按 node_id 关联 depends_on/坐标，删插会连带历史数据失效。
// 请求中消失的节点：未被运行节点引用的物理删除；被引用的置 archived
// （执行链路与视图一律过滤，历史运行的外键链保持完整）。
func (r *PipelineRepository) ReplaceNodes(ctx context.Context, pipelineID string, defs []*model.PipelineNode) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardPipelineMutation(tx, pipelineID); err != nil {
			return err
		}
		var olds []*model.PipelineNode
		if err := tx.Where("pipeline_id = ?", pipelineID).Find(&olds).Error; err != nil {
			return err
		}
		byName := make(map[string]*model.PipelineNode, len(olds))
		for _, old := range olds {
			byName[old.NodeName] = old
		}
		incoming := make(map[string]struct{}, len(defs))
		creates := make([]*model.PipelineNode, 0, len(defs))
		for _, def := range defs {
			if old, ok := byName[def.NodeName]; ok {
				def.ID = old.ID // 沿用旧 ID，走更新分支
				// map Updates 携带的接收者为空结构体，BeforeUpdate 钩子摸不到 config，
				// 落库加密在此显式执行（幂等，掩码回退的已密文原值不会二次加密）
				if err := model.EncryptConfigSecrets(def.Config); err != nil {
					return err
				}
				updates := map[string]any{
					"node_type":       def.NodeType,
					"config":          def.Config,
					"depends_on":      def.DependsOn,
					"timeout_seconds": def.TimeoutSeconds,
					"position_x":      def.PositionX,
					"position_y":      def.PositionY,
					"updated_at":      time.Now(),
				}
				if old.Archived {
					updates["archived"] = false // 画布重新启用同名节点即复活
				}
				if err := tx.Model(&model.PipelineNode{}).
					Where("id = ?", def.ID).
					Updates(updates).Error; err != nil {
					return err
				}
			} else {
				creates = append(creates, def)
			}
			incoming[def.NodeName] = struct{}{}
		}
		if len(creates) > 0 {
			if err := tx.Create(&creates).Error; err != nil {
				return err
			}
		}
		for _, old := range olds {
			if _, keep := incoming[old.NodeName]; keep {
				continue
			}
			// 未被运行节点引用 → 物理删除；被引用 → 软删（外键与历史视图完整性优先）
			q := tx.Where("pipeline_id = ? AND node_name = ?", pipelineID, old.NodeName).
				Where("NOT EXISTS (SELECT 1 FROM pipeline_run_nodes rn WHERE rn.node_id = pipeline_nodes.id)")
			if err := q.Delete(&model.PipelineNode{}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.PipelineNode{}).
				Where("pipeline_id = ? AND node_name = ?", pipelineID, old.NodeName).
				Updates(map[string]any{"archived": true, "updated_at": time.Now()}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
