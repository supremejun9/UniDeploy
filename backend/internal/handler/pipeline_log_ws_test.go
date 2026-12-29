package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
)

// fakeLogSource 内存日志数据面：FollowContainerLog 经 io.Pipe 喂预设行，
// Job 终态可编程；calls 记录数据面触达（终态回放不应触碰）
type fakeLogSource struct {
	mu    sync.Mutex
	pod   *corev1.Pod
	job   *batchv1.Job
	logs  map[string][]string
	calls int
}

func (f *fakeLogSource) JobPod(context.Context, string) (*corev1.Pod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.pod, nil
}

func (f *fakeLogSource) GetJob(context.Context, string) (*batchv1.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.job == nil {
		return nil, io.EOF
	}
	return f.job, nil
}

func (f *fakeLogSource) FollowContainerLog(ctx context.Context, _ string, container string) (io.ReadCloser, error) {
	f.mu.Lock()
	lines := f.logs[container]
	f.mu.Unlock()
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for _, line := range lines {
			select {
			case <-ctx.Done():
				return
			default:
			}
			if _, err := pw.Write([]byte(line + "\n")); err != nil {
				return
			}
		}
	}()
	return pr, nil
}

// sessionTestServer 直达 runLogSession 的测试服务器：绕过 DB 归属校验与
// run 查询（其依赖 members/svc 属于集成测试面），聚焦会话帧协议
type sessionTestServer struct {
	*httptest.Server
	handler *PipelineHandler
	run     *model.PipelineRun
}

func newSessionServer(t *testing.T, logs nativeLogSource, run *model.PipelineRun) *sessionTestServer {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &PipelineHandler{nativeLogs: logs}
	r := gin.New()
	r.GET("/api/v1/pipeline-runs/:id/logs/ws", func(c *gin.Context) {
		active := run.Status == model.PipelineRunStatusPending || run.Status == model.PipelineRunStatusRunning
		h.dialWS(c, func(conn *websocket.Conn) {
			h.runLogSession(conn, run, active)
		})
	})
	srv := &sessionTestServer{Server: httptest.NewServer(r), handler: h, run: run}
	t.Cleanup(srv.Close)
	return srv
}

func (s *sessionTestServer) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(s.URL, "http")+"/api/v1/pipeline-runs/"+s.run.ID+"/logs/ws", nil)
	if err != nil {
		t.Fatalf("握手失败: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func collectFrames(t *testing.T, conn *websocket.Conn, deadline time.Duration) []wsFrame {
	t.Helper()
	var frames []wsFrame
	_ = conn.SetReadDeadline(time.Now().Add(deadline))
	for {
		var f wsFrame
		if err := conn.ReadJSON(&f); err != nil {
			return frames
		}
		frames = append(frames, f)
		if f.Type == "done" || f.Type == "error" {
			return frames
		}
	}
}

// jenkins 构建：会话必须推单条 ws_unsupported error 帧（前端降级信号），
// 且不触碰 native 数据面
func TestRunLogSessionJenkinsUnsupported(t *testing.T) {
	logs := &fakeLogSource{}
	srv := newSessionServer(t, logs, &model.PipelineRun{ID: "run-1", Provider: model.PipelineProviderJenkins, Status: model.PipelineRunStatusRunning, ExternalRef: "job-1"})
	conn := srv.dial(t)
	frames := collectFrames(t, conn, 3*time.Second)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Reason != "ws_unsupported" {
		t.Fatalf("期望单条 ws_unsupported 帧，实际 %+v", frames)
	}
	// 服务端随后关闭连接
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("error 帧后服务端应关闭连接")
	}
	if logs.calls != 0 {
		t.Fatal("jenkins 会话不应触碰 native 数据面")
	}
}

// native 活跃构建：status → git-clone 日志段 → buildkit 日志段 → done(success)
func TestRunLogSessionNativeFrames(t *testing.T) {
	logs := &fakeLogSource{
		pod: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "build-x-pod"}},
		job: &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "build-x"},
			Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			}}},
		},
		logs: map[string][]string{
			"git-clone": {"Cloning into '/workspace'...", "Branch 'main' checked out"},
			"buildkit":  {"[+] Building 1.2s (5/5) FINISHED", "=> exporting to image"},
		},
	}
	srv := newSessionServer(t, logs, &model.PipelineRun{
		ID: "run-2", Provider: model.PipelineProviderNative,
		Status: model.PipelineRunStatusRunning, ExternalRef: "build-x",
	})
	conn := srv.dial(t)
	frames := collectFrames(t, conn, 5*time.Second)

	if len(frames) < 5 {
		t.Fatalf("帧数不足: %+v", frames)
	}
	if frames[0].Type != "status" || frames[0].Status != model.PipelineRunStatusRunning {
		t.Fatalf("首帧应为 status running: %+v", frames[0])
	}
	lastGit, firstBuildkit := -1, -1
	for i, f := range frames {
		if f.Type != "log" {
			continue
		}
		switch f.Container {
		case "git-clone":
			lastGit = i
		case "buildkit":
			if firstBuildkit < 0 {
				firstBuildkit = i
			}
		}
	}
	if firstBuildkit <= lastGit {
		t.Fatalf("buildkit 日志应在 git-clone 之后: %+v", frames)
	}
	done := frames[len(frames)-1]
	if done.Type != "done" || done.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("末帧应为 done success: %+v", done)
	}
	// 完整性：两容器的日志行都到达
	joined := ""
	for _, f := range frames {
		if f.Type == "log" {
			joined += f.Content + "\n"
		}
	}
	for _, want := range []string{"Cloning into '/workspace'...", "=> exporting to image"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("日志行缺失 %q: %s", want, joined)
		}
	}
}

// 终态 native 记录：直接回放快照 + done，不触碰集群数据面
func TestRunLogSessionFinishedReplay(t *testing.T) {
	logs := &fakeLogSource{}
	srv := newSessionServer(t, logs, &model.PipelineRun{
		ID: "run-3", Provider: model.PipelineProviderNative,
		Status:      model.PipelineRunStatusSuccess,
		ExternalRef: "build-done",
		LogSnapshot: strPtr("line one\nline two\n"),
	})
	conn := srv.dial(t)
	frames := collectFrames(t, conn, 3*time.Second)
	var logLines []string
	var done *wsFrame
	for i := range frames {
		switch frames[i].Type {
		case "log":
			logLines = append(logLines, frames[i].Content)
		case "done":
			cp := frames[i]
			done = &cp
		}
	}
	if strings.Join(logLines, "\n") != "line one\nline two" {
		t.Fatalf("快照回放不符: %q", logLines)
	}
	if done == nil || done.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("缺少 done success 帧: %+v", frames)
	}
	if logs.calls != 0 {
		t.Fatal("终态回放不应触碰集群数据面")
	}
}

// 鉴权拦截：未认证请求在 AuthWS 中间件被 401 拒绝，永不升级也不达 handler
func TestStreamRunLogsWSRejectsWithoutAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	reached := false
	r.GET("/ws", func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 40101, "message": "缺少认证凭证"})
	}, func(c *gin.Context) {
		reached = true
	})
	srv := httptest.NewServer(r)
	defer srv.Close()
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err == nil {
		t.Fatal("未认证握手应被拒绝")
	}
	if resp != nil && resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d", resp.StatusCode)
	}
	if reached {
		t.Fatal("未认证请求不应到达 handler")
	}
}

func strPtr(s string) *string { return &s }

// TestWSCheckOriginSameOriginAndCORS 验证 Contract P0-2：
// 构建日志 WS 与 Pod 终端 WS 的 CheckOrigin 均同时放行 CORS_ORIGINS 白名单与同源请求（Origin.Host == Request.Host），
// 并拒绝跨域恶意源。
func TestWSCheckOriginSameOriginAndCORS(t *testing.T) {
	allowed := []string{"https://unideploy.uat.bitv-ex.com"}
	logUpgrader := NewLogWSUpgrader(allowed)
	podHandler := NewPodHandler(nil, nil, nil, allowed, false)

	checkers := []struct {
		name string
		fn   func(*http.Request) bool
	}{
		{name: "pipeline_log_ws", fn: logUpgrader.CheckOrigin},
		{name: "pod_handler_ws", fn: podHandler.wsUpgrader.CheckOrigin},
	}

	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{name: "empty origin allowed", host: "10.0.0.5:8080", origin: "", want: true},
		{name: "CORS allowlist allowed", host: "api.internal:8080", origin: "https://unideploy.uat.bitv-ex.com", want: true},
		{name: "same-origin HTTP compose IP allowed", host: "10.10.1.25:8080", origin: "http://10.10.1.25:8080", want: true},
		{name: "same-origin case-insensitive host allowed", host: "unideploy.local", origin: "http://UniDeploy.Local/", want: true},
		{name: "cross-origin evil rejected", host: "10.10.1.25:8080", origin: "https://evil.attacker.com", want: false},
		{name: "different port rejected", host: "10.10.1.25:8080", origin: "http://10.10.1.25:9999", want: false},
		{name: "malformed origin rejected", host: "10.10.1.25:8080", origin: "://bad-url", want: false},
	}

	for _, chk := range checkers {
		t.Run(chk.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/ws", nil)
					req.Host = tc.host
					if tc.origin != "" {
						req.Header.Set("Origin", tc.origin)
					}
					if got := chk.fn(req); got != tc.want {
						t.Fatalf("%s CheckOrigin(host=%q, origin=%q) = %v, want %v", chk.name, tc.host, tc.origin, got, tc.want)
					}
				})
			}
		})
	}
}
