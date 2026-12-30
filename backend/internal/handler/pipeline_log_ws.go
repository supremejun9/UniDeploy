package handler

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/redact"
	"github.com/unideploy/unideploy/pkg/response"
	"github.com/unideploy/unideploy/pkg/safego"
)

// 构建日志 WS 的时序参数
const (
	wsWriteTimeout    = 10 * time.Second
	wsPingInterval    = 30 * time.Second
	wsPodWaitTick     = 3 * time.Second // 排队中等待 Pod 出现的查询间隔
	logSourceGit      = "git-clone"     // init 容器：代码拉取
	logSourceBuildkit = "buildkit"      // 主容器：构建推送
	logSourceSnapshot = "snapshot"      // 终态快照（合并文本）
	logSourceMain     = "main"          // shell 节点单容器
)

// nodeContainers 节点类型 → K8s Job 容器跟随顺序（日志顺序 = 构建顺序）。
// git_clone 与 ssh_deploy 同为单容器 Job（主容器 main），此前漏配导致
// 两类节点在 WS 上被误判为无日志流（ws_unsupported 降级轮询）
func nodeContainers(nodeType string) []string {
	switch nodeType {
	case model.NodeTypeBuildKit:
		return []string{logSourceGit, logSourceBuildkit}
	case model.NodeTypeShell, model.NodeTypeGitClone, model.NodeTypeSSHDeploy,
		model.NodeTypeJavaCompile, model.NodeTypeMurphySecScan, model.NodeTypeCodeQLScan, model.NodeTypeSonarQubeScan:
		return []string{logSourceMain}
	}
	return nil
}

// nativeLogSource 构建日志的数据面依赖（*native.Client 满足）：抽接口以便
// handler 单测注入内存数据面，不依赖真实集群
type nativeLogSource interface {
	JobPod(ctx context.Context, jobName string) (*corev1.Pod, error)
	FollowContainerLog(ctx context.Context, podName string, container string) (io.ReadCloser, error)
	GetJob(ctx context.Context, name string) (*batchv1.Job, error)
}

// nativeSource 按资源引用解析日志数据面与纯 Job 名：解析器可用时按环境前缀
// 回源构建集群；否则整体引用即 Job 名走默认数据面（历史注入方式）
func (h *PipelineHandler) nativeSource(ctx context.Context, locator string) (nativeLogSource, string, error) {
	if h.nativeResolver != nil {
		return h.nativeResolver.Client(ctx, locator)
	}
	if h.nativeLogs != nil {
		return h.nativeLogs, locator, nil
	}
	return nil, "", fmt.Errorf("native 日志数据面未配置")
}

// WS 帧协议：log 逐行日志 / status 运行状态 / done 终态 / error 错误（前端降级轮询）
type wsFrame struct {
	Type      string `json:"type"`
	Container string `json:"container,omitempty"`
	Content   string `json:"content,omitempty"`
	Status    string `json:"status,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// isAllowedWSOrigin 校验 WebSocket 握手 Origin：
// 放行无 Origin 头（服务端/非浏览器客户端）、CORS_ORIGINS 白名单以及同源请求（Origin.Host == Request.Host，忽略大小写）。
func isAllowedWSOrigin(r *http.Request, allowed map[string]struct{}) bool {
	origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
	if origin == "" {
		return true
	}
	if _, ok := allowed[origin]; ok {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) {
		return true
	}
	if xfHost := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); xfHost != "" {
		return strings.EqualFold(u.Host, xfHost)
	}
	return false
}

// NewLogWSUpgrader 构建日志 WS 升级器：跨域白名单放行 CORS_ORIGINS 配置的前端源及同源请求，
// 无 Origin 头（同源/服务端客户端）放行
func NewLogWSUpgrader(allowedOrigins []string) websocket.Upgrader {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(strings.TrimSpace(o), "/")] = struct{}{}
	}
	return websocket.Upgrader{
		ReadBufferSize:  8192,
		WriteBufferSize: 8192,
		CheckOrigin: func(r *http.Request) bool {
			return isAllowedWSOrigin(r, allowed)
		},
	}
}

// StreamRunLogsWS 构建日志 WebSocket：
//   - native：直连集群流式跟随 git-clone → buildkit 两容器日志，终态推 done；
//     Pod 未调度时先推 status 帧并等待，排队/构建全程无日志丢失窗口
//   - jenkins：握手后推 error 帧（ws_unsupported）即关闭，前端降级现有增量轮询
//   - 已终态的 native 记录：直接回放日志快照 + done，不依赖集群（Job 可能已被 TTL 清理）
//
// 鉴权走 AuthWS（Authorization 头或 /ws-ticket 一次性票据），本 handler 内完成
// 归属校验与权限断言
//
//	@Summary		构建日志 WebSocket
//	@Description	升级为 WebSocket 实时推送构建日志：native 构建直连集群流式跟随，
//	@Description	jenkins 构建返回 ws_unsupported 由前端降级轮询。文本帧 JSON：
//	@Description	{type:"log",container,content} / {type:"status",status} / {type:"done",status} / {type:"error",reason}
//	@Tags			流水线
//	@Param			id		path	string	true	"运行记录 ID（UUID）"
//	@Param			ticket	query	string	true	"一次性连接票据（先调 GET /api/v1/ws-ticket 获取，60 秒有效）"
//	@Success		101		{string}	string	"切换为 WebSocket"
//	@Failure		401		{object}	response.ErrorEnvelope	"鉴权失败"
//	@Router			/api/v1/pipeline-runs/{id}/logs/ws [get]
func (h *PipelineHandler) StreamRunLogsWS(c *gin.Context) {
	if !h.requirePipelineRunVisible(c, c.Param("id")) {
		return
	}
	// 权限断言（perm.Require 中间件已保证 pipelines:view；guard 为空时依赖中间件）
	if h.guard != nil && !h.guard.Has(c, model.PermPipelinesView) {
		response.Fail(c, errx.Forbidden("缺少流水线查看权限"))
		return
	}
	run, err := h.svc.GetRunStatus(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	active := run.Status == model.PipelineRunStatusPending || run.Status == model.PipelineRunStatusRunning
	h.dialWS(c, func(conn *websocket.Conn) {
		h.runLogSession(conn, run, active)
	})
}

// StreamNodeLogsWS DAG 节点日志 WebSocket：按 run_node 的 external_ref 直连
// 集群跟随该节点 Job 的容器日志；终态节点回放 log_snapshot，不依赖集群。
// argocd_deploy 等无 K8s Job 的节点类型推 error 帧（ws_unsupported）即关闭，
// 前端降级展示快照/轮询。鉴权与 run 级日志 WS 一致（AuthWS + ws-ticket）
//
//	@Summary		节点日志 WebSocket
//	@Description	升级为 WebSocket 实时推送单个 DAG 节点的日志：shell/buildkit 节点
//	@Description	直连集群跟随容器流，终态回放快照；无 K8s Job 的节点返回 ws_unsupported。
//	@Description	文本帧 JSON：{type:"log",container,content} / {type:"status",status} /
//	@Description	{type:"done",status} / {type:"error",reason}
//	@Tags			流水线
//	@Param			id		path	string	true	"运行节点 ID（pipeline_run_nodes.id，UUID）"
//	@Param			ticket	query	string	true	"一次性连接票据（先调 GET /api/v1/ws-ticket 获取，60 秒有效）"
//	@Success		101		{string}	string	"切换为 WebSocket"
//	@Failure		401		{object}	response.ErrorEnvelope	"鉴权失败"
//	@Failure		404		{object}	response.ErrorEnvelope	"运行节点不存在"
//	@Router			/api/v1/pipeline-run-nodes/{id}/logs/ws [get]
func (h *PipelineHandler) StreamNodeLogsWS(c *gin.Context) {
	node, err := h.svc.GetRunNode(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	if !h.requirePipelineRunVisible(c, node.RunID) {
		return
	}
	if h.guard != nil && !h.guard.Has(c, model.PermPipelinesView) {
		response.Fail(c, errx.Forbidden("缺少流水线查看权限"))
		return
	}
	h.dialWS(c, func(conn *websocket.Conn) {
		h.nodeLogSession(conn, node)
	})
}

// nodeLogSession 节点日志会话体：终态/无流类型回放快照；活跃的 K8s Job 类节点流式跟随
func (h *PipelineHandler) nodeLogSession(conn *websocket.Conn, node *model.PipelineRunNode) {
	containers := nodeContainers(node.NodeType)
	active := node.Status == model.NodeStatusPending || node.Status == model.NodeStatusRunning
	if !active || containers == nil {
		if active {
			// 无 K8s Job 的节点类型（argocd_deploy 等）：明确告知前端降级
			_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "ws_unsupported"})
			return
		}
		_ = h.writeFrame(conn, wsFrame{Type: "status", Status: node.Status})
		if node.LogSnapshot != nil {
			for _, line := range strings.Split(strings.TrimSuffix(*node.LogSnapshot, "\n"), "\n") {
				if line == "" {
					continue
				}
				if !h.writeFrame(conn, wsFrame{Type: "log", Container: logSourceSnapshot, Content: line}) {
					return
				}
			}
		}
		_ = h.writeFrame(conn, wsFrame{Type: "done", Status: node.Status})
		return
	}
	if node.ExternalRef == "" {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "missing_external_ref"})
		return
	}
	// 直连 SSH 部署无 K8s Job/Pod，告知前端降级使用快照/轮询日志，避免进入 waitPod 死循环轮询 K8s
	if strings.HasPrefix(node.ExternalRef, "direct:") {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "ws_unsupported"})
		return
	}
	h.streamNativeRun(conn, node.ExternalRef, node.Status, containers)
}

// runLogSession 已升级连接上的会话体（独立方法便于单测注入 run 直达会话逻辑）：
// jenkins → ws_unsupported 降级；native 终态 → 快照回放；native 活跃 → 流式跟随
func (h *PipelineHandler) runLogSession(conn *websocket.Conn, run *model.PipelineRun, active bool) {
	if run.Provider != model.PipelineProviderNative {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "ws_unsupported"})
		return
	}
	if h.nativeLogs == nil && h.nativeResolver == nil {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "native_stream_unavailable"})
		return
	}
	if run.ExternalRef == "" {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "missing_external_ref"})
		return
	}
	if !active {
		// 终态回放：快照切片 + done，不依赖集群侧 Job 存活
		_ = h.writeFrame(conn, wsFrame{Type: "status", Status: run.Status})
		if run.LogSnapshot != nil {
			for _, line := range strings.Split(strings.TrimSuffix(*run.LogSnapshot, "\n"), "\n") {
				if line == "" {
					continue
				}
				if !h.writeFrame(conn, wsFrame{Type: "log", Container: logSourceSnapshot, Content: line}) {
					return
				}
			}
		}
		_ = h.writeFrame(conn, wsFrame{Type: "done", Status: run.Status})
		return
	}
	h.streamNativeRun(conn, run.ExternalRef, run.Status, []string{logSourceGit, logSourceBuildkit})
}

// streamNativeRun 活跃 native 构建的日志流：等 Pod → 按序跟随容器 → 终态收敛。
// locator 为 run/节点 ExternalRef（可能带环境前缀），按其回源构建集群。
// 读 goroutine 感知客户端断开（浏览器关闭/刷新），取消整条流
func (h *PipelineHandler) streamNativeRun(conn *websocket.Conn, locator string, lastStatus string, containers []string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	safego.Go("pipeline-log-ws.reader", func() {
		// 只读不消费：客户端主动断开时 ReadMessage 返回错误，取消写侧
		conn.SetReadLimit(1)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				cancel()
				return
			}
		}
	})
	go h.pingLoop(conn, ctx)

	src, jobName, err := h.nativeSource(ctx, locator)
	if err != nil {
		_ = h.writeFrame(conn, wsFrame{Type: "error", Reason: "native_stream_unavailable"})
		return
	}
	_ = h.writeFrame(conn, wsFrame{Type: "status", Status: lastStatus})
	if !h.waitPod(conn, ctx, src, jobName) {
		return
	}
	for _, container := range containers {
		if !h.followContainer(conn, ctx, src, jobName, container) {
			return
		}
	}
	status := h.finalStatus(ctx, src, jobName)
	if status == "" {
		status = model.PipelineRunStatusRunning // 查不到 Job 时保守推 running，由前端轮询兜底收敛
	}
	_ = h.writeFrame(conn, wsFrame{Type: "done", Status: status})
}

// waitPod 等待构建 Pod 出现（调度/拉镜像期间推 status 心跳）；客户端断开返回 false
func (h *PipelineHandler) waitPod(conn *websocket.Conn, ctx context.Context, src nativeLogSource, jobName string) bool {
	for {
		pod, err := src.JobPod(ctx, jobName)
		if err == nil && pod != nil {
			return true
		}
		// Job 已进入终态且无存活 Pod 时退出等待，避免永久轮询
		if st := h.finalStatus(ctx, src, jobName); st == model.PipelineRunStatusSuccess || st == model.PipelineRunStatusFailed {
			return false
		}
		if !h.writeFrame(conn, wsFrame{Type: "status", Status: model.PipelineRunStatusPending}) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wsPodWaitTick):
		}
	}
}

// followContainer 跟随单容器日志流逐行写帧；EOF（容器终止）正常进入下一段。
// 容器尚未启动（Init 拉镜像等 waiting 态）时打开流会失败：等待重试直到可跟随
// 或 Job 进入终态，避免把“镜像拉取中”误判为该容器无日志而提前跳段
func (h *PipelineHandler) followContainer(conn *websocket.Conn, ctx context.Context, src nativeLogSource, jobName string, container string) bool {
	for attempt := 0; ; attempt++ {
		pod, err := src.JobPod(ctx, jobName)
		if err != nil || pod == nil {
			return true
		}
		stream, serr := src.FollowContainerLog(ctx, pod.Name, container)
		if serr == nil {
			return h.drainContainerLog(conn, ctx, container, stream)
		}
		if attempt == 0 {
			// 首次等待即推进展行：让“暂无日志”变成可观察的调度状态
			h.writeFrame(conn, wsFrame{Type: "log", Container: container, Content: "[构建调度] 容器尚未启动（拉取镜像或排队中），已自动等待…"})
		}
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		job, jerr := src.GetJob(qctx, jobName)
		cancel()
		if jerr != nil || isNativeTerminalStatus(native.MapJobStatus(job)) {
			return true // Job 已终态：跳过该容器，由终态收敛兜底
		}
		select {
		case <-ctx.Done():
			return false // 客户端断开
		case <-time.After(wsPodWaitTick):
		}
	}
}

// drainContainerLog 排空单容器日志流；中断仅记日志——单容器流故障不应切断
// 整体推送，交给终态轮询收敛。每行先脱敏：容器原始 stdout 不经执行器
// WriteLog 通道，凭据过滤必须在此补齐（与落库快照同口径）
func (h *PipelineHandler) drainContainerLog(conn *websocket.Conn, ctx context.Context, container string, stream io.ReadCloser) bool {
	defer stream.Close()
	reader := bufio.NewReader(stream)
	for {
		line, rerr := reader.ReadString('\n')
		if line != "" {
			if !h.writeFrame(conn, wsFrame{Type: "log", Container: container, Content: redact.Line(strings.TrimSuffix(line, "\n"))}) {
				return false // 客户端断开
			}
		}
		if rerr != nil {
			if rerr != io.EOF && ctx.Err() == nil {
				logger.L.Warn("构建日志流中断", zap.String("container", container), zap.Error(rerr))
			}
			return true
		}
	}
}

// isNativeTerminalStatus 引擎标准状态是否终态（日志跟随无需再等待）
func isNativeTerminalStatus(status string) bool {
	switch status {
	case native.BuildStatusSuccess, native.BuildStatusFailure, native.BuildStatusAborted:
		return true
	}
	return false
}

// finalStatus 流结束后查询 Job 终态；返回空串表示不可得
func (h *PipelineHandler) finalStatus(ctx context.Context, src nativeLogSource, jobName string) string {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	job, err := src.GetJob(qctx, jobName)
	if err != nil {
		return ""
	}
	switch native.MapJobStatus(job) {
	case native.BuildStatusSuccess:
		return model.PipelineRunStatusSuccess
	case native.BuildStatusFailure:
		return model.PipelineRunStatusFailed
	case native.BuildStatusAborted:
		return model.PipelineRunStatusAborted
	}
	return ""
}

// dialWS 升级 WebSocket 并执行会话体；升级失败（非 101）已由 upgrader 写响应
func (h *PipelineHandler) dialWS(c *gin.Context, session func(conn *websocket.Conn)) {
	conn, err := h.wsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.L.Warn("构建日志 WS 升级失败", zap.String("run", c.Param("id")), zap.Error(err))
		return
	}
	defer conn.Close()
	session(conn)
}

// writeFrame 写一帧 JSON 文本（带写超时）；失败返回 false 由调用方终止会话
func (h *PipelineHandler) writeFrame(conn *websocket.Conn, frame wsFrame) bool {
	conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if err := conn.WriteJSON(frame); err != nil {
		return false
	}
	return true
}

// pingLoop 保活心跳：WS 代理（nginx 等）默认会掐断长时间静默的连接。
// 日志静默期（构建中无输出）依赖 ping 维持
func (h *PipelineHandler) pingLoop(conn *websocket.Conn, ctx context.Context) {
	ticker := time.NewTicker(wsPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)); err != nil {
				return
			}
		}
	}
}
