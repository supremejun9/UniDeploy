package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"github.com/unideploy/unideploy/pkg/safego"
	"go.uber.org/zap"
)

type PodHandler struct {
	svc        *service.PodService
	guard      *middleware.PermissionGuard
	members    *service.ApplicationMemberService
	wsUpgrader websocket.Upgrader
	// auditRepo 审计库写入器（R06：WS 终端会话元数据落审计库）；
	// 未注入（部分集成测试场景）时仅保留应用日志
	auditRepo interface {
		Create(ctx context.Context, entry *model.AuditLog) error
	}
	// prodOpsEnabled 生产环境 Pod 运维操作（日志/终端/网络探测）全局开关：
	// 默认关闭，交付平台不应把生产 Pod shell/日志暴露给任何登录用户，
	// 需要时以 POD_PROD_OPERATIONS_ENABLED=true 显式开启
	prodOpsEnabled bool
}

// SetAuditRepo 注入审计库写入器（main 装配；nil 时 exec 会话只记应用日志）
func (h *PodHandler) SetAuditRepo(repo interface {
	Create(ctx context.Context, entry *model.AuditLog) error
}) {
	h.auditRepo = repo
}

// writeExecAudit 异步写一条 exec 会话审计记录（与审计中间件相同的失败兜底：
// 审计失败仅记应用日志，不影响会话）。
// 注意：仅记会话元数据（用户/环境/namespace/pod/container/时长），
// 不记录终端键盘输入内容——全量键盘审计存在合规争议，超出本平台审计范围
func (h *PodHandler) writeExecAudit(user middleware.CurrentUser, requestID, ip, action string, target *service.ExecTarget, detail model.JSONValue) {
	if h.auditRepo == nil {
		return
	}
	entry := &model.AuditLog{
		Action:       action,
		ResourceType: "pod",
		ResourceID:   target.Namespace + "/" + target.Pod,
		Detail:       detail,
		IP:           ip,
		RequestID:    requestID,
	}
	if user.ID != "" {
		id := user.ID
		entry.ActorID = &id
		entry.ActorUsername = user.Username
		entry.ActorRole = user.Role
	} else {
		entry.ActorUsername = "anonymous"
	}
	go func(entry *model.AuditLog) {
		defer func() {
			if r := recover(); r != nil {
				logger.L.Error("exec 审计写入 panic", zap.Any("panic", r))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.auditRepo.Create(ctx, entry); err != nil {
			logger.L.Error("exec 审计写入失败",
				zap.String("action", entry.Action),
				zap.String("actor", entry.ActorUsername),
				zap.Error(err),
			)
		}
	}(entry)
}

func NewPodHandler(svc *service.PodService, guard *middleware.PermissionGuard, members *service.ApplicationMemberService, allowedOrigins []string, prodOpsEnabled bool) *PodHandler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(strings.TrimSpace(o), "/")] = struct{}{}
	}
	return &PodHandler{
		svc:            svc,
		guard:          guard,
		members:        members,
		prodOpsEnabled: prodOpsEnabled,
		wsUpgrader: websocket.Upgrader{
			ReadBufferSize:  8192,
			WriteBufferSize: 8192,
			// 跨域白名单：仅放行 CORS_ORIGINS 配置的前端源；
			// 无 Origin 头（同源/服务端客户端）放行，其余浏览器跨域一律拒绝
			CheckOrigin: func(r *http.Request) bool {
				origin := strings.TrimRight(r.Header.Get("Origin"), "/")
				if origin == "" {
					return true
				}
				_, ok := allowed[origin]
				return ok
			},
		},
	}
}

// requireAppVisible 应用维度 Pod 接口的归属判定（R01）：
// 应用不存在或当前用户（非 admin）无归属时统一 404
func (h *PodHandler) requireAppVisible(c *gin.Context, applicationID string) bool {
	user := middleware.GetUser(c)
	if err := h.members.RequireVisible(c.Request.Context(), applicationID, user.ID, user.IsAdmin()); err != nil {
		response.Fail(c, err)
		return false
	}
	return true
}

// ListForApplication
//
//	@Summary		应用 Pod 列表
//	@Description	普通应用按同名 namespace 查询各环境；接管应用按绑定环境、namespace 和 Deployment 查询 Pod
//	@Tags			Pod 管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path	string	false	"应用 ID（UUID）"
//	@Param			environment	query	string	false	"环境名（dev/prod/staging），all 或缺省表示全部环境"
//	@Param			status		query	string	false	"状态过滤（Running/Pending/Failed）"
//	@Success		200			{object}	response.Envelope{data=[]service.PodSummary}	"成功"
//	@Failure		404			{object}	response.ErrorEnvelope	"应用不存在"
//	@Router			/api/v1/applications/{id}/pods [get]
func (h *PodHandler) ListForApplication(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	pods, err := h.svc.ListForApplication(c.Request.Context(), c.Param("id"), c.Query("environment"), c.Query("status"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, pods)
}

// Logs
//
//	@Summary		Pod 日志
//	@Description	读取 Pod 容器日志：since 参数返回最近 N 秒日志，tail 参数返回最近 N 行
//	@Tags			Pod 管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			namespace	path	string	true	"命名空间"
//	@Param			name		path	string	true	"Pod 名称"
//	@Param			container	query	string	false	"容器名（多容器时必填，默认第一个容器）"
//	@Param			environment	query	string	false	"环境名（决定 kubeconfig，缺省取第一个启用环境）"
//	@Param			since		query	int		false	"最近 N 秒的日志窗口"
//	@Param			tail		query	int		false	"最近 N 行（默认 500，最大 5000）"
//	@Success		200			{object}	response.Envelope{data=service.PodLogResult}	"成功"
//	@Failure		404			{object}	response.ErrorEnvelope	"Pod 不存在"
//	@Router			/api/v1/pods/{namespace}/{name}/logs [get]
func (h *PodHandler) Logs(c *gin.Context) {
	since, _ := parseInt64Query(c, "since", 0)
	tail, _ := parseInt64Query(c, "tail", 500)
	result, err := h.svc.GetPodLog(c.Request.Context(), c.Param("namespace"), c.Param("name"),
		c.Query("container"), c.Query("environment"), tail, since)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// AppLogs
//
//	@Summary		应用 Pod 日志（应用维度）
//	@Description	校验应用运行位置与 Pod 归属后读取日志；生产环境额外要求 pods:logs
//	@Tags			Pod 管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path	string	true	"应用 ID（UUID）"
//	@Param			namespace	path	string	true	"应用命名空间（接管应用使用登记绑定）"
//	@Param			name		path	string	true	"Pod 名称"
//	@Param			container	query	string	false	"容器名"
//	@Param			environment	query	string	false	"环境名"
//	@Param			since		query	int		false	"最近 N 秒的日志窗口"
//	@Param			tail		query	int		false	"最近 N 行（默认 500，最大 5000）"
//	@Success		200			{object}	response.Envelope{data=service.PodLogResult}	"成功"
//	@Failure		403			{object}	response.ErrorEnvelope	"越权或 prod 环境无 pods:logs 权限"
//	@Failure		404			{object}	response.ErrorEnvelope	"应用或 Pod 不存在"
//	@Router			/api/v1/applications/{id}/pods/{namespace}/{name}/logs [get]
func (h *PodHandler) AppLogs(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	// environment 必填：缺省回退「第一个启用环境」会静默读错集群，应按参数错误返回 400（N2）
	if strings.TrimSpace(c.Query("environment")) == "" {
		response.Fail(c, errx.Validation("缺少 environment 参数，无法确定 Pod 所在环境"))
		return
	}
	envName, isProduction, err := h.svc.AppPodEnvName(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Query("environment"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	if isProduction {
		if !h.prodOpsEnabled {
			response.Fail(c, errx.Forbidden("生产环境 Pod 日志已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）"))
			return
		}
		if !h.guard.Has(c, model.PermPodsLogs) {
			response.Fail(c, errx.Forbidden("生产环境 Pod 日志需要 pods:logs 权限"))
			return
		}
	}
	since, _ := parseInt64Query(c, "since", 0)
	tail, _ := parseInt64Query(c, "tail", 500)
	result, err := h.svc.AppPodLog(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Param("name"),
		c.Query("container"), envName, tail, since)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// AppPodEvents
//
//	@Summary		应用 Pod 事件（应用维度）
//	@Description	校验应用运行位置与 Pod 归属后查询 K8s Events（时间倒序）；生产环境额外要求 pods:logs
//	@Tags			Pod 管理
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path	string	true	"应用 ID（UUID）"
//	@Param			namespace	path	string	true	"应用命名空间（接管应用使用登记绑定）"
//	@Param			name		path	string	true	"Pod 名称"
//	@Param			environment	query	string	false	"环境名"
//	@Success		200			{object}	response.Envelope{data=[]k8s.PodEvent}	"成功"
//	@Failure		403			{object}	response.ErrorEnvelope	"越权或 prod 环境无 pods:logs 权限"
//	@Failure		404			{object}	response.ErrorEnvelope	"应用或 Pod 不存在"
//	@Router			/api/v1/applications/{id}/pods/{namespace}/{name}/events [get]
func (h *PodHandler) AppPodEvents(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	// environment 必填：缺省回退第一个启用环境会静默读错集群，应按参数错误返回 400（N2）
	if strings.TrimSpace(c.Query("environment")) == "" {
		response.Fail(c, errx.Validation("缺少 environment 参数，无法确定 Pod 所在环境"))
		return
	}
	envName, isProduction, err := h.svc.AppPodEnvName(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Query("environment"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	if isProduction {
		if !h.prodOpsEnabled {
			response.Fail(c, errx.Forbidden("生产环境 Pod 诊断已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）"))
			return
		}
		if !h.guard.Has(c, model.PermPodsLogs) {
			response.Fail(c, errx.Forbidden("生产环境 Pod 诊断需要 pods:logs 权限"))
			return
		}
	}
	events, err := h.svc.AppPodEvents(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Param("name"), envName)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, events)
}

type NetworkTestRequest struct {
	Host        string `json:"host" binding:"required" example:"10.0.0.5"`
	Port        int    `json:"port" binding:"required" example:"5432"`
	Container   string `json:"container" example:"app"`
	Environment string `json:"environment" example:"dev"`
}

// NetworkTest
//
//	@Summary		Pod 网络测试
//	@Description	在 Pod 内执行 nc/curl 测试到 目标地址:端口 的 TCP 连通性，返回成功/失败与耗时
//	@Tags			Pod 管理
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			namespace	path	string					true	"命名空间"
//	@Param			name		path	string					true	"Pod 名称"
//	@Param			request		body	NetworkTestRequest		true	"测试目标"
//	@Success		200			{object}	response.Envelope{data=service.NetworkTestResult}	"成功"
//	@Failure		400			{object}	response.ErrorEnvelope	"参数校验失败"
//	@Router			/api/v1/pods/{namespace}/{name}/network-test [post]
func (h *PodHandler) NetworkTest(c *gin.Context) {
	var req NetworkTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	result, err := h.svc.NetworkTest(c.Request.Context(), c.Param("namespace"), c.Param("name"),
		req.Container, req.Environment, req.Host, req.Port)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// AppNetworkTest
//
//	@Summary		应用 Pod 网络测试（应用维度）
//	@Description	校验应用运行位置与 Pod 归属后测试 TCP 连通性；非生产环境与 AppExec 同口径放行应用成员，生产环境额外要求开启全局开关与 pods:exec
//	@Tags			Pod 管理
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id			path	string				true	"应用 ID（UUID）"
//	@Param			namespace	path	string				true	"应用命名空间"
//	@Param			name		path	string				true	"Pod 名称"
//	@Param			request		body	NetworkTestRequest	true	"测试目标"
//	@Success		200			{object}	response.Envelope{data=service.NetworkTestResult}	"成功"
//	@Failure		400			{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		403			{object}	response.ErrorEnvelope	"越权或 prod 环境无 pods:exec 权限"
//	@Router			/api/v1/applications/{id}/pods/{namespace}/{name}/network-test [post]
func (h *PodHandler) AppNetworkTest(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	var req NetworkTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	envParam := strings.TrimSpace(req.Environment)
	if envParam == "" {
		envParam = strings.TrimSpace(c.Query("environment"))
	}
	if envParam == "" {
		response.Fail(c, errx.Validation("缺少 environment 参数，无法确定 Pod 所在环境"))
		return
	}
	envName, isProduction, err := h.svc.AppPodEnvName(c.Request.Context(), c.Param("id"), c.Param("namespace"), envParam)
	if err != nil {
		response.Fail(c, err)
		return
	}
	if isProduction {
		if !h.prodOpsEnabled {
			response.Fail(c, errx.Forbidden("生产环境 Pod 网络测试已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）"))
			return
		}
		if !h.guard.Has(c, model.PermPodsExec) {
			response.Fail(c, errx.Forbidden("生产环境 Pod 网络测试需要 pods:exec 权限"))
			return
		}
	}
	result, err := h.svc.AppNetworkTest(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Param("name"),
		req.Container, envName, req.Host, req.Port)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Exec
//
//	@Summary		Pod WebSocket 终端
//	@Description	升级为 WebSocket 后透传 kubectl exec 交互式终端；二进制帧为终端输入输出，文本帧为 {"type":"resize","cols":N,"rows":N}
//	@Tags			Pod 管理
//	@Param			namespace	path	string	true	"命名空间"
//	@Param			name		path	string	true	"Pod 名称"
//	@Param			container	query	string	false	"容器名"
//	@Param			environment	query	string	false	"环境名"
//	@Param			ticket		query	string	true	"一次性连接票据（先调 GET /api/v1/ws-ticket 获取，60 秒有效）"
//	@Success		101			{string}	string	"切换为 WebSocket"
//	@Router			/api/v1/pods/{namespace}/{name}/exec [get]
func (h *PodHandler) Exec(c *gin.Context) {
	target, err := h.svc.ResolveExecTarget(c.Request.Context(), c.Param("namespace"), c.Param("name"),
		c.Query("container"), c.Query("environment"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.runExec(c, target)
}

// AppExec
//
//	@Summary		应用 Pod WebSocket 终端（应用维度）
//	@Description	按应用打开自己 namespace 内 Pod 的交互式终端：namespace 必须与应用名一致；prod 环境额外要求 pods:exec
//	@Tags			Pod 管理
//	@Param			id			path	string	true	"应用 ID（UUID）"
//	@Param			namespace	path	string	true	"命名空间（必须与应用名一致）"
//	@Param			name		path	string	true	"Pod 名称"
//	@Param			container	query	string	false	"容器名"
//	@Param			environment	query	string	false	"环境名"
//	@Param			ticket		query	string	true	"一次性连接票据（先调 GET /api/v1/ws-ticket 获取，60 秒有效）"
//	@Success		101			{string}	string	"切换为 WebSocket"
//	@Router			/api/v1/applications/{id}/pods/{namespace}/{name}/exec [get]
func (h *PodHandler) AppExec(c *gin.Context) {
	if !h.requireAppVisible(c, c.Param("id")) {
		return
	}
	// environment 必填：缺省回退第一个启用环境会静默读错集群，应按参数错误返回 400（N2，与 AppLogs/AppPodEvents 对齐）
	if strings.TrimSpace(c.Query("environment")) == "" {
		response.Fail(c, errx.Validation("缺少 environment 参数，无法确定 Pod 所在环境"))
		return
	}
	envName, isProduction, err := h.svc.AppPodEnvName(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Query("environment"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	if isProduction {
		if !h.prodOpsEnabled {
			response.Fail(c, errx.Forbidden("生产环境 Pod 终端已被全局禁用（POD_PROD_OPERATIONS_ENABLED=true 可开启）"))
			return
		}
		if !h.guard.Has(c, model.PermPodsExec) {
			response.Fail(c, errx.Forbidden("生产环境 Pod 终端需要 pods:exec 权限"))
			return
		}
	}
	target, err := h.svc.ResolveAppExecTarget(c.Request.Context(), c.Param("id"), c.Param("namespace"), c.Param("name"),
		c.Query("container"), envName)
	if err != nil {
		response.Fail(c, err)
		return
	}
	h.runExec(c, target)
}

// runExec 升级 WebSocket 并透传终端；会话起止均记录审计日志（用户/环境/命名空间/Pod/时长）
func (h *PodHandler) runExec(c *gin.Context, target *service.ExecTarget) {
	user := middleware.GetUser(c)
	start := time.Now()
	logger.L.Info("Pod 终端会话开始（审计）",
		zap.String("user", user.Username),
		zap.String("user_id", user.ID),
		zap.String("environment", target.EnvName),
		zap.String("namespace", target.Namespace),
		zap.String("pod", target.Pod),
		zap.String("container", target.Container),
	)
	// R06：会话元数据落审计库（exec_start）；不记键盘输入内容（合规争议，仅记元数据）
	h.writeExecAudit(user, c.GetString("request_id"), c.ClientIP(), "exec_start", target, model.JSONValue{
		"environment": target.EnvName,
		"namespace":   target.Namespace,
		"pod":         target.Pod,
		"container":   target.Container,
	})
	defer func() {
		duration := time.Since(start)
		logger.L.Info("Pod 终端会话结束（审计）",
			zap.String("user", user.Username),
			zap.String("environment", target.EnvName),
			zap.String("namespace", target.Namespace),
			zap.String("pod", target.Pod),
			zap.Duration("duration", duration),
		)
		h.writeExecAudit(user, c.GetString("request_id"), c.ClientIP(), "exec_end", target, model.JSONValue{
			"environment":      target.EnvName,
			"namespace":        target.Namespace,
			"pod":              target.Pod,
			"container":        target.Container,
			"duration_seconds": float64(duration.Microseconds()) / 1e6,
		})
	}()

	conn, err := h.wsUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.L.Warn("WebSocket 升级失败", zap.Error(err))
		return
	}
	defer conn.Close()

	session := newWSTerminal(conn)
	defer session.endSession()
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	// 保活：定期发送 ping 帧（WriteControl 并发安全）
	safego.Go("pod.ping", func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
			}
		}
	})

	command := []string{target.Shell}
	defer session.endSession()
	execErr := k8s.ExecStream(ctx, target.Kubeconfig, target.Namespace, target.Pod, target.Container,
		command, session, session, session, session)
	code := websocket.CloseNormalClosure
	message := "会话已结束"
	if execErr != nil {
		logger.L.Info("Pod 终端会话异常",
			zap.String("pod", target.Pod),
			zap.String("namespace", target.Namespace),
			zap.String("environment", target.EnvName),
			zap.Error(execErr),
		)
		code = websocket.CloseInternalServerErr
		message = "终端会话异常结束: " + execErr.Error()
	}
	_ = conn.WriteControl(websocket.CloseMessage,
		websocket.FormatCloseMessage(code, message), time.Now().Add(2*time.Second))
}

// ---- WebSocket ↔ io 桥接 ----

// wsTerminal 将 WebSocket 桥接为 exec 的 stdin/stdout/stderr：
// 二进制帧 ↔ 终端字节流；文本帧为 resize 指令
type wsTerminal struct {
	conn      *websocket.Conn
	sizeQueue chan remotecommand.TerminalSize
	writeMu   sync.Mutex
	pending   []byte
	done      chan struct{}
	closeOnce sync.Once
}

func newWSTerminal(conn *websocket.Conn) *wsTerminal {
	return &wsTerminal{
		conn:      conn,
		sizeQueue: make(chan remotecommand.TerminalSize, 8),
		done:      make(chan struct{}),
	}
}

// endSession 会话结束时释放 Next 的等待者：client-go 的 resize 转发 goroutine
// 以 Next 返回 nil 为唯一退出条件，不释放会随会话数永久泄漏
func (t *wsTerminal) endSession() {
	t.closeOnce.Do(func() { close(t.done) })
}

// Next 实现 remotecommand.TerminalSizeQueue：阻塞等待下一次 resize
func (t *wsTerminal) Next() *remotecommand.TerminalSize {
	select {
	case size := <-t.sizeQueue:
		return &size
	case <-t.done:
		return nil
	}
}

// Read 实现 io.Reader（exec stdin）：二进制帧透传（超出 len(p) 的尾部字节缓存到 t.pending，
// 防止大段粘贴静默截断）；resize 文本帧转发至 sizeQueue
func (t *wsTerminal) Read(p []byte) (int, error) {
	if len(t.pending) > 0 {
		n := copy(p, t.pending)
		t.pending = t.pending[n:]
		if len(t.pending) == 0 {
			t.pending = nil
		}
		return n, nil
	}
	for {
		msgType, data, err := t.conn.ReadMessage()
		if err != nil {
			return 0, err
		}
		switch msgType {
		case websocket.BinaryMessage:
			if len(data) == 0 {
				continue
			}
			n := copy(p, data)
			if n < len(data) {
				t.pending = append(t.pending[:0], data[n:]...)
			}
			return n, nil
		case websocket.TextMessage:
			var ev struct {
				Type string `json:"type"`
				Cols int    `json:"cols"`
				Rows int    `json:"rows"`
			}
			if json.Unmarshal(data, &ev) != nil {
				continue
			}
			switch ev.Type {
			case "resize":
				if ev.Cols > 0 && ev.Rows > 0 {
					select {
					case t.sizeQueue <- remotecommand.TerminalSize{Width: uint16(ev.Cols), Height: uint16(ev.Rows)}:
					default:
					}
				}
			case "ping":
				// 应用层心跳：浏览器 WebSocket API 不暴露 Ping/Pong 帧事件，
				// 由客户端定时发 {"type":"ping"}、服务端回 {"type":"pong"} 判别链路存活
				t.writeText(`{"type":"pong"}`)
			}
		case websocket.CloseMessage:
			return 0, io.EOF
		}
	}
}

// Write 实现 io.Writer（exec stdout/stderr）
func (t *wsTerminal) Write(p []byte) (int, error) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if err := t.conn.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// writeText 发送文本控制帧（应用层 pong）；与终端输出共用 writeMu 串行化
func (t *wsTerminal) writeText(payload string) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_ = t.conn.WriteMessage(websocket.TextMessage, []byte(payload))
}

func parseInt64Query(c *gin.Context, key string, def int64) (int64, bool) {
	raw := c.Query(key)
	if raw == "" {
		return def, false
	}
	out, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return def, false
	}
	return out, true
}
