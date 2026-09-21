package eventbus

import (
	"context"
	"strings"
	"sync"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// SSEHub 进程内 fanout 订阅者（R31）：把事件总线的 deployment/pipeline 事件
// 推送给本副本的活跃 SSE 连接。
//
// 多副本行为声明（任务包 09 禁区）：不做跨副本广播——事件由 leader 分发，
// 仅与 leader 建立的 SSE 连接能收到推送；其他副本的客户端依赖前端 60s
// 兜底轮询补偿。Redis Pub/Sub 广播待任务包 08 落地后按需加。
type SSEHub struct {
	mu    sync.RWMutex
	conns map[*sseConn]struct{}
}

// sseConn 单条 SSE 连接的订阅状态：
// apps 为该用户可见应用 ID 快照（连接建立时加载，nil 表示 admin 全量可见）；
// 通道容量 32，消费过慢时事件被丢弃（计 SSEEventsDroppedTotal），靠兜底轮询补偿
type sseConn struct {
	ch   chan Event
	apps map[string]struct{}
}

func NewSSEHub() *SSEHub {
	return &SSEHub{conns: make(map[*sseConn]struct{})}
}

// Subscribe 注册连接：apps 为用户可见应用 ID 集合（nil=全量）；返回连接句柄与事件通道
func (h *SSEHub) Subscribe(apps map[string]struct{}) (*sseConn, <-chan Event) {
	conn := &sseConn{ch: make(chan Event, 32), apps: apps}
	h.mu.Lock()
	h.conns[conn] = struct{}{}
	metrics.SSEClients.Set(float64(len(h.conns)))
	h.mu.Unlock()
	return conn, conn.ch
}

// Unsubscribe 注销连接（handler 的 defer 清理路径）
func (h *SSEHub) Unsubscribe(conn *sseConn) {
	h.mu.Lock()
	delete(h.conns, conn)
	metrics.SSEClients.Set(float64(len(h.conns)))
	h.mu.Unlock()
}

// Name 订阅者名（分发日志用）
func (h *SSEHub) Name() string { return "sse" }

// OnEvent fanout：只转发 deployment./pipeline. 前缀事件，按各连接的应用可见性
// 快照过滤，非阻塞投递。永不返回 error——SSE 是尽力而为推送，失败不应触发
// 整条事件退避重试（重试语义只属于落库订阅者：通知/Webhook）
func (h *SSEHub) OnEvent(_ context.Context, evt Event) error {
	if !strings.HasPrefix(evt.Topic, "deployment.") && !strings.HasPrefix(evt.Topic, "pipeline.") {
		return nil
	}
	h.mu.RLock()
	conns := make([]*sseConn, 0, len(h.conns))
	for conn := range h.conns {
		conns = append(conns, conn)
	}
	h.mu.RUnlock()

	for _, conn := range conns {
		if !conn.visible(evt) {
			continue
		}
		select {
		case conn.ch <- evt:
		default:
			metrics.SSEEventsDroppedTotal.Inc()
			logger.L.Debug("SSE 客户端消费过慢，事件被丢弃",
				zap.String("topic", evt.Topic), zap.String("event", evt.ID))
		}
	}
	return nil
}

// visible 应用可见性判定：快照为 nil（admin）全量放行；
// payload.application_id 缺失的事件视为平台级，放行（前端自行降级处理）
func (c *sseConn) visible(evt Event) bool {
	if c.apps == nil {
		return true
	}
	appID, _ := evt.Payload["application_id"].(string)
	if appID == "" {
		return true
	}
	_, ok := c.apps[appID]
	return ok
}
