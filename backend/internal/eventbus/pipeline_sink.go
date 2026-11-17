package eventbus

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 编译期接口满足性检查
var _ pipeline.RunEventSink = (*PipelineEventSink)(nil)

// PipelineEventSink DAG 引擎的事件出口：
//   - 节点状态变更：落 platform_events 走统一分发链路（SSE / Webhook / 通知，
//     离线消费者也能补齐节点终态）
//   - 节点日志：高频低价值，绕过事件表直推 SSE（避免逐行落表膨胀），
//     历史回看由 pipeline_run_nodes.log_snapshot 承担
//
// application_id 由 resolver 惰性解析并缓存（SSE 按应用可见性过滤必需），
// 解析失败的节点日志事件按全量放行处理（visible 对空 application_id 放行）
type PipelineEventSink struct {
	events   *repository.PlatformEventRepository
	hub      *SSEHub
	resolve  func(ctx context.Context, runID string) string
	appCache sync.Map // runID(string) → applicationID(string)
}

// NewPipelineEventSink 构造；resolve 返回 run 归属的 application_id
func NewPipelineEventSink(events *repository.PlatformEventRepository, hub *SSEHub, resolve func(ctx context.Context, runID string) string) *PipelineEventSink {
	return &PipelineEventSink{events: events, hub: hub, resolve: resolve}
}

// applicationID 解析 run 的应用归属（带缓存；run 数量级有限，无淘汰）
func (s *PipelineEventSink) applicationID(ctx context.Context, runID uuid.UUID) string {
	key := runID.String()
	if v, ok := s.appCache.Load(key); ok {
		id, _ := v.(string)
		return id
	}
	if s.resolve == nil {
		return ""
	}
	appID := s.resolve(ctx, key)
	if appID != "" {
		s.appCache.Store(key, appID)
	}
	return appID
}

// NodeStatusChanged 节点状态事件落表（分发链路广播）
func (s *PipelineEventSink) NodeStatusChanged(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, status string) {
	payload := model.JSONValue{
		"run_id":         runID.String(),
		"node_run_id":    nodeRunID.String(),
		"status":         status,
		"application_id": s.applicationID(ctx, runID),
	}
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.events.Publish(pubCtx, model.TopicPipelineNodeStatus, model.AggregatePipeline, runID.String(), payload); err != nil {
		logger.L.Warn("节点状态事件发布失败", zap.String("run", runID.String()), zap.Error(err))
	}
}

// LogAppended 节点日志直推 SSE（不落事件表；历史回看走 log_snapshot）
func (s *PipelineEventSink) LogAppended(ctx context.Context, runID uuid.UUID, nodeRunID uuid.UUID, line string) {
	evt := Event{
		ID:            uuid.NewString(),
		Topic:         model.TopicPipelineNodeLog,
		AggregateType: model.AggregatePipeline,
		AggregateID:   runID.String(),
		Payload: model.JSONValue{
			"run_id":         runID.String(),
			"node_run_id":    nodeRunID.String(),
			"content":        line,
			"application_id": s.applicationID(ctx, runID),
		},
		CreatedAt: time.Now(),
	}
	if err := s.hub.OnEvent(ctx, evt); err != nil {
		logger.L.Warn("节点日志 SSE 直推失败", zap.String("run", runID.String()), zap.Error(err))
	}
}
