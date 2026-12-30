package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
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
	CreatedBefore  *time.Time // 仅返回此时间之前创建的构建
	Search         string     // 跨页关键字检索（应用名、触发人、运行 ID、分支/Tag 参数）
	// EnvironmentID 环境过滤：经 DAG 部署节点（argocd_deploy）关联的部署记录推导
	// run 的目标环境；仅构建不部署的 run（Jenkins/native、无部署节点的 DAG）不归属
	// 任何环境，加此过滤时不返回
	EnvironmentID string
	Page          int
	PageSize      int
}

type PipelineRunListResult struct {
	Items    []model.PipelineRun `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
}

type PipelineRepository struct {
	db        *gorm.DB
	eventSink EventSink
}

func (r *PipelineRepository) SetEventSink(sink EventSink) { r.eventSink = sink }

func NewPipelineRepository(db *gorm.DB) *PipelineRepository {
	return &PipelineRepository{db: db}
}

// Upsert 为应用（按环境维度）配置流水线（同一 application_id × environment_id 重复提交即更新），返回是否为新建
func (r *PipelineRepository) Upsert(ctx context.Context, pipeline *model.Pipeline) (bool, error) {
	var created bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardApplicationNotDeleting(tx, pipeline.ApplicationID); err != nil {
			return err
		}
		var existing model.Pipeline
		q := tx.Where("application_id = ?", pipeline.ApplicationID)
		if envID := pipeline.EnvID(); envID != "" {
			q = q.Where("environment_id = ?", envID)
		} else {
			q = q.Where("environment_id IS NULL")
		}
		err := q.Take(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			created = true
			return tx.Create(pipeline).Error
		}
		if err != nil {
			return err
		}
		existing.JenkinsJob = pipeline.JenkinsJob
		existing.JenkinsParams = pipeline.JenkinsParams
		existing.Provider = pipeline.Provider
		existing.NativeConfig = pipeline.NativeConfig
		existing.AutoTrigger = pipeline.AutoTrigger
		existing.AutoTriggerTag = pipeline.AutoTriggerTag
		existing.TagFilter = pipeline.TagFilter
		if pipeline.WatchPaths != nil {
			existing.WatchPaths = pipeline.WatchPaths
		}
		if pipeline.Variables != nil {
			existing.Variables = pipeline.Variables
		}
		return tx.Save(&existing).Error
	})
	return created && err == nil, err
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

// FindByApplicationAndEnv 按「应用 × 环境」查询流水线：
//   - environmentID 非空时精确命中该环境的独立流水线；
//   - environmentID 为空时（兼容旧调用）优先返回未绑定环境的默认行，其次按创建时间取最早一条。
func (r *PipelineRepository) FindByApplicationAndEnv(ctx context.Context, applicationID, environmentID string) (*model.Pipeline, error) {
	var pipeline model.Pipeline
	q := r.db.WithContext(ctx).Where("application_id = ?", applicationID)
	if envID := strings.TrimSpace(environmentID); envID != "" {
		q = q.Where("environment_id = ?", envID)
	} else {
		q = q.Order("CASE WHEN environment_id IS NULL THEN 0 ELSE 1 END, created_at ASC")
	}
	if err := q.First(&pipeline).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrPipelineNotFound
		}
		return nil, err
	}
	return &pipeline, nil
}

// FindAutoTriggerByApplicationIDs 找到与仓库 URL 匹配且开启分支自动触发的流水线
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

// FindWebhookTriggerableByApplicationIDs 找到开启了分支自动触发（auto_trigger）或 Tag 自动触发（auto_trigger_tag）的流水线。
func (r *PipelineRepository) FindWebhookTriggerableByApplicationIDs(ctx context.Context, applicationIDs []string) ([]model.Pipeline, error) {
	if len(applicationIDs) == 0 {
		return nil, nil
	}
	var pipelines []model.Pipeline
	if err := r.db.WithContext(ctx).
		Where("application_id IN ? AND (auto_trigger = ? OR auto_trigger_tag = ?)", applicationIDs, true, true).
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
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := guardPipelineMutation(tx, run.PipelineID); err != nil {
			return err
		}
		if err := tx.Create(run).Error; err != nil {
			// 在途互斥部分唯一索引（migrations/0070）兜底：并发触发越过应用层预检时在此拦截
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return model.ErrPipelineRunActiveConflict
			}
			return err
		}
		return nil
	})
}

func guardPipelineMutation(tx *gorm.DB, pipelineID string) error {
	var p model.Pipeline
	if err := tx.Select("application_id").Take(&p, "id = ?", pipelineID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.ErrPipelineNotFound
		}
		return err
	}
	if err := guardApplicationNotDeleting(tx, p.ApplicationID); err != nil {
		return err
	}
	// The initial lookup may precede the transaction that soft-deleted the pipeline.
	var n int64
	if err := tx.Model(&model.Pipeline{}).Where("id = ? AND application_id = ?", pipelineID, p.ApplicationID).Count(&n).Error; err != nil {
		return err
	}
	if n != 1 {
		return model.ErrPipelineNotFound
	}
	return nil
}

func (r *PipelineRepository) FindRunByID(ctx context.Context, id string) (*model.PipelineRun, error) {
	var run model.PipelineRun
	// 历史运行回看需兼容已软删的流水线定义（否则 run.Pipeline 为 nil，鉴权与日志查询会空指针崩溃）
	if err := r.db.WithContext(ctx).
		Preload("Pipeline", func(db *gorm.DB) *gorm.DB { return db.Unscoped() }).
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
		query = query.Where("pipeline_id IN (?)", r.db.Unscoped().Model(&model.Pipeline{}).
			Select("id").Where("application_id IN ?", filter.ApplicationIDs))
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.EnvironmentID != "" {
		// 三路匹配：流水线环境归属（0077）OR 目标环境快照（0071）OR 既有部署记录推导
		snapshot, err := json.Marshal([]string{filter.EnvironmentID})
		if err != nil {
			return nil, err
		}
		query = query.Where(
			"pipeline_id IN (?) OR environment_ids @> ?::jsonb OR id IN (?)",
			r.db.Unscoped().Model(&model.Pipeline{}).Select("id").Where("environment_id = ?", filter.EnvironmentID),
			string(snapshot),
			r.db.Model(&model.PipelineRunNode{}).
				Select("pipeline_run_nodes.run_id").
				Joins("JOIN deployment_records ON deployment_records.id::text = pipeline_run_nodes.external_ref").
				Where("pipeline_run_nodes.node_type = ? AND pipeline_run_nodes.external_ref <> ''", model.NodeTypeArgoCDDeploy).
				Where("deployment_records.environment_id = ?", filter.EnvironmentID))
	}
	if filter.CreatedAfter != nil {
		query = query.Where("created_at >= ?", *filter.CreatedAfter)
	}
	if filter.CreatedBefore != nil {
		query = query.Where("created_at <= ?", *filter.CreatedBefore)
	}
	if kw := strings.TrimSpace(filter.Search); kw != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(kw)
		pat := "%" + escaped + "%"
		appMatchSub := r.db.Unscoped().Model(&model.Pipeline{}).
			Select("pipelines.id").
			Joins("JOIN applications ON applications.id = pipelines.application_id").
			Where("applications.name ILIKE ? ESCAPE '\\'", pat)
		query = query.Where(
			`(application_name ILIKE ? ESCAPE '\' OR triggered_by ILIKE ? ESCAPE '\' OR id::text ILIKE ? ESCAPE '\' OR CAST(jenkins_build_id AS TEXT) ILIKE ? ESCAPE '\' OR COALESCE(parameters->>'TAG', '') ILIKE ? ESCAPE '\' OR COALESCE(parameters->>'GIT_REF', '') ILIKE ? ESCAPE '\' OR COALESCE(parameters->>'BRANCH', '') ILIKE ? ESCAPE '\' OR pipeline_id IN (?))`,
			pat, pat, pat, pat, pat, pat, pat, appMatchSub,
		)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.PipelineRun
	if err := query.
		Preload("Pipeline", func(db *gorm.DB) *gorm.DB { return db.Unscoped() }).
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

// ReserveBuildImage commits before a Job can push. Rollback, failed builds and history pruning never release a committed reference.
func (r *PipelineRepository) ReserveBuildImage(ctx context.Context, runID, nodeRunID string, attempt int, lease pipeline.RunLease, requested string) (string, error) {
	separator := strings.LastIndexByte(requested, ':')
	if separator <= strings.LastIndexByte(requested, '/') || separator <= 0 || separator == len(requested)-1 {
		return "", fmt.Errorf("无效的构建产物镜像引用")
	}
	prefix, tag := requested[:separator+1], requested[separator+1:]
	var chosen string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var id string
		res := tx.Raw(`SELECT id FROM pipeline_runs
			WHERE id = ? AND status = 'running' AND cancel_requested = false
			AND lease_owner = ? AND lease_generation = ? AND lease_expires_at > clock_timestamp()
			FOR UPDATE`, runID, lease.Owner, lease.Generation).Scan(&id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return pipeline.ErrLeaseLost
		}
		res = tx.Raw(`SELECT id FROM pipeline_run_nodes
			WHERE id = ? AND run_id = ? AND attempt = ? AND status = 'running' AND node_type = 'buildkit'
			FOR UPDATE`, nodeRunID, runID, attempt).Scan(&id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return pipeline.ErrLeaseLost
		}
		if err := tx.Raw(`SELECT image_ref FROM build_image_reservations WHERE node_run_id = ? AND attempt = ?`, nodeRunID, attempt).Scan(&chosen).Error; err != nil {
			return err
		}
		if chosen != "" {
			if !strings.HasPrefix(chosen, prefix) {
				return fmt.Errorf("构建镜像仓库已变更，无法恢复原执行代次")
			}
			return nil
		}
		requested = prefix + buildImageTag(tag, 1)
		var last int
		if err := tx.Raw(`SELECT COALESCE(MAX(ordinal), 0) FROM build_image_reservations WHERE requested_ref = ?`, requested).Scan(&last).Error; err != nil {
			return err
		}
		for ordinal := last + 1; ; ordinal++ {
			candidate := prefix + buildImageTag(tag, ordinal)
			res := tx.Exec(`INSERT INTO build_image_reservations (image_ref, node_run_id, attempt, requested_ref, ordinal)
				SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (
					SELECT 1 FROM pipeline_run_nodes WHERE node_type = 'buildkit'
					AND outputs->>'IMAGE_REF' <> '' AND outputs->>'IMAGE_REF' = ?
				) ON CONFLICT (image_ref) DO NOTHING`, candidate, nodeRunID, attempt, requested, ordinal, candidate)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				chosen = candidate
				return nil
			}
		}
	})
	if err != nil {
		return "", err
	}
	return chosen, nil
}

func buildImageTag(tag string, ordinal int) string {
	const maxTagLength = 128
	var suffix string
	if ordinal > 1 {
		suffix = fmt.Sprintf("-%d", ordinal)
	}
	return tag[:min(len(tag), maxTagLength-len(suffix))] + suffix
}

// UpdateSourceTemplate 记录流水线套用模板的溯源信息（ID 与版本号）
func (r *PipelineRepository) UpdateSourceTemplate(ctx context.Context, pipelineID, templateID string, version int) error {
	return r.db.WithContext(ctx).Model(&model.Pipeline{}).
		Where("id = ?", pipelineID).
		Updates(map[string]any{
			"source_template_id":      templateID,
			"source_template_version": version,
		}).Error
}

// ListByEnvironment 列出绑定到指定环境的全部活跃流水线（供模板批量下发预检与执行复用，零 N+1）
func (r *PipelineRepository) ListByEnvironment(ctx context.Context, environmentID string) ([]model.Pipeline, error) {
	var list []model.Pipeline
	if err := r.db.WithContext(ctx).
		Where("environment_id = ?", environmentID).
		Order("created_at ASC").
		Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// CountNodesByPipelineIDs 批量统计一组流水线各自的活跃节点数（单次 GROUP BY 查询）
func (r *PipelineRepository) CountNodesByPipelineIDs(ctx context.Context, pipelineIDs []string) (map[string]int, error) {
	out := make(map[string]int, len(pipelineIDs))
	if len(pipelineIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		PipelineID string `gorm:"column:pipeline_id"`
		Cnt        int    `gorm:"column:cnt"`
	}
	if err := r.db.WithContext(ctx).
		Model(&model.PipelineNode{}).
		Select("pipeline_id, COUNT(*) AS cnt").
		Where("pipeline_id IN ?", pipelineIDs).
		Group("pipeline_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.PipelineID] = row.Cnt
	}
	return out, nil
}
