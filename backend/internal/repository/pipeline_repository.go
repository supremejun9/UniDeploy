package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type PipelineRunListFilter struct {
	PipelineID string
	// ApplicationIDs 可见应用集合过滤（聚合列表资源级隔离）：非 nil 时仅返回
	// 归属这些应用的流水线 run（经 pipelines 表关联）；空 slice 即无可见应用，
	// 返回空列表。nil 表示不过滤（admin 全量）
	ApplicationIDs []string
	Status         string
	CreatedAfter   *time.Time // 仅返回此时间之后创建的构建（仪表盘跳转/时间筛选）
	Page           int
	PageSize       int
}

type PipelineRunListResult struct {
	Items    []model.PipelineRun `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

type PipelineRepository struct {
	db *gorm.DB
}

func NewPipelineRepository(db *gorm.DB) *PipelineRepository {
	return &PipelineRepository{db: db}
}

// Upsert 为应用配置流水线（每个应用一条配置，重复提交即更新），返回是否为新建
func (r *PipelineRepository) Upsert(ctx context.Context, pipeline *model.Pipeline) (bool, error) {
	var existing model.Pipeline
	err := r.db.WithContext(ctx).Where("application_id = ?", pipeline.ApplicationID).First(&existing).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return true, r.db.WithContext(ctx).Create(pipeline).Error
		}
		return false, err
	}
	existing.JenkinsJob = pipeline.JenkinsJob
	existing.JenkinsParams = pipeline.JenkinsParams
	existing.Provider = pipeline.Provider
	existing.NativeConfig = pipeline.NativeConfig
	existing.AutoTrigger = pipeline.AutoTrigger
	// Variables 仅在本次提交显式携带（非 nil）时覆盖：不带 variables 字段的
	// 旧调用方保存配置不会误清空存量全局变量
	if pipeline.Variables != nil {
		existing.Variables = pipeline.Variables
	}
	return false, r.db.WithContext(ctx).Save(&existing).Error
}

func (r *PipelineRepository) FindByID(ctx context.Context, id string) (*model.Pipeline, error) {
	var pipeline model.Pipeline
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&pipeline).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineNotFound
		}
		return nil, err
	}
	return &pipeline, nil
}

func (r *PipelineRepository) FindByApplicationID(ctx context.Context, applicationID string) (*model.Pipeline, error) {
	var pipeline model.Pipeline
	if err := r.db.WithContext(ctx).Where("application_id = ?", applicationID).First(&pipeline).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineNotFound
		}
		return nil, err
	}
	return &pipeline, nil
}

// FindAutoTriggerByRepoURL 找到与仓库 URL 匹配且开启自动触发的流水线
func (r *PipelineRepository) FindAutoTriggerByApplicationIDs(ctx context.Context, applicationIDs []string) ([]model.Pipeline, error) {
	if len(applicationIDs) == 0 {
		return nil, nil
	}
	var pipelines []model.Pipeline
	if err := r.db.WithContext(ctx).
		Where("application_id IN ? AND auto_trigger = ?", applicationIDs, true).
		Find(&pipelines).Error; err != nil {
		return nil, err
	}
	return pipelines, nil
}

func (r *PipelineRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Pipeline{}, "id = ?", id).Error
}

// DeleteByApplication 按应用软删流水线配置（应用删除级联）
func (r *PipelineRepository) DeleteByApplication(ctx context.Context, applicationID string) error {
	return r.db.WithContext(ctx).Delete(&model.Pipeline{}, "application_id = ?", applicationID).Error
}

func (r *PipelineRepository) CreateRun(ctx context.Context, run *model.PipelineRun) error {
	return r.db.WithContext(ctx).Create(run).Error
}

func (r *PipelineRepository) FindRunByID(ctx context.Context, id string) (*model.PipelineRun, error) {
	var run model.PipelineRun
	if err := r.db.WithContext(ctx).
		Preload("Pipeline").
		Where("id = ?", id).
		First(&run).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineRunNotFound
		}
		return nil, err
	}
	return &run, nil
}

// ListAllPipelines 返回所有流水线配置（聚合页用）
func (r *PipelineRepository) ListPipelines(ctx context.Context) ([]model.Pipeline, error) {
	var pipelines []model.Pipeline
	if err := r.db.WithContext(ctx).
		Preload("Application").
		Order("created_at DESC").
		Find(&pipelines).Error; err != nil {
		return nil, err
	}
	return pipelines, nil
}

func (r *PipelineRepository) ListRuns(ctx context.Context, filter PipelineRunListFilter) (*PipelineRunListResult, error) {
	filter.Page = ClampPage(filter.Page)
	filter.PageSize = ClampPageSize(filter.PageSize, 10, 100)
	paged := func() (*PipelineRunListResult, error) {
		return &PipelineRunListResult{Items: []model.PipelineRun{}, Total: 0, Page: filter.Page, PageSize: filter.PageSize}, nil
	}
	// 可见应用集合过滤（聚合列表资源级隔离）：run 经 pipeline_id 关联应用，
	// 子查询限定归属；非 nil 空 slice 即无可见应用，直接空列表（列表语义，不 404）
	if filter.ApplicationIDs != nil {
		if len(filter.ApplicationIDs) == 0 {
			return paged()
		}
	}
	query := r.db.WithContext(ctx).Model(&model.PipelineRun{})
	if filter.PipelineID != "" {
		query = query.Where("pipeline_id = ?", filter.PipelineID)
	}
	if filter.ApplicationIDs != nil {
		query = query.Where("pipeline_id IN (?)", r.db.Model(&model.Pipeline{}).
			Select("id").Where("application_id IN ?", filter.ApplicationIDs))
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.CreatedAfter != nil {
		query = query.Where("created_at >= ?", *filter.CreatedAfter)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.PipelineRun
	if err := query.
		Preload("Pipeline").
		Preload("Pipeline.Application").
		Order("created_at DESC").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	return &PipelineRunListResult{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// UpdateRunStatusIfActive 仅当运行记录仍处于 pending/running 时更新状态，返回是否有行被更新。
// failureDetail 非空时与状态同一次更新写入，保证终态与失败原因原子落库，避免并发覆盖。
func (r *PipelineRepository) UpdateRunStatusIfActive(ctx context.Context, id string, status string, buildID *int, finishedAt *time.Time, failureDetail *model.FailureDetail) (bool, error) {
	updates := map[string]any{
		"status":     status,
		"updated_at": time.Now(),
	}
	if buildID != nil {
		updates["jenkins_build_id"] = *buildID
		updates["started_at"] = time.Now()
	}
	if finishedAt != nil {
		updates["finished_at"] = *finishedAt
		updates["duration_seconds"] = gorm.Expr(
			"CASE WHEN started_at IS NOT NULL THEN GREATEST(0, EXTRACT(EPOCH FROM ($1::timestamptz - started_at))::int) ELSE NULL END",
			*finishedAt,
		)
	}
	if failureDetail != nil {
		updates["failure_detail"] = *failureDetail
	}
	res := r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ? AND status IN ?", id, []string{
			model.PipelineRunStatusPending,
			model.PipelineRunStatusRunning,
		}).
		Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// UpdateRunBuildIDIfEmpty 仅当运行记录处于进行中且尚无构建号时写入构建号（批次 3.3
// 先到先得守卫）：后台队列解析回填与轮询 GetLastBuild 兜底并发时，先写入者生效，
// 后写者不得覆盖既有值。返回是否有行被更新
func (r *PipelineRepository) UpdateRunBuildIDIfEmpty(ctx context.Context, id string, buildID int) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ? AND status IN ? AND (jenkins_build_id = 0 OR jenkins_build_id IS NULL)", id, []string{
			model.PipelineRunStatusPending,
			model.PipelineRunStatusRunning,
		}).
		Updates(map[string]any{
			"jenkins_build_id": buildID,
			"started_at":       time.Now(),
			"updated_at":       time.Now(),
		})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// UpdateRunExternalRef 回填引擎侧外部引用（native 构建的 namespace/job-name）。
// 触发成功后调用，与构建号回填同级别的轻量补偿写；native 轮询/日志定位以此为准
func (r *PipelineRepository) UpdateRunExternalRef(ctx context.Context, id string, ref string) error {
	return r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"external_ref": ref,
			"updated_at":   time.Now(),
		}).Error
}

// ListRunsByStatuses 按状态集合查询构建记录（进程重启后恢复在途构建用）
func (r *PipelineRepository) ListRunsByStatuses(ctx context.Context, statuses []string) ([]model.PipelineRun, error) {
	if len(statuses) == 0 {
		return []model.PipelineRun{}, nil
	}
	var items []model.PipelineRun
	err := r.db.WithContext(ctx).
		Preload("Pipeline").
		Where("status IN ?", statuses).
		Order("created_at ASC").
		Find(&items).Error
	return items, err
}

// SetRunRunningToFailed 将长时间无果的 pending/running 记录置为 failed（轮询超时）
func (r *PipelineRepository) SaveRunLogSnapshot(ctx context.Context, id string, snapshot string) error {
	return r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"log_snapshot": snapshot,
			"updated_at":   time.Now(),
		}).Error
}

// MergeRunParams 向运行记录的 parameters JSONB 原子合并键值（如通用 CI 回调携带的 IMAGE_TAG）
func (r *PipelineRepository) MergeRunParams(ctx context.Context, id string, kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	buf, err := json.Marshal(kv)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"parameters": gorm.Expr("COALESCE(parameters, '{}'::jsonb) || ?::jsonb", string(buf)),
			"updated_at": time.Now(),
		}).Error
}

// FindActiveRunByBuild 按 Jenkins Job 名 + 构建号定位进行中的运行记录（Webhook 回调用）
func (r *PipelineRepository) FindActiveRunByBuild(ctx context.Context, jobName string, buildID int) (*model.PipelineRun, error) {
	var run model.PipelineRun
	err := r.db.WithContext(ctx).
		Joins("JOIN pipelines ON pipelines.id = pipeline_runs.pipeline_id").
		Where("pipelines.jenkins_job_name = ? AND pipeline_runs.jenkins_build_id = ? AND pipeline_runs.status IN ?",
			jobName, buildID, []string{model.PipelineRunStatusPending, model.PipelineRunStatusRunning}).
		Order("pipeline_runs.created_at DESC").
		First(&run).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineRunNotFound
		}
		return nil, err
	}
	return &run, nil
}

// FindLatestActiveByPipeline 返回流水线最新的 pending/running 记录
func (r *PipelineRepository) FindLatestActiveByPipeline(ctx context.Context, pipelineID string) (*model.PipelineRun, error) {
	var run model.PipelineRun
	err := r.db.WithContext(ctx).
		Where("pipeline_id = ? AND status IN ?", pipelineID, []string{
			model.PipelineRunStatusPending,
			model.PipelineRunStatusRunning,
		}).
		Order("created_at DESC").
		First(&run).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineRunNotFound
		}
		return nil, err
	}
	return &run, nil
}

// ListTerminalRunIDsFinishedBefore 返回 finished_at 早于 cutoff 的终态运行 ID
// （按 finished_at 升序，单批 limit），供工作区对象补偿 GC（生产就绪第 19e 项）。
// 用 finished_at 而非 created_at：补偿口径是「终态后经过重试窗口」，排队耗时不计入
func (r *PipelineRepository) ListTerminalRunIDsFinishedBefore(ctx context.Context, cutoff time.Time, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 1000
	}
	var ids []string
	err := r.db.WithContext(ctx).Model(&model.PipelineRun{}).
		Where("status IN ? AND finished_at IS NOT NULL AND finished_at < ?", []string{
			model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted,
		}, cutoff).
		Order("finished_at").
		Limit(limit).
		Pluck("id", &ids).Error
	return ids, err
}

// DeleteFinishedRunsBefore 分批删除 created_at 早于 cutoff 的终态（success/failed/aborted）运行。
// pipeline_run_nodes（含最大 256K 字符/节点的日志快照）与 pipeline_approvals 的
// run_id 外键为 ON DELETE CASCADE（migrations/0042、0044），删 run 即级联清理；
// pending/running 运行不清理（可能仍待恢复/跟踪）
// DeleteFinishedRunsBefore 分批删除 created_at 早于 cutoff 的终态（success/failed/aborted）运行，
// 同批先删其运行节点（含最大 256K 字符/节点的日志快照）与审批单，返回删除的 run 数。
// 子表外键不依赖数据库级联：model 标签无 OnDelete（AutoMigrate 建的约束为 RESTRICT），
// 仅 migrations/0042、0044 的 SQL 声明 CASCADE，显式删除对两类 schema 都安全；
// pending/running 运行不清理（可能仍待恢复/跟踪）
func (r *PipelineRepository) DeleteFinishedRunsBefore(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 1000
	}
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Model(&model.PipelineRun{}).
			Select("id").
			Where("status IN ? AND created_at < ?", []string{
				model.PipelineRunStatusSuccess, model.PipelineRunStatusFailed, model.PipelineRunStatusAborted,
			}, cutoff).
			Order("created_at").
			Limit(batchLimit).
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.Where("run_id IN ?", ids).Delete(&model.PipelineApproval{}).Error; err != nil {
			return err
		}
		if err := tx.Where("run_id IN ?", ids).Delete(&model.PipelineRunNode{}).Error; err != nil {
			return err
		}
		res := tx.Where("id IN ?", ids).Delete(&model.PipelineRun{})
		deleted = res.RowsAffected
		return res.Error
	})
	return deleted, err
}

// FindLastBuildImageRef 最近一次成功构建节点的产物镜像引用（同名 tag 防不滚动
// 去重依据）；排除当前 run，无记录返回空串
func (r *PipelineRepository) FindLastBuildImageRef(ctx context.Context, pipelineID, excludeRunID string) (string, error) {
	var ref string
	q := `
		SELECT n.outputs->>'IMAGE_REF'
		FROM pipeline_run_nodes n
		JOIN pipeline_runs pr ON pr.id = n.run_id
		WHERE pr.pipeline_id = ? AND n.node_type = 'buildkit'
		  AND n.status = 'success' AND n.outputs->>'IMAGE_REF' <> ''`
	args := []any{pipelineID}
	if excludeRunID != "" {
		q += " AND n.run_id <> ?"
		args = append(args, excludeRunID)
	}
	q += "\n\t\tORDER BY n.finished_at DESC NULLS LAST, n.created_at DESC\n\t\tLIMIT 1"
	err := r.db.WithContext(ctx).Raw(q, args...).Scan(&ref).Error
	return ref, err
}
