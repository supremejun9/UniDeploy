// retention_service 数据保留策略（R07）：audit_logs（默认 180 天）、
// notification_outbox 终态记录（默认 30 天）、artifacts（可选 TTL，默认关闭）。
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
}

func NewRetentionService(audit *repository.AuditRepository, outbox *repository.OutboxRepository, artifact *repository.ArtifactRepository) *RetentionService {
	return &RetentionService{audit: audit, outbox: outbox, artifact: artifact}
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
