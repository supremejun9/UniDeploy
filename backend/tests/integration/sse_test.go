package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// newSSEEngine 独立装配 SSE 路由（newTestServer 不含 hub）：
// AuthWS 鉴权 + /events/stream，与生产路由挂载方式一致；
// replayer 为 nil 时不启用断线重放（单副本旧行为）
func newSSEEngine(hub *eventbus.SSEHub, replayer handler.SSEEventReplayer) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := handler.NewSSEHandler(hub, newApplicationMemberService(), replayer)
	r := gin.New()
	v1 := r.Group("/api/v1", middleware.AuthWS(testJWT, nil, nil))
	v1.GET("/events/stream", h.Stream)
	return r
}

func newApplicationMemberService() *service.ApplicationMemberService {
	return service.NewApplicationMemberService(
		repository.NewApplicationMemberRepository(testDB),
		repository.NewApplicationRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		repository.NewPipelineRepository(testDB),
		repository.NewUserRepository(testDB),
	)
}

// readSSEEvent 从 SSE 流读取下一条事件（event 行 + data 行），超时失败
func readSSEEvent(t *testing.T, reader *bufio.Reader) (string, string) {
	t.Helper()
	event, data := "", ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取 SSE 流失败（已收到 event=%q）: %v", event, err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "" && event != "":
			return event, data
		}
	}
}

// TestSSEStreamPushesDeploymentEvents 验收链路（任务包 09 R31）：
// 事件总线分发 → SSE 连接按可见性收到 deployment.updated 推送；
// 非成员连接收不到不可见应用的事件
func TestSSEStreamPushesDeploymentEvents(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	hub := eventbus.NewSSEHub()
	srv := &http.Server{Handler: newSSEEngine(hub, nil)}
	// 清空事件表：全量跑时前序测试的 pending 事件会先于本测试造数被分发，
	// 混入「第一条推送」断言
	cleanEventBusTables(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动 SSE 测试服务失败: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	baseURL := "http://" + ln.Addr().String() + "/api/v1/events/stream"

	// 造数：dev-user 可见应用 + 不可见应用各一条 deployment.succeeded 事件
	eventsRepo := repository.NewPlatformEventRepository(testDB)
	visibleApp := "00000000-0000-0000-0000-00000000ce01"
	hiddenApp := "00000000-0000-0000-0000-00000000ce02"
	ctx := context.Background()
	// dev-user 对 visibleApp 持有成员记录（连接建立时可见性快照的依据）
	member := model.ApplicationMember{
		ApplicationID: visibleApp,
		UserID:        "00000000-0000-0000-0000-00000000a002",
		Role:          "owner",
	}
	if err := testDB.Create(&member).Error; err != nil {
		t.Fatalf("创建成员记录失败: %v", err)
	}
	// aggregate_id 为 UUID 列：用固定合法 ID 区分可见/不可见两路事件
	for appID, dep := range map[string]string{
		visibleApp: "00000000-0000-0000-0000-00000000de01",
		hiddenApp:  "00000000-0000-0000-0000-00000000de02",
	} {
		if err := eventsRepo.Publish(ctx, model.TopicDeploymentSucceeded, model.AggregateDeployment, dep, model.JSONValue{
			"application_id": appID,
			"status":         "success",
		}); err != nil {
			t.Fatalf("发布测试事件失败: %v", err)
		}
	}

	// dev-user（应用 owner，可见）与 ops2-user（非任何应用成员，可见集为空）各建一条连接
	openStream := func(token string) (*http.Response, *bufio.Reader) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("SSE 连接失败: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("SSE 应返回 200，实际 %d", resp.StatusCode)
		}
		return resp, bufio.NewReader(resp.Body)
	}
	_, devReader := openStream(developerTok)
	hiddenTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)

	// 首帧 retry 提示
	retry, err := devReader.ReadString('\n')
	if err != nil || !strings.HasPrefix(retry, "retry: ") {
		t.Fatalf("SSE 首帧应为 retry 提示，实际 %q err=%v", retry, err)
	}

	// 分发一轮：两条事件进入 hub，按各连接可见性快照过滤
	dispatcher := eventbus.NewDispatcher(eventsRepo, hub)
	runEventDispatch(t, dispatcher)

	// 可见连接收到 deployment.updated 推送，payload 只含非敏感字段
	event, data := readSSEEvent(t, devReader)
	if event != "deployment.updated" {
		t.Fatalf("SSE event 名应为 deployment.updated，实际 %s", event)
	}
	if !strings.Contains(data, visibleApp) || !strings.Contains(data, model.TopicDeploymentSucceeded) {
		t.Fatalf("SSE data 应含可见应用与原始 topic，实际 %s", data)
	}
	if strings.Contains(data, "secret") || strings.Contains(data, "token_hash") {
		t.Fatalf("事件 payload 不应包含密钥字段: %s", data)
	}

	// 非成员连接：2 秒窗口内不应收到任何事件推送（读阻塞在独立 goroutine，
	// 超时即窗口内无事件；Cleanup 关闭连接后 goroutine 随读错误退出）
	hiddenResp, hiddenReader := openStream(hiddenTok)
	defer hiddenResp.Body.Close()
	found := make(chan string, 1)
	go func() {
		for {
			line, err := hiddenReader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "event: ") {
				found <- line
				return
			}
		}
	}()
	select {
	case line := <-found:
		t.Fatalf("非成员连接不应收到事件推送，实际 %s", line)
	case <-time.After(2 * time.Second):
	}
}

// TestSSEStreamSkipsPipelineNodeLog node_log 通道隔离（hub 层跳过验收）：
// 走 PipelineEventSink.LogAppended 真实链路直推 node_log（resolver 故意返回
// 空 application_id，复现 finding 中 fail-open 泄露场景），随后经事件表分发
// 一条 pipeline.node_status 状态事件——SSE 流应只送达状态事件，node_log 零帧；
// bridge publish 钩子（跨副本广播路径）同样不得出现 node_log
func TestSSEStreamSkipsPipelineNodeLog(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	hub := eventbus.NewSSEHub()
	// 记录经跨副本 publish 钩子广播的 topic（OnEvent 跳过须同时覆盖该路径）
	var pubMu sync.Mutex
	var published []string
	hub.SetPublisher(func(evt eventbus.Event) {
		pubMu.Lock()
		published = append(published, evt.Topic)
		pubMu.Unlock()
	})
	srv := &http.Server{Handler: newSSEEngine(hub, nil)}
	cleanEventBusTables(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动 SSE 测试服务失败: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	baseURL := "http://" + ln.Addr().String() + "/api/v1/events/stream"

	// 造数：连接用户（ops-user）对 visibleApp 持成员记录（可见性快照依据，
	// 独立用户避免与既有用例的成员记录冲突）
	visibleApp := "00000000-0000-0000-0000-00000000ce01"
	viewerTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
	if err := testDB.Create(&model.ApplicationMember{
		ApplicationID: visibleApp,
		UserID:        "00000000-0000-0000-0000-00000000a003",
		Role:          "owner",
	}).Error; err != nil {
		t.Fatalf("创建成员记录失败: %v", err)
	}

	// 连接先行（成员用户视角；node_log 空 application_id 时 visible 本会
	// fail-open 放行——修复后 hub 层直接跳过，任何视角零帧）
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL, nil)
	req.Header.Set("Authorization", "Bearer "+viewerTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 连接失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	if retry, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(retry, "retry: ") {
		t.Fatalf("SSE 首帧应为 retry 提示，实际 %q err=%v", retry, err)
	}

	// node_log 直推（先于状态事件入队：若回归，首帧即 node_log）
	runID, _ := uuid.Parse("00000000-0000-0000-0000-00000000pr01")
	nodeRunID, _ := uuid.Parse("00000000-0000-0000-0000-00000000nd01")
	sink := eventbus.NewPipelineEventSink(
		repository.NewPlatformEventRepository(testDB), hub,
		func(context.Context, string) string { return "" }, // 模拟 resolver ctx 取消/DB 错误
	)
	sink.LogAppended(t.Context(), runID, nodeRunID, "secret build line leaked-2026")

	// 状态事件走事件表 + dispatcher 分发（与真实链路一致）
	eventsRepo := repository.NewPlatformEventRepository(testDB)
	if err := eventsRepo.Publish(t.Context(), model.TopicPipelineNodeStatus, model.AggregatePipeline, runID.String(), model.JSONValue{
		"run_id":         runID.String(),
		"node_run_id":    nodeRunID.String(),
		"status":         "succeeded",
		"application_id": visibleApp,
	}); err != nil {
		t.Fatalf("发布节点状态事件失败: %v", err)
	}
	runEventDispatch(t, eventbus.NewDispatcher(eventsRepo, hub))

	// 首帧必为状态事件：data 携带原始 topic，不得是 node_log 的 content
	event, data := readSSEEvent(t, reader)
	if event != "pipeline.updated" || !strings.Contains(data, model.TopicPipelineNodeStatus) {
		t.Fatalf("首帧应为 pipeline.node_status 状态事件，实际 event=%s data=%s", event, data)
	}
	if strings.Contains(data, model.TopicPipelineNodeLog) || strings.Contains(data, "leaked-2026") {
		t.Fatalf("node_log 不应进入 SSE 通道: event=%s data=%s", event, data)
	}

	// 后续 2 秒窗口内不应再有帧（node_log 零帧；读阻塞独立 goroutine，
	// Cleanup 关闭连接后随读错误退出）
	frames := make(chan string, 4)
	go func() {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "event: ") {
				frames <- line
				return
			}
		}
	}()
	select {
	case line := <-frames:
		t.Fatalf("node_log 之后不应有额外 SSE 帧，实际 %s", line)
	case <-time.After(2 * time.Second):
	}

	// bridge 广播路径：publish 钩子只见状态事件，node_log 不应被广播
	pubMu.Lock()
	defer pubMu.Unlock()
	for _, topic := range published {
		if topic == model.TopicPipelineNodeLog {
			t.Fatalf("node_log 不应经 bridge publish 广播（已广播: %v）", published)
		}
	}
	if len(published) != 1 || published[0] != model.TopicPipelineNodeStatus {
		t.Fatalf("publish 钩子应仅广播 1 条 node_status，实际 %v", published)
	}
}

// TestSSEDeploymentPayloadFieldsTransparency 批次 4.14：SSE data 全量透传
// 事件 payload——发布含 image_tag/operator/namespace/environment_name 等
// 可读字段的 deployment.succeeded 事件，SSE data JSON 应包含全部字段
// （前端据此直接 patch 行数据省一次 RTT）
func TestSSEDeploymentPayloadFieldsTransparency(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	hub := eventbus.NewSSEHub()
	srv := &http.Server{Handler: newSSEEngine(hub, nil)}
	cleanEventBusTables(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动 SSE 测试服务失败: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	baseURL := "http://" + ln.Addr().String() + "/api/v1/events/stream"

	// 造数：dev-user 可见应用的 deployment.succeeded 事件，payload 字段与
	// deployment_service.publishDeploymentEvent 构造形状一致
	eventsRepo := repository.NewPlatformEventRepository(testDB)
	visibleApp := "00000000-0000-0000-0000-00000000ce01"
	dep := "00000000-0000-0000-0000-00000000de20"
	if err := eventsRepo.Publish(context.Background(), model.TopicDeploymentSucceeded, model.AggregateDeployment, dep, model.JSONValue{
		"deployment_id":    dep,
		"application_id":   visibleApp,
		"environment_id":   "00000000-0000-0000-0000-00000000ea01",
		"image_tag":        "registry.local/demo:v2",
		"operator":         "ops2-user",
		"status":           "success",
		"namespace":        "demo-ns",
		"application_name": "demo-app",
		"environment_name": "生产环境",
	}); err != nil {
		t.Fatalf("发布测试事件失败: %v", err)
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL, nil)
	req.Header.Set("Authorization", "Bearer "+developerTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 连接失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	if retry, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(retry, "retry: ") {
		t.Fatalf("SSE 首帧应为 retry 提示，实际 %q err=%v", retry, err)
	}

	dispatcher := eventbus.NewDispatcher(eventsRepo, hub)
	runEventDispatch(t, dispatcher)

	event, data := readSSEEvent(t, reader)
	if event != "deployment.updated" {
		t.Fatalf("SSE event 名应为 deployment.updated，实际 %s", event)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("SSE data 应为合法 JSON: %v data=%s", err, data)
	}
	for field, want := range map[string]any{
		"id":               dep,
		"topic":            model.TopicDeploymentSucceeded,
		"deployment_id":    dep,
		"application_id":   visibleApp,
		"image_tag":        "registry.local/demo:v2",
		"operator":         "ops2-user",
		"status":           "success",
		"namespace":        "demo-ns",
		"application_name": "demo-app",
		"environment_name": "生产环境",
	} {
		if got[field] != want {
			t.Fatalf("SSE data 字段 %s 应为 %v，实际 %v（data=%s）", field, want, got[field], data)
		}
	}
}

// TestSSELastEventIDReplay 断线重放（批次 3.4）：platform_events 预置 3 条时间
// 递增的 deployment.created 事件 → GET stream 带 Last-Event-ID=<第1条> →
// 响应含第 2、3 条的 id: 行（anchor 自身不补发）
func TestSSELastEventIDReplay(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	hub := eventbus.NewSSEHub()
	srv := &http.Server{Handler: newSSEEngine(hub, handler.NewPlatformEventReplayer(repository.NewPlatformEventRepository(testDB)))}
	runReplayCase(t, srv, func(baseURL string, ids []string) *http.Request {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL, nil)
		req.Header.Set("Last-Event-ID", ids[0])
		return req
	})
}

// TestSSELastEventIDReplayViaQuery query 兜底重放：前端换票据重建 EventSource
// 不回传 Last-Event-ID 头，改为把锚点拼在 last_event_id query 上，服务端
// header 优先、query 兜底，重放语义与头通道一致
func TestSSELastEventIDReplayViaQuery(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	hub := eventbus.NewSSEHub()
	srv := &http.Server{Handler: newSSEEngine(hub, handler.NewPlatformEventReplayer(repository.NewPlatformEventRepository(testDB)))}
	runReplayCase(t, srv, func(baseURL string, ids []string) *http.Request {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"?last_event_id="+ids[0], nil)
		return req
	})
}

// runReplayCase 重放公共链路：清表造 3 条时间递增事件 → 按 reqFn 构造携带
// anchor 的请求连接 → 断言补发第 2、3 条（顺序 created_at ASC，不含 anchor）
func runReplayCase(t *testing.T, srv *http.Server, reqFn func(baseURL string, ids []string) *http.Request) {
	t.Helper()
	// 清空事件表：重放直接查表，前序测试残留事件会混入补发断言
	cleanEventBusTables(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动 SSE 测试服务失败: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	baseURL := "http://" + ln.Addr().String() + "/api/v1/events/stream"

	// 造数：3 条 deployment.created，created_at 显式递增（避免时钟粒度并列被 > 过滤）
	visibleApp := "00000000-0000-0000-0000-00000000ce01"
	base := time.Now().Add(-time.Minute)
	ids := []string{model.NewUUID(), model.NewUUID(), model.NewUUID()}
	for i, id := range ids {
		row := model.PlatformEvent{
			ID:            id,
			Topic:         model.TopicDeploymentCreated,
			AggregateType: model.AggregateDeployment,
			AggregateID:   "00000000-0000-0000-0000-00000000de10",
			Payload:       model.JSONValue{"application_id": visibleApp, "status": "building"},
			Status:        model.EventStatusSent,
			NextAttemptAt: base,
			CreatedAt:     base.Add(time.Duration(i) * time.Second),
			UpdatedAt:     base,
		}
		if err := testDB.Create(&row).Error; err != nil {
			t.Fatalf("写入重放测试事件失败: %v", err)
		}
	}

	// anchor = 第 1 条，重连后应补发第 2、3 条
	req := reqFn(baseURL, ids)
	req.Header.Set("Authorization", "Bearer "+developerTok)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req = req.WithContext(ctx)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 重放连接失败: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE 应返回 200，实际 %d", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	replayIDs := []string{}
	for len(replayIDs) < 2 {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取重放流失败（已收 id=%v）: %v", replayIDs, err)
		}
		line = strings.TrimRight(line, "\n")
		if !strings.HasPrefix(line, "id: ") {
			continue
		}
		id := strings.TrimPrefix(line, "id: ")
		switch id {
		case ids[1], ids[2]:
			replayIDs = append(replayIDs, id)
		case ids[0]:
			t.Fatalf("重放不应包含 anchor 自身: %s", id)
		}
	}
	// 补发顺序应与查询排序一致：created_at ASC（ids[1] 先于 ids[2]）
	if replayIDs[0] != ids[1] || replayIDs[1] != ids[2] {
		t.Fatalf("补发顺序应按 created_at ASC，实际 %v（期望 %v, %v）", replayIDs, ids[1], ids[2])
	}

	// 补发事件与实时推送同格式：event 名 + data 携带原始 topic
	event, data := readSSEEvent(t, reader)
	if event != "deployment.updated" || !strings.Contains(data, "00000000-0000-0000-0000-00000000de10") {
		t.Fatalf("重放事件格式异常: event=%s data=%s", event, data)
	}
}
