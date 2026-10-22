package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"gorm.io/gorm"
)

// 编译期接口满足性检查：PipelineRepository 同时承担 DAG 引擎的持久化契约
var _ pipeline.RunStore = (*PipelineRepository)(nil)

// LoadRunGraph 加载运行记录、节点定义与运行时节点行。
// run_nodes 为空（首次执行）时按 defs 初始化全部行：pending + name/type/config 快照。
// 返回的 run.Parameters 已按接口约定合并 pipeline.variables（触发参数优先级更高）
func (r *PipelineRepository) LoadRunGraph(ctx context.Context, runID uuid.UUID) (*model.PipelineRun, []*model.PipelineNode, []*model.PipelineRunNode, error) {
	run, err := r.FindRunByID(ctx, runID.String())
	if err != nil {
		return nil, nil, nil, err
	}
	var defs []*model.PipelineNode
	if err := r.db.WithContext(ctx).
		Where("pipeline_id = ? AND archived = FALSE", run.PipelineID).
		Order("created_at ASC, node_name ASC").
		Find(&defs).Error; err != nil {
		return nil, nil, nil, err
	}
	var runNodes []*model.PipelineRunNode
	if err := r.db.WithContext(ctx).
		Where("run_id = ?", run.ID).
		Order("created_at ASC, node_name ASC").
		Find(&runNodes).Error; err != nil {
		return nil, nil, nil, err
	}
	if len(runNodes) == 0 {
		created := make([]*model.PipelineRunNode, 0, len(defs))
		for _, def := range defs {
			created = append(created, &model.PipelineRunNode{
				RunID:          run.ID,
				NodeID:         def.ID,
				NodeName:       def.NodeName,
				NodeType:       def.NodeType,
				ConfigSnapshot: def.Config,
				Status:         model.NodeStatusPending,
				Outputs:        model.JSONMap{},
			})
		}
		if err := r.db.WithContext(ctx).Create(&created).Error; err != nil {
			return nil, nil, nil, err
		}
		runNodes = created
	}
	// Variables 基底：pipeline.variables 打底，触发参数覆盖同名键（上游 outputs 由引擎再覆盖）
	params := model.ParamMap{}
	if run.Pipeline != nil {
		for k, v := range run.Pipeline.Variables {
			params[k] = fmt.Sprintf("%v", v)
		}
	}
	for k, v := range run.Parameters {
		params[k] = v
	}
	snapshot := *run
	snapshot.Parameters = params
	return &snapshot, defs, runNodes, nil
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

// AppendNodeLog 节点日志追加：单条 UPDATE 原位拼接（log_snapshot || ?），
// 不读回快照，避免读改写竞态与整段重写放大。
// content 原样追加（调用方保证批次以换行结尾）——引擎侧按批次缓冲合并刷盘
// （阈值行数 + 节点终态强制），写库频率从每行一次降为每批次一次
func (r *PipelineRepository) AppendNodeLog(ctx context.Context, nodeRunID uuid.UUID, content string) error {
	return r.db.WithContext(ctx).Model(&model.PipelineRunNode{}).
		Where("id = ?", nodeRunID.String()).
		Updates(map[string]any{
			"log_snapshot": gorm.Expr("COALESCE(log_snapshot, '') || ?", content),
			"updated_at":   time.Now(),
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
// duration_seconds 由 finished_at - started_at 推算
func (r *PipelineRepository) FinishRun(ctx context.Context, runID uuid.UUID, status string) error {
	now := time.Now()
	_, err := r.UpdateRunStatusIfActive(ctx, runID.String(), status, nil, &now, nil)
	return err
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
	var item model.PipelineRunNode
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error; err != nil {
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
