package service

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

// decodeJSON JSONValue → 结构体（解析失败静默为空值，通知模板自行兜底）
func decodeJSON(src map[string]any, target any) {
	buf, err := json.Marshal(src)
	if err != nil {
		return
	}
	_ = json.Unmarshal(buf, target)
}

// OutboxDispatcher 通知发件箱派发器：
// 周期领取 pending 通知 → 加载部署记录 → 调用 Notifier 发送 → 回写 sent/failed。
// 下游（钉钉/飞书）抖动时按退避重试，审批人不会因单次网络失败而漏掉待审提醒；
// 进程重启后通知仍在库中，由新进程继续派发。
type OutboxDispatcher struct {
	outbox   *repository.OutboxRepository
	deploys  *repository.DeploymentRepository
	notifier notification.Notifier
	interval time.Duration

	// SendPostWatchAlertFn 可注入的上线后稳定观察窗告警发送钩子（Phase 3.3 装配 Track C1 notification/post_watch.go）。
	SendPostWatchAlertFn func(ctx context.Context, payload map[string]any) error

	lifecycleMu sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	batchWG     sync.WaitGroup
	inFlight    atomic.Bool
}

// SetSendPostWatchAlertFn 注入上线后 5 分钟稳定观察窗异常告警发送钩子。
func (d *OutboxDispatcher) SetSendPostWatchAlertFn(fn func(ctx context.Context, payload map[string]any) error) {
	d.SendPostWatchAlertFn = fn
}

func NewOutboxDispatcher(
	outbox *repository.OutboxRepository,
	deploys *repository.DeploymentRepository,
	notifier notification.Notifier,
) *OutboxDispatcher {
	if notifier == nil {
		notifier = &notification.NoopNotifier{}
	}
	return &OutboxDispatcher{
		outbox:   outbox,
		deploys:  deploys,
		notifier: notifier,
		interval: 5 * time.Second,
	}
}

// Start 阻塞式派发循环（调用方以 go dispatcher.Start(ctx) 启动）；ctx 取消即退出。
// 每轮派发经 safego 隔离 panic：单条通知异常不能打死派发器（否则全部通知停摆）。
// 循环退出与在途批次由 GracefulStop 等待
func (d *OutboxDispatcher) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	d.lifecycleMu.Lock()
	d.cancel = cancel
	d.done = make(chan struct{})
	done := d.done
	d.lifecycleMu.Unlock()
	defer close(done)

	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return
		case <-ticker.C:
			// 单批次防重入：上一轮尚在派发时跳过本次 tick，防止下游抖动时并发批次堆叠
			if !d.inFlight.CompareAndSwap(false, true) {
				continue
			}
			d.batchWG.Add(1)
			batchCtx := runCtx
			safego.Go("outbox.dispatch", func() {
				defer d.inFlight.Store(false)
				defer d.batchWG.Done()
				d.ProcessOnce(batchCtx)
			})
		}
	}
}

// GracefulStop 优雅停止派发器：停止领取新通知，等待派发循环与在途批次退出
// （受 ctx 超时约束）。批次中已领取的通知会尽量完成投递；
// 超时后放弃等待——未投递的记录仍留在库中，重启后继续派发。
// 未启动过或已停止时安全返回（幂等）
func (d *OutboxDispatcher) GracefulStop(ctx context.Context) {
	d.lifecycleMu.Lock()
	cancel := d.cancel
	done := d.done
	d.lifecycleMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		logger.L.Warn("等待通知派发循环退出超时", zap.Error(ctx.Err()))
	}
	batchDone := make(chan struct{})
	go func() {
		d.batchWG.Wait()
		close(batchDone)
	}()
	select {
	case <-batchDone:
	case <-ctx.Done():
		logger.L.Warn("等待通知批次派发完成超时", zap.Error(ctx.Err()))
	}
}

// ProcessOnce 执行一轮派发：刷新积压指标 → 领取 pending → 逐条派发。
// 导出以便测试与外部调度器驱动
func (d *OutboxDispatcher) ProcessOnce(ctx context.Context) {
	// 每轮派发前刷新积压指标（count + 最老滞留时长），供告警判断派发器健康度
	if count, oldestAge, err := d.outbox.OutboxBacklog(ctx); err != nil {
		logger.L.Warn("统计通知积压失败", zap.Error(err))
	} else {
		metrics.SetOutboxPending(count)
		metrics.SetOutboxOldestPendingAge(oldestAge)
	}
	// 终态 failed 条数单独刷新：pending 类告警不覆盖重试耗尽的行，超限即通知已永久丢失
	if failed, err := d.outbox.OutboxFailedCount(ctx); err != nil {
		logger.L.Warn("统计通知终态失败数失败", zap.Error(err))
	} else {
		metrics.SetOutboxFailed(failed)
	}
	rows, err := d.outbox.ClaimPending(ctx, 50)
	if err != nil {
		logger.WithCtx(ctx).Error("领取待派发通知失败", zap.Error(err))
		return
	}
	// 批量预载本批部署记录：同批常有多条通知指向同一部署，IN 查询替代逐条 FindByID；
	// 预载失败降级为逐条查询，不阻断派发。
	// 流水线审批与漂移旁路通知无部署记录，不参与预载
	records, loadErr := d.loadRecords(ctx, rows)
	if loadErr != nil {
		logger.WithCtx(ctx).Warn("批量加载部署记录失败，回退逐条查询", zap.Error(loadErr))
	}
	for i := range rows {
		if ctx.Err() != nil {
			return
		}
		d.dispatch(ctx, &rows[i], records)
	}
}

// loadRecords 去重后批量加载本批通知涉及的部署记录
func (d *OutboxDispatcher) loadRecords(ctx context.Context, rows []model.NotificationOutbox) (map[string]*model.DeploymentRecord, error) {
	seen := make(map[string]struct{}, len(rows))
	ids := make([]string, 0, len(rows))
	for i := range rows {
		if rows[i].Topic == model.OutboxTopicPipelineApprovalRequest ||
			rows[i].Topic == model.OutboxTopicDriftBypass ||
			rows[i].Topic == model.OutboxTopicPostDeployWatch ||
			rows[i].Topic == model.OutboxTopicCredentialExpiry {
			continue // 流水线审批/漂移旁路/上线观察窗/凭证到期预警通知无 UUID 部署记录预载，跳过批量预载
		}
		if _, ok := seen[rows[i].DeploymentID]; ok {
			continue
		}
		seen[rows[i].DeploymentID] = struct{}{}
		ids = append(ids, rows[i].DeploymentID)
	}
	return d.deploys.FindByIDs(ctx, ids)
}

func (d *OutboxDispatcher) dispatch(ctx context.Context, row *model.NotificationOutbox, records map[string]*model.DeploymentRecord) {
	// 单条派发限时，避免单个下游挂起拖住整批；
	// deployment_id 注入派发 ctx：单条通知的全部日志（加载/发送/回写）可按部署记录检索
	sendCtx, cancel := context.WithTimeout(logger.WithDeploymentID(ctx, row.DeploymentID), 15*time.Second)
	defer cancel()

	var sendErr error
	switch row.Topic {
	case model.OutboxTopicApprovalRequest:
		sendErr = d.sendApprovalRequest(sendCtx, row, records)
	case model.OutboxTopicApprovalResult:
		sendErr = d.sendApprovalResult(sendCtx, row, records)
	case model.OutboxTopicDeploymentStatus:
		sendErr = d.sendDeploymentStatus(sendCtx, row, records)
	case model.OutboxTopicPipelineApprovalRequest:
		// 流水线审批申请：无部署记录，直接按 payload 渲染
		sendErr = d.sendPipelineApprovalRequest(sendCtx, row)
	case model.OutboxTopicDriftBypass:
		// 漂移旁路写入归因：无部署记录，直接按 payload 渲染
		sendErr = d.sendDriftBypass(sendCtx, row)
	case model.OutboxTopicPostDeployWatch:
		// 发版后 5 分钟稳定观察窗异常重启/OOM 告警
		sendErr = d.sendPostDeployWatch(sendCtx, row)
	case model.OutboxTopicCredentialExpiry:
		// 基础设施凭证到期预警通知：无部署记录，直接按 payload 渲染企微/飞书/钉钉卡片
		sendErr = d.sendCredentialExpiry(sendCtx, row)
	default:
		logger.L.Warn("未知通知主题，直接标记失败", zap.String("topic", row.Topic), zap.String("id", row.ID))
		sendErr = context.DeadlineExceeded
	}

	if sendErr == nil {
		if err := d.outbox.MarkSent(ctx, row.ID); err != nil {
			logger.L.Error("标记通知已发送失败", zap.String("id", row.ID), zap.Error(err))
		}
		return
	}
	if err := d.outbox.MarkFailed(ctx, row.ID, row.Attempts, sendErr.Error()); err != nil {
		logger.L.Error("标记通知派发失败状态时出错", zap.String("id", row.ID), zap.Error(err))
	}
	metrics.IncOutboxDispatchFailures()
	logger.WithCtx(ctx).Warn("通知派发失败，将按退避重试",
		zap.String("id", row.ID),
		zap.String("topic", row.Topic),
		zap.Int("attempt", row.Attempts+1),
		zap.Error(sendErr),
	)
}

// loadRecord 优先取批量预载结果，缺失时回退单查（部署记录可能刚被清理）
func (d *OutboxDispatcher) loadRecord(ctx context.Context, row *model.NotificationOutbox, records map[string]*model.DeploymentRecord) (*model.DeploymentRecord, error) {
	if records != nil {
		if record, ok := records[row.DeploymentID]; ok {
			return record, nil
		}
	}
	return d.deploys.FindByID(ctx, row.DeploymentID)
}

func (d *OutboxDispatcher) sendApprovalRequest(ctx context.Context, row *model.NotificationOutbox, records map[string]*model.DeploymentRecord) error {
	var payload struct {
		Approvers []string `json:"approvers"`
	}
	decodeOutboxPayload(row.Payload, &payload)
	record, err := d.loadRecord(ctx, row, records)
	if err != nil {
		return err
	}
	if len(payload.Approvers) == 0 && record.Environment != nil {
		// 历史数据无审批人字段：从环境配置回读
		payload.Approvers = record.Environment.DefaultApprovers
	}
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:      model.OutboxTopicApprovalRequest,
		Approvers:  payload.Approvers,
		Deployment: record,
	})
}

func (d *OutboxDispatcher) sendApprovalResult(ctx context.Context, row *model.NotificationOutbox, records map[string]*model.DeploymentRecord) error {
	var payload struct {
		Status  string `json:"status"`
		Comment string `json:"comment"`
	}
	decodeOutboxPayload(row.Payload, &payload)
	record, err := d.loadRecord(ctx, row, records)
	if err != nil {
		return err
	}
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:      model.OutboxTopicApprovalResult,
		Deployment: record,
		Status:     payload.Status,
		Comment:    payload.Comment,
	})
}

func (d *OutboxDispatcher) sendDeploymentStatus(ctx context.Context, row *model.NotificationOutbox, records map[string]*model.DeploymentRecord) error {
	record, err := d.loadRecord(ctx, row, records)
	if err != nil {
		return err
	}
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:      model.OutboxTopicDeploymentStatus,
		Deployment: record,
	})
}

// sendPipelineApprovalRequest 流水线审批节点申请通知：DAG approval 节点无部署记录，
// payload 直接携带流水线名/运行 ID/节点名/审批人/截止时间，渠道按流水线维度渲染
func (d *OutboxDispatcher) sendPipelineApprovalRequest(ctx context.Context, row *model.NotificationOutbox) error {
	var payload struct {
		PipelineName string   `json:"pipeline_name"`
		RunID        string   `json:"run_id"`
		NodeName     string   `json:"node_name"`
		Approvers    []string `json:"approvers"`
		ExpiresAt    string   `json:"expires_at"`
	}
	decodeOutboxPayload(row.Payload, &payload)
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:     model.OutboxTopicPipelineApprovalRequest,
		Approvers: payload.Approvers,
		Pipeline: &notification.PipelineApprovalNotice{
			PipelineName: payload.PipelineName,
			RunID:        payload.RunID,
			NodeName:     payload.NodeName,
			ExpiresAt:    payload.ExpiresAt,
		},
	})
}

func decodeOutboxPayload(payload model.JSONValue, target any) {
	if payload == nil {
		return
	}
	decodeJSON(map[string]any(payload), target)
}

// sendDriftBypass 漂移旁路写入归因通知：payload 携带嫌疑写入者/字段/负责人
func (d *OutboxDispatcher) sendDriftBypass(ctx context.Context, row *model.NotificationOutbox) error {
	var payload struct {
		Application string   `json:"application"`
		Environment string   `json:"environment"`
		Namespace   string   `json:"namespace"`
		PlatformApp string   `json:"platform_app"`
		Manager     string   `json:"manager"`
		Operation   string   `json:"operation"`
		WriteTime   string   `json:"write_time"`
		Fields      []string `json:"fields"`
		Owners      []string `json:"owners"`
	}
	decodeOutboxPayload(row.Payload, &payload)
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:     model.OutboxTopicDriftBypass,
		Approvers: payload.Owners,
		Drift: &notification.DriftBypassNotice{
			Application: payload.Application,
			Environment: payload.Environment,
			Namespace:   payload.Namespace,
			PlatformApp: payload.PlatformApp,
			Manager:     payload.Manager,
			Operation:   payload.Operation,
			WriteTime:   payload.WriteTime,
			Fields:      payload.Fields,
		},
	})
}

func (d *OutboxDispatcher) sendPostDeployWatch(ctx context.Context, row *model.NotificationOutbox) error {
	payload := map[string]any(row.Payload)
	if d.SendPostWatchAlertFn != nil {
		return d.SendPostWatchAlertFn(ctx, payload)
	}
	logger.WithCtx(ctx).Info("上线后稳定观察窗告警已触发（未装配 SendPostWatchAlertFn，跳过外发）",
		zap.String("outbox_id", row.ID),
		zap.String("key", row.DeploymentID),
	)
	return nil
}

func (d *OutboxDispatcher) sendCredentialExpiry(ctx context.Context, row *model.NotificationOutbox) error {
	var notice notification.CredentialExpiryNotice
	decodeOutboxPayload(row.Payload, &notice)
	return d.notifier.Send(ctx, notification.NotificationPayload{
		Topic:            model.OutboxTopicCredentialExpiry,
		CredentialExpiry: &notice,
	})
}
