// retention_service 数据保留策略（R07）：audit_logs（默认 180 天）、
// notification_outbox 终态记录（默认 30 天）、artifacts（可选 TTL，默认关闭）、
// platform_events 已终态事件（默认 30 天）、终态 pipeline_runs 含运行节点/审批单
// （默认 90 天）、终态 deployment_records 含关联审批单（默认 180 天）。
// takeover_tasks/items 不清理：仅用户手动注册接管时写入一次（低频运维记录，
// 量级随人工操作增长而非自动流程，保留价值高于清理收益）。
// 清理为分批幂等删除（每批 1000，单条 DELETE 带 LIMIT），多副本同时执行安全，无租约需求
package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
)

// retentionBatchSize 单批删除行数：过大造成长事务锁表，过小浪费往返
const retentionBatchSize = 1000

type RetentionService struct {
	audit  *repository.AuditRepository
	outbox *repository.OutboxRepository
	// auditOutbox 审计发件箱（生产就绪第 15 项）；可为 nil（未装配时跳过该表清理）
	auditOutbox *repository.AuditOutboxRepository
	artifact    *repository.ArtifactRepository
	events      *repository.PlatformEventRepository
	runs        *repository.PipelineRepository
	deploy      *repository.DeploymentRepository
	// storage 制品物理存储（D2：TTL 清理与墓碑 GC 的物理删除通道）；可为 nil（存储初始化失败形态）
	storage artifact.Storage
	// workspace git_clone 工作区对象存储（19e 补偿 GC）；可为 nil（未配置/初始化失败）
	workspace workspaceObjectStore
}

// workspaceObjectStore 工作区对象删除通道（storage.Client 子集，便于测试注入）
type workspaceObjectStore interface {
	DeletePrefix(ctx context.Context, prefix string) error
}

// SetWorkspaceStore 注入工作区对象存储（19e 补偿 GC）；nil/未启用时跳过
func (s *RetentionService) SetWorkspaceStore(store workspaceObjectStore) {
	s.workspace = store
}

func NewRetentionService(audit *repository.AuditRepository, outbox *repository.OutboxRepository,
	artifact *repository.ArtifactRepository, events *repository.PlatformEventRepository,
	runs *repository.PipelineRepository, deploy *repository.DeploymentRepository,
	storage artifact.Storage) *RetentionService {
	return &RetentionService{audit: audit, outbox: outbox, artifact: artifact, events: events, runs: runs, deploy: deploy, storage: storage}
}

// CleanAuditLogs 分批删除 created_at 早于 cutoff（now-olderThan）的审计日志，返回删除总数。
// audit_logs 为只增不删表（审计合规要求仅约束保留期下限，超期数据按策略清理）
func (s *RetentionService) CleanAuditLogs(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "audit_logs", time.Now().Add(-olderThan),
		s.audit.DeleteCreatedBefore)
}

// SetAuditOutbox 注入审计发件箱仓库（main 装配）
func (s *RetentionService) SetAuditOutbox(r *repository.AuditOutboxRepository) {
	s.auditOutbox = r
}

// CleanAuditOutbox 分批删除终态（sent/failed）审计发件箱行（保留策略与通知发件箱一致）；
// pending/sending 在途不清理
func (s *RetentionService) CleanAuditOutbox(ctx context.Context, olderThan time.Duration) (int64, error) {
	if s.auditOutbox == nil {
		return 0, nil
	}
	return s.cleanBatch(ctx, "audit_outbox", time.Now().Add(-olderThan),
		s.auditOutbox.DeleteTerminalBefore)
}

// CleanOutbox 分批删除 updated_at 早于 cutoff 的终态（sent/failed）通知记录，返回删除总数。
// pending/sending 在途记录不清理，避免误删尚未派发的通知
func (s *RetentionService) CleanOutbox(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "notification_outbox", time.Now().Add(-olderThan),
		s.outbox.DeleteTerminalBefore)
}

// artifactGCGrace 墓碑 GC 宽限期：软删满该时长才对账物理删除，
// 给「记录误删恢复」留窗口；物理失败下轮重试
const artifactGCGrace = 24 * time.Hour

// CleanArtifacts 分批软删 created_at 早于 cutoff 的制品记录并同步物理删除本批对象（D2），
// 返回软删总数。TTL 默认关闭（ARTIFACT_RETENTION_DAYS=0 时调用方不触发本方法）。
// 物理删除逐 key 尽力而为：失败降级告警（对象成为孤儿，由 GcArtifactTombstones
// 下轮按墓碑对账重试），不影响记录软删结果
func (s *RetentionService) CleanArtifacts(ctx context.Context, olderThan time.Duration) (int64, error) {
	total, keys, err := s.cleanBatchKeys(ctx, time.Now().Add(-olderThan), s.artifact.DeleteArtifactsCreatedBefore)
	if len(keys) > 0 && s.storage != nil {
		s.deleteKeysBestEffort(ctx, keys)
	}
	return total, err
}

// CleanPlatformEvents 分批删除 created_at 早于 cutoff 的已终态（sent/failed）平台事件。
// pending/sending 未完成分发的不清理；该表每次部署/审批/节点状态变更均写入，无限增长
func (s *RetentionService) CleanPlatformEvents(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "platform_events", time.Now().Add(-olderThan),
		s.events.DeleteTerminalBefore)
}

// CleanPipelineRuns 分批删除 created_at 早于 cutoff 的终态（success/failed/aborted）构建运行，
// 运行节点（含日志快照）与审批单同批先删（子表外键不依赖数据库级联），返回删除的 run 数。
// pending/running 不清理（可能仍待恢复跟踪）
func (s *RetentionService) CleanPipelineRuns(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "pipeline_runs", time.Now().Add(-olderThan),
		s.runs.DeleteFinishedRunsBefore)
}

// CleanRunWorkspaces 工作区对象补偿 GC（生产就绪第 19e 项）：对终态且 finished_at
// 早于重试窗口的运行删除 runs/<id>/ws.tar.gz。覆盖三条遗留路径——进程在 run 终态
// 后、成功回收前崩溃；成功回收本身失败；失败/中止 run 保留期满。删除幂等
// （对象不存在视为成功），单批 retentionBatchSize 条，剩余留待下轮（每日一轮足够）。
// 单个对象删除失败不中断本批（避免一个坏对象阻塞全部回收），返回首个错误供告警
func (s *RetentionService) CleanRunWorkspaces(ctx context.Context, olderThan time.Duration) (int64, error) {
	if s.workspace == nil || s.runs == nil {
		return 0, nil
	}
	ids, err := s.runs.ListTerminalRunIDsFinishedBefore(ctx, time.Now().Add(-olderThan), retentionBatchSize)
	if err != nil {
		return 0, err
	}
	var deleted int64
	var firstErr error
	for _, id := range ids {
		runID, parseErr := uuid.Parse(id)
		if parseErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("运行 ID 非法 %q: %w", id, parseErr)
			}
			continue
		}
		if err := s.workspace.DeletePrefix(ctx, pipeline.WorkspaceRunPrefix(runID)); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("删除工作区对象失败 run=%s: %w", id, err)
			}
			continue
		}
		deleted++
	}
	metrics.AddRetentionDeleted("pipeline_workspaces", deleted)
	return deleted, firstErr
}

// CleanDeploymentRecords 分批删除 created_at 早于 cutoff 的终态部署记录，
// 关联审批单同批先物理删除（外键无级联且带软删，软删行同样占用外键引用），
// 返回删除的记录数。非终态（pending/running/approved）不清理
func (s *RetentionService) CleanDeploymentRecords(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "deployment_records", time.Now().Add(-olderThan),
		s.deploy.DeleteTerminalRecordsBefore)
}

// GcArtifactTombstones 墓碑对账 GC（D2）：对软删超过宽限期的制品记录逐条物理删除，
// 成功即硬删墓碑行（下轮不再扫描），失败保留等下轮重试。返回硬删的墓碑数。
// 兜底对象：TTL 清理/手动删除/覆盖上传历史中物理删除失败的残留对象
func (s *RetentionService) GcArtifactTombstones(ctx context.Context) (int64, error) {
	if s.storage == nil {
		return 0, nil
	}
	cutoff := time.Now().Add(-artifactGCGrace)
	var gcTotal int64
	for {
		if err := ctx.Err(); err != nil {
			return gcTotal, err
		}
		tombs, err := s.artifact.FindArtifactTombstonesBefore(ctx, cutoff, retentionBatchSize)
		if err != nil {
			return gcTotal, err
		}
		if len(tombs) == 0 {
			return gcTotal, nil
		}
		var hardened []string
		for _, tb := range tombs {
			if ctx.Err() != nil {
				break
			}
			if err := s.storage.Delete(ctx, tb.StorageKey); err != nil {
				// 墓碑保留，下轮重试；不中断其余对象的对账
				continue
			}
			hardened = append(hardened, tb.ID)
		}
		if len(hardened) == 0 {
			// 对象存储不可用或本批全部删除失败时立刻退出，避免同批墓碑反复重扫陷入死循环
			return gcTotal, ctx.Err()
		}
		n, err := s.artifact.HardDeleteArtifactsByID(ctx, hardened)
		gcTotal += n
		if n > 0 {
			metrics.AddRetentionDeleted("artifacts_tombstones", n)
		}
		if err != nil {
			return gcTotal, err
		}
		if len(tombs) < retentionBatchSize {
			return gcTotal, nil
		}
	}
}

// deleteKeysBestEffort 逐 key 物理删除，失败仅告警（对象残留由墓碑 GC 兜底）
func (s *RetentionService) deleteKeysBestEffort(ctx context.Context, keys []string) {
	for _, key := range keys {
		if err := s.storage.Delete(ctx, key); err != nil {
			// logger 由调用侧统一注入？retention 在 service 包内直接用全局 logger
			logger.L.Warn("制品物理删除失败（对象残留，等待墓碑 GC 重试）", zap.String("storage_key", key), zap.Error(err))
		}
	}
}

// cleanBatchKeys 与 cleanBatch 同构，额外收集每批软删记录的存储键（供物理删除）
func (s *RetentionService) cleanBatchKeys(ctx context.Context, cutoff time.Time,
	del func(ctx context.Context, cutoff time.Time, batchLimit int) (int64, []string, error)) (int64, []string, error) {
	var total int64
	var allKeys []string
	for {
		n, keys, err := del(ctx, cutoff, retentionBatchSize)
		total += n
		allKeys = append(allKeys, keys...)
		if n > 0 {
			metrics.AddRetentionDeleted("artifacts", n)
		}
		if err != nil {
			return total, allKeys, err
		}
		if n < retentionBatchSize {
			return total, allKeys, nil
		}
	}
}

// cleanBatch 循环分批删除直到清完（每批 retentionBatchSize 行，单批失败立即返回已删数与错误）
func (s *RetentionService) cleanBatch(ctx context.Context, table string, cutoff time.Time,
	del func(ctx context.Context, cutoff time.Time, batchLimit int) (int64, error)) (int64, error) {
	var total int64
	for {
		n, err := del(ctx, cutoff, retentionBatchSize)
		total += n
		if n > 0 {
			metrics.AddRetentionDeleted(table, n)
		}
		if err != nil {
			return total, err
		}
		if n < retentionBatchSize {
			return total, nil
		}
	}
}
