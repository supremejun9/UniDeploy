package eventbus

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// 编译期接口满足性检查
var _ pipeline.RunEventSink = (*PipelineEventSink)(nil)

// PipelineEventSink 直推节点日志；持久化状态事件由运行仓库发布。
type PipelineEventSink struct {
	hub      *SSEHub
	resolve  func(ctx context.Context, runID string) string
	appCache sync.Map // runID(string) → applicationID(string)
}

func NewPipelineEventSink(hub *SSEHub, resolve func(ctx context.Context, runID string) string) *PipelineEventSink {
	return &PipelineEventSink{hub: hub, resolve: resolve}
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
