package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"gorm.io/gorm"
)

// 编译期接口满足性检查：PipelineRepository 同时承担 DAG 引擎的持久化契约
var _ pipeline.RunStore = (*PipelineRepository)(nil)

// ErrRunSnapshotIncomplete 运行节点缺少初始化快照且定义行已缺失：
// 历史行（depends_on 快照为 NULL）重放需回退定义行，定义也缺失时无法重建拓扑，
// 必须显式失败暴露脏数据，禁止默默构造空图成功；流水线无可执行节点定义同属此类
var ErrRunSnapshotIncomplete = errors.New("pipeline run snapshot incomplete")

// errRunNodesInitialized init 事务复查发现 run_nodes 已被并发请求初始化（或唯一索引
// 判定并发双写）：调用方改走快照重建路径，不视为错误
var errRunNodesInitialized = errors.New("pipeline run nodes already initialized")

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
			Where("id = ?", run.ID).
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
//（pipeline.variables 打底、触发参数覆盖）冻结进 run.Parameters——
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
		// 事务内复查：首载判空在事务外，另一方可能已在窗口内完成初始化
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
		for k, v := range run.Parameters {
			frozen[k] = v
		}
		if run.Pipeline != nil {
			for k, v := range run.Pipeline.Variables {
				frozen[k] = fmt.Sprintf("%v", v)
			}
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

// MarkRunStarted pending → running（幂等：已 running/终态时无行更新，视为成功）
func (r *PipelineRepository) MarkRunStarted(ctx context.Context, runID uuid.UUID, startedAt time.Time) error {
	_, err := r.UpdateRunStatusIfActive(ctx, runID.String(), model.PipelineRunStatusRunning, nil, nil, nil)
	return err
}

// UpdateNodeStatus 落节点状态；startedAt/finishedAt 非 nil 才更新，
// externalRef 非空才覆盖；duration_seconds 由起止时间在 SQL 内推算
func (r *PipelineRepository) UpdateNodeStatus(ctx context.Context, nodeRunID uuid.UUID, status string, startedAt, finishedAt *time.Time, externalRef string) error {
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
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - started_at))::int) ELSE NULL END",
			*finishedAt,
		)
	}
	if externalRef != "" {
		updates["external_ref"] = externalRef
	}
	return r.db.WithContext(ctx).Model(&model.PipelineRunNode{}).
		Where("id = ?", nodeRunID.String()).
		Updates(updates).Error
}

// logSnapshotMaxChars 节点日志快照字符上限：超限后保留尾部（最新日志对排障价值更高），
// 防止失控刷屏的节点把单行 JSONB 撑爆（PG 字段无限制，读端与前端才是受害者）
const logSnapshotMaxChars = 262144

// AppendNodeLog 节点日志追加：单条 UPDATE 原位拼接（log_snapshot || ?），
// 不读回快照，避免读改写竞态与整段重写放大；
// 超过 logSnapshotMaxChars 后滚动保留尾部。content 原样追加（调用方保证批次以换行结尾）
func (r *PipelineRepository) AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string) error {
	return r.db.WithContext(ctx).Model(&model.PipelineRunNode{}).
		Where("id = ?", nodeRunID.String()).
		Updates(map[string]any{
			"log_snapshot": gorm.Expr(
				"CASE WHEN COALESCE(LENGTH(log_snapshot), 0) + LENGTH(?) > ? "+
					"THEN RIGHT(COALESCE(log_snapshot, '') || ?, ?) "+
					"ELSE COALESCE(log_snapshot, '') || ? END",
				content, logSnapshotMaxChars, content, logSnapshotMaxChars, content,
			),
			"updated_at": time.Now(),
		}).Error
}

// SaveNodeOutputs 覆盖写节点产出（引擎在节点终态时一次性写）
func (r *PipelineRepository) SaveNodeOutputs(ctx context.Context, nodeRunID uuid.UUID, outputs model.JSONMap) error {
	return r.db.WithContext(ctx).Model(&model.PipelineRunNode{}).
		Where("id = ?", nodeRunID.String()).
		Updates(map[string]any{
			"outputs":    outputs,
			"updated_at": time.Now(),
		}).Error
}

// FinishRun 聚合终态落 pipeline_runs（仅 pending/running 可收敛，幂等防覆盖）；
// duration_seconds 由 finished_at - started_at 推算。
// failed 时从首个失败节点日志提取 [失败] 摘要生成 FailureDetail，供前端失败诊断展示
func (r *PipelineRepository) FinishRun(ctx context.Context, runID uuid.UUID, status string) error {
	now := time.Now()
	var detail *model.FailureDetail
	if status == model.PipelineRunStatusFailed {
		detail = r.dagFailureDetail(ctx, runID.String())
	}
	_, err := r.UpdateRunStatusIfActive(ctx, runID.String(), status, nil, &now, detail)
	return err
}

// PrepareRunRetry 失败重试前置：run 置回 running 并清 failure_detail；
// 非 success 的 run_nodes 重置为 pending（清日志/产出/外部引用/起止时间），
// 使重试后的失败诊断只反映本轮执行。success 节点原样保留（断点续跑的事实源）。
// 仅 failed/aborted 的 run 生效，返回是否发生重置
func (r *PipelineRepository) PrepareRunRetry(ctx context.Context, runID uuid.UUID) (bool, error) {
	var run model.PipelineRun
	if err := r.db.WithContext(ctx).Where("id = ?", runID.String()).First(&run).Error; err != nil {
		return false, err
	}
	if run.Status != model.PipelineRunStatusFailed && run.Status != model.PipelineRunStatusAborted {
		return false, nil
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.PipelineRunNode{}).
			Where("run_id = ? AND status <> ?", runID.String(), model.NodeStatusSuccess).
			Updates(map[string]any{
				"status":          model.NodeStatusPending,
				"log_snapshot":    nil,
				"outputs":         model.JSONMap{},
				"external_ref":    "",
				"started_at":      nil,
				"finished_at":     nil,
				"duration_seconds": nil,
				"updated_at":      time.Now(),
			})
		if res.Error != nil {
			return res.Error
		}
		return tx.Model(&model.PipelineRun{}).
			Where("id = ? AND status IN ?", runID.String(), []string{
				model.PipelineRunStatusFailed,
				model.PipelineRunStatusAborted,
			}).
			Updates(map[string]any{
				"status":         model.PipelineRunStatusRunning,
				"failure_detail": nil,
				"updated_at":     time.Now(),
			}).Error
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// dagFailureDetail 聚合 DAG 失败详情：取最早终态的失败节点，
// 摘要取节点日志最后一行 [失败] 前缀（执行器统一写入格式），缺失时退化为节点名提示
func (r *PipelineRepository) dagFailureDetail(ctx context.Context, runID string) *model.FailureDetail {
	var nodes []model.PipelineRunNode
	if err := r.db.WithContext(ctx).
		Where("run_id = ? AND status = ?", runID, model.NodeStatusFailed).
		Order("finished_at ASC NULLS LAST, created_at ASC").
		Limit(1).
		Find(&nodes).Error; err != nil || len(nodes) == 0 {
		return nil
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
	}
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
