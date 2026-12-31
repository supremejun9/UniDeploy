package eventbus

import (
	"context"
	"strings"
	"sync"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

// SSEHub 进程内 fanout 订阅者（R31）：把事件总线的 deployment/pipeline 事件
// 推送给本副本的活跃 SSE 连接。
//
// 多副本行为（批次 3.4）：事件仍由 leader 分发器投递本副本 hub；装配 RedisSSEBridge
// 后经 publish 钩子广播至全部副本，连非 leader 副本的 SSE 客户端实时可收。
// Redis 未配置时不装配 bridge，退化为仅 leader 副本推送 + 前端 60s 兜底轮询。
type SSEHub struct {
	mu      sync.RWMutex
	conns   map[*sseConn]struct{}
	publish func(Event)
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

// SetPublisher 设置跨副本发布钩子（批次 3.4）：Redis bridge 装配时注入，
// OnEvent 在本地 fanout 后经其广播至其他副本；nil 保持单副本行为不变。
// 装配须在分发循环启动前完成（main 顺序段），无并发写
func (h *SSEHub) SetPublisher(fn func(Event)) {
	h.publish = fn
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
// 快照过滤，非阻塞投递；装配了跨副本发布钩子时广播至其他副本。永不返回
// error——SSE 是尽力而为推送，失败不应触发整条事件退避重试（重试语义只属于
// 落库订阅者：通知/Webhook）
func (h *SSEHub) OnEvent(_ context.Context, evt Event) error {
	// pipeline.node_log 在 hub 层整体跳过：SSE 通道对该 topic 零消费方
	// （实时日志走 WebSocket、历史回看走 log_snapshot API）；node_log 的
	// content 透传经 visible 的空 application_id fail-open 有泄露面（DAG
	// 取消后 resolver 返回空 ID 时全量放行），且一次性 uuid 写入 SSE id:
	// 行会污染 Last-Event-ID 重放锚点。OnEvent 是 hub fanout 唯一入口
	// （publish 钩子仅此处调用，bridge 订阅端 LocalFanout 的消息源头即该
	// publish），单点 return 同时切断本地 fanout 与 Redis bridge 广播
	if evt.Topic == model.TopicPipelineNodeLog {
		return nil
	}
	if !strings.HasPrefix(evt.Topic, "deployment.") &&
		!strings.HasPrefix(evt.Topic, "pipeline.") &&
		!strings.HasPrefix(evt.Topic, "release_train.") {
		return nil
	}
	h.onEventLocal(evt)
	if h.publish != nil {
		h.publish(evt)
	}
	return nil
}

// LocalFanout 仅本地 fanout（bridge 订阅端回调：远端事件不再转发回 Redis）
func (h *SSEHub) LocalFanout(evt Event) { h.onEventLocal(evt) }

// ReplayToConn 断线重放（批次 3.4）：按连接可见性过滤后投递，与实时事件
// 同一通道同一丢弃语义。通道满（实时事件积压未消费）时返回 false 不入队——
// 调用方收到 false 应停止本连接重放，客户端 lastEventId 停在最后送达事件，
// 下次重连从断点续传；重放是尽力而为，窗口内缺口由 60s 兜底轮询补偿。
// 返回是否已处理（入队或不可见跳过；仅通道满未入队返回 false）
func (h *SSEHub) ReplayToConn(conn *sseConn, evt Event) bool {
	if !conn.visible(evt) {
		return true
	}
	select {
	case conn.ch <- evt:
		return true
	default:
		metrics.SSEEventsDroppedTotal.Inc()
		logger.L.Debug("SSE 断线重放通道已满，事件被丢弃",
			zap.String("topic", evt.Topic), zap.String("event", evt.ID))
		return false
	}
}

func (h *SSEHub) onEventLocal(evt Event) {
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
}

// isPlatformGlobalSSETopic 无 application_id 时允许广播给已登录非管理员用户的平台级公共事件白名单（fail-closed）
func isPlatformGlobalSSETopic(topic string) bool {
	switch {
	case strings.HasPrefix(topic, "environment."),
		strings.HasPrefix(topic, "settings."),
		strings.HasPrefix(topic, "system."),
		strings.HasPrefix(topic, "release_train."):
		return true
	default:
		return false
	}
}

// visible 应用可见性判定：快照为 nil（admin）全量放行；
// 非 admin 连接采取 fail-closed：缺失 application_id 时仅放行显式声明的平台级白名单事件
func (c *sseConn) visible(evt Event) bool {
	if c.apps == nil {
		return true
	}
	appID, _ := evt.Payload["application_id"].(string)
	if appID == "" {
		return isPlatformGlobalSSETopic(evt.Topic)
	}
	_, ok := c.apps[appID]
	return ok
}
