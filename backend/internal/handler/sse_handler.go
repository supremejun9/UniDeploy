package handler

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/response"
)

// SSEHandler 服务端事件推送（R31）：GET /api/v1/events/stream
// 订阅事件总线的 deployment/pipeline topic，按用户可见应用过滤。
//
// 多副本行为声明（任务包 09 禁区）：不做跨副本广播，客户端可能收不到
// 其他副本的推送，前端以 60s 兜底轮询补偿。
type SSEHandler struct {
	hub     *eventbus.SSEHub
	members *service.ApplicationMemberService
}

func NewSSEHandler(hub *eventbus.SSEHub, members *service.ApplicationMemberService) *SSEHandler {
	return &SSEHandler{hub: hub, members: members}
}

const (
	// sseHeartbeatInterval 心跳间隔：穿透代理/负载均衡的空闲读超时（15s，任务书约定）
	sseHeartbeatInterval = 15 * time.Second
	// sseWriteTimeout 单次写超时：客户端停止读取时断开连接释放资源
	sseWriteTimeout = 10 * time.Second
)

// sseEventData SSE 推送体：统一 event 名（deployment.updated / pipeline.updated），
// topic 保留原始事件名供前端区分细粒度语义；
// run_id/node_run_id 仅流水线节点事件携带（DAG 运行画布按节点定位更新）
type sseEventData struct {
	ID            string `json:"id"`
	Status        string `json:"status,omitempty"`
	Topic         string `json:"topic"`
	ApplicationID string `json:"application_id,omitempty"`
	RunID         string `json:"run_id,omitempty"`
	NodeRunID     string `json:"node_run_id,omitempty"`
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
	if user.Role != model.RoleAdmin {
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

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-heartbeat.C:
			if !write(": ping\n\n") {
				return
			}
	case evt := <-events:
		name, data := sseEventOf(evt)
		if !write("event: %s\ndata: {\"id\":%q,\"status\":%q,\"topic\":%q,\"application_id\":%q,\"run_id\":%q,\"node_run_id\":%q}\n\n",
			name, data.ID, data.Status, data.Topic, data.ApplicationID, data.RunID, data.NodeRunID) {
			return
		}
		}
	}
}

// sseEventOf 事件总线 topic → SSE event 名与数据（任务书事件格式：
// deployment 类统一 deployment.updated，pipeline 类统一 pipeline.updated）
func sseEventOf(evt eventbus.Event) (string, sseEventData) {
	data := sseEventData{ID: evt.AggregateID, Topic: evt.Topic}
	if s, ok := evt.Payload["status"].(string); ok {
		data.Status = s
	}
	if s, ok := evt.Payload["application_id"].(string); ok {
		data.ApplicationID = s
	}
	if s, ok := evt.Payload["run_id"].(string); ok {
		data.RunID = s
	}
	if s, ok := evt.Payload["node_run_id"].(string); ok {
		data.NodeRunID = s
	}
	name := "deployment.updated"
	if len(evt.Topic) > 9 && evt.Topic[:9] == "pipeline." {
		name = "pipeline.updated"
	}
	return name, data
}
