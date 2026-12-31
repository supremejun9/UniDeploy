package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

// SSEHandler 服务端事件推送（R31）：GET /api/v1/events/stream
// 订阅事件总线的 deployment/pipeline topic，按用户可见应用过滤。
//
// 多副本行为（批次 3.4）：跨副本推送由 SSEHub 的 Redis 桥承担（main 装配），
// 本 handler 逐条写 id: 行并支持 Last-Event-ID 断线重放；Redis 未配置时
// 客户端可能收不到其他副本的推送，前端以 60s 兜底轮询补偿。
type SSEHandler struct {
	hub      *eventbus.SSEHub
	members  *service.ApplicationMemberService
	replayer SSEEventReplayer
	// drainCh 服务排空广播（SetDrainContext 注入）：http.Server.Shutdown 不取消
	// 在途请求的 context，SSE 长连接等不到 Request.Context 的 Done，会让 Shutdown
	// 等满 10s 超时并打 Error（E5 发现 27）；main 关闭序列先取消排空 ctx 再 Shutdown。
	// nil channel 在 select 中永久阻塞，未装配时行为不变
	drainCh <-chan struct{}
}

// SSEEventReplayer SSE 断线重放依赖抽象（批次 3.4）：与
// *repository.PlatformEventRepository.ListSSEReplayAfter 方法集一致，
// main 经 platformEventReplayer 适配注入（nil = 不启用重放，行为向后兼容）
type SSEEventReplayer interface {
	ReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]eventbus.Event, error)
}

func NewSSEHandler(hub *eventbus.SSEHub, members *service.ApplicationMemberService, replayer SSEEventReplayer) *SSEHandler {
	return &SSEHandler{hub: hub, members: members, replayer: replayer}
}

// SetDrainContext 注入服务排空上下文（关闭序列取消后 SSE 立即退出，连接关闭
// 由客户端 EventSource 自动重连到其他副本兜底）
func (h *SSEHandler) SetDrainContext(ctx context.Context) {
	if ctx == nil {
		return
	}
	h.drainCh = ctx.Done()
}

// platformEventReplayer PlatformEventRepository → SSEEventReplayer 适配器：
// 适配器放 handler 包（依赖接口在本包声明，仓储字段到 eventbus.Event 的转换
// 是 handler 的装配细节，main 无需感知转换逻辑）
type platformEventReplayer struct {
	repo *repository.PlatformEventRepository
}

func (p *platformEventReplayer) ReplayAfter(ctx context.Context, afterEventID string, window time.Duration, limit int) ([]eventbus.Event, error) {
	rows, err := p.repo.ListSSEReplayAfter(ctx, afterEventID, window, limit)
	if err != nil {
		return nil, err
	}
	events := make([]eventbus.Event, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		events = append(events, eventbus.Event{
			ID:            r.ID,
			Topic:         r.Topic,
			AggregateType: r.AggregateType,
			AggregateID:   r.AggregateID,
			Payload:       r.Payload,
			CreatedAt:     r.CreatedAt,
		})
	}
	return events, nil
}

// NewPlatformEventReplayer SSE 断线重放器装配：platform_events 仓储查询适配为重放接口
func NewPlatformEventReplayer(repo *repository.PlatformEventRepository) SSEEventReplayer {
	return &platformEventReplayer{repo: repo}
}

const (
	// sseHeartbeatInterval 心跳间隔：穿透代理/负载均衡的空闲读超时（15s，任务书约定）
	sseHeartbeatInterval = 15 * time.Second
	// sseWriteTimeout 单次写超时：客户端停止读取时断开连接释放资源
	sseWriteTimeout = 10 * time.Second
	// sseReplayWindow 断线重放时间窗：仅补发最近 5 分钟内的窗口事件（批次 3.4），
	// 防异常 anchor 触发大范围重放
	sseReplayWindow = 5 * time.Minute
	// sseReplayLimit 断线重放条数上限（与仓储默认一致）
	sseReplayLimit = 200
)

// sseEventOf 事件总线 topic → SSE event 名与 data（任务书事件格式：
// deployment 类统一 deployment.updated，pipeline 类统一 pipeline.updated）
// 批次 4.14：data 由白名单字段放开为事件 payload 全量透传（仅覆盖 id/topic
// 元字段保证前端解析契约稳定）——事件经 hub 连接级可见性快照过滤后才到达本
// handler（sse.go visible），payload 构造处不含密钥字段（eventbus 包注释约定），
// 全量透传无泄露面扩大；前端据此用 payload 直接 patch 行数据省一次 RTT
func sseEventOf(evt eventbus.Event) (string, string) {
	name := "deployment.updated"
	switch {
	case strings.HasPrefix(evt.Topic, "pipeline."):
		name = "pipeline.updated"
	case strings.HasPrefix(evt.Topic, "release_train."):
		name = "release_train.updated"
	}
	data := make(model.JSONValue, len(evt.Payload)+2)
	for k, v := range evt.Payload {
		data[k] = v
	}
	data["id"] = evt.AggregateID
	data["topic"] = evt.Topic
	b, err := json.Marshal(data)
	if err != nil {
		// 不可达兜底：payload 值均为 JSON 反序列化产物或字面量；保底最小 data
		// 保证 id/topic 元字段仍在（前端解析不悬挂）
		b, _ = json.Marshal(model.JSONValue{"id": evt.AggregateID, "topic": evt.Topic})
	}
	return name, string(b)
}

// Stream SSE 事件流。鉴权走 AuthWS 同款（Authorization 头或 /ws-ticket 换取的
// 一次性 ticket 查询参数——浏览器 EventSource 无法自定义请求头）；
// 权限为登录态即可：事件按应用可见性过滤，无归属信息泄露面
func (h *SSEHandler) Stream(c *gin.Context) {
	user := middleware.GetUser(c)
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.String(http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// 应用可见性快照：连接生命周期内固定；新授权的应用需重连生效（60s 兜底
	// 轮询覆盖该窗口），成员被移除后推送也继续到断开——与轮询语义差异可接受
	var apps map[string]struct{}
	if !user.IsAdmin() {
		ids, err := h.members.VisibleApplicationIDs(c.Request.Context(), user.ID)
		if err != nil {
			response.Fail(c, errx.Internal("加载应用可见性失败"))
			return
		}
		apps = ids
	}

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	// 禁止 Nginx 等反代缓冲事件流
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	conn, events := h.hub.Subscribe(apps)
	defer h.hub.Unsubscribe(conn)

	rc := http.NewResponseController(c.Writer)
	write := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
		if _, err := c.Writer.WriteString(fmt.Sprintf(format, args...)); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// 重连间隔提示 + 立即冲刷响应头，客户端 EventSource 进入 open 态
	if !write("retry: 3000\n\n") {
		return
	}

	// 断线重放（批次 3.4）：客户端重连携带 EventSource 记录的 Last-Event-ID，
	// 补发 anchor 之后窗口内事件（走 hub 通道与实时事件同一可见性/丢弃语义）；
	// 头为空、非法 ID（anchor 已清理）、replayer 未装配或查询失败均静默跳过
	// ——重放尽力而为，60s 兜底轮询补偿。
	// Subscribe 先于重放查询：查询窗口内到达的实时事件会重放+实时双发
	// （前端 react-query 幂等失效兜底），乱序回退 lastEventId 也可能扩大重复
	// 窗口——均为接受的尽力而为语义
	//
	// anchor 取值 header 优先、last_event_id query 兜底：前端换票据重建
	// EventSource 实例（一次性票据原生自动重连必 401，见前端 sse.ts），新实例
	// 不会自动回传 Last-Event-ID 头，前端把已跟踪的最后事件 ID 拼在 query，
	// 保证每次重建都能触发窗口重放
	after := strings.TrimSpace(c.GetHeader("Last-Event-ID"))
	if after == "" {
		after = strings.TrimSpace(c.Query("last_event_id"))
	}
	if after != "" && h.replayer != nil {
		events, err := h.replayer.ReplayAfter(c.Request.Context(), after, sseReplayWindow, sseReplayLimit)
		if err != nil {
			logger.L.Warn("SSE 断线重放查询失败，跳过补发", zap.String("after", after), zap.Error(err))
		} else {
			for _, evt := range events {
				// 通道满即停止本连接重放（ReplayToConn 返回 false）：重放上限
				// 200 大于连接通道容量 32，超发部分静默丢弃无意义；已入队部分
				// 随主循环送出，客户端 lastEventId 停在最后送达事件，下次重连
				// 从断点续传——重放尽力而为，缺口由 60s 兜底轮询补偿
				if !h.hub.ReplayToConn(conn, evt) {
					break
				}
			}
		}
	}

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-h.drainCh:
			return
		case <-heartbeat.C:
			if !write(": ping\n\n") {
				return
			}
		case evt := <-events:
			name, data := sseEventOf(evt)
			// id: 行记录 platform_events 事件 ID：EventSource 断线重连时经
			// Last-Event-ID 头回传，服务端据此补发窗口内缺失事件（批次 3.4）
			if !write("id: %s\nevent: %s\ndata: %s\n\n", evt.ID, name, data) {
				return
			}
		}
	}
}
