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
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/repository"
)

// retentionBatchSize 单批删除行数：过大造成长事务锁表，过小浪费往返
const retentionBatchSize = 1000

type RetentionService struct {
	audit    *repository.AuditRepository
	outbox   *repository.OutboxRepository
	artifact *repository.ArtifactRepository
	events   *repository.PlatformEventRepository
	runs     *repository.PipelineRepository
	deploy   *repository.DeploymentRepository
}

func NewRetentionService(audit *repository.AuditRepository, outbox *repository.OutboxRepository,
	artifact *repository.ArtifactRepository, events *repository.PlatformEventRepository,
	runs *repository.PipelineRepository, deploy *repository.DeploymentRepository) *RetentionService {
	return &RetentionService{audit: audit, outbox: outbox, artifact: artifact, events: events, runs: runs, deploy: deploy}
}

// CleanAuditLogs 分批删除 created_at 早于 cutoff（now-olderThan）的审计日志，返回删除总数。
// audit_logs 为只增不删表（审计合规要求仅约束保留期下限，超期数据按策略清理）
func (s *RetentionService) CleanAuditLogs(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "audit_logs", time.Now().Add(-olderThan),
		s.audit.DeleteCreatedBefore)
}

// CleanOutbox 分批删除 updated_at 早于 cutoff 的终态（sent/failed）通知记录，返回删除总数。
// pending/sending 在途记录不清理，避免误删尚未派发的通知
func (s *RetentionService) CleanOutbox(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "notification_outbox", time.Now().Add(-olderThan),
		s.outbox.DeleteTerminalBefore)
}

// CleanArtifacts 分批软删 created_at 早于 cutoff 的制品记录，返回删除总数。
// TTL 默认关闭（ARTIFACT_RETENTION_DAYS=0 时调用方不触发本方法）
func (s *RetentionService) CleanArtifacts(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "artifacts", time.Now().Add(-olderThan),
		s.artifact.DeleteArtifactsCreatedBefore)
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

// CleanDeploymentRecords 分批删除 created_at 早于 cutoff 的终态部署记录，
// 关联审批单同批先物理删除（外键无级联且带软删，软删行同样占用外键引用），
// 返回删除的记录数。非终态（pending/running/approved）不清理
func (s *RetentionService) CleanDeploymentRecords(ctx context.Context, olderThan time.Duration) (int64, error) {
	return s.cleanBatch(ctx, "deployment_records", time.Now().Add(-olderThan),
		s.deploy.DeleteTerminalRecordsBefore)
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
