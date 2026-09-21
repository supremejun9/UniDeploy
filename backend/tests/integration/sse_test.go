package integration

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/handler"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// newSSEEngine 独立装配 SSE 路由（newTestServer 不含 hub）：
// AuthWS 鉴权 + /events/stream，与生产路由挂载方式一致
func newSSEEngine(hub *eventbus.SSEHub) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := handler.NewSSEHandler(hub, newApplicationMemberService())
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
	srv := &http.Server{Handler: newSSEEngine(hub)}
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
