package handler

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
)

// nodeSessionServer 直达 nodeLogSession 的测试服务器：绕过 DB 归属校验与
// 节点查询（集成测试面），聚焦节点会话帧协议
type nodeSessionServer struct {
	*httptest.Server
	node *model.PipelineRunNode
}

func newNodeSessionServer(t *testing.T, logs nativeLogSource, node *model.PipelineRunNode) *nodeSessionServer {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &PipelineHandler{nativeLogs: logs}
	r := gin.New()
	r.GET("/api/v1/pipeline-run-nodes/:id/logs/ws", func(c *gin.Context) {
		h.dialWS(c, func(conn *websocket.Conn) {
			h.nodeLogSession(conn, node)
		})
	})
	srv := &nodeSessionServer{Server: httptest.NewServer(r), node: node}
	t.Cleanup(srv.Close)
	return srv
}

func (s *nodeSessionServer) dialNode(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(s.URL, "http")+"/api/v1/pipeline-run-nodes/"+s.node.ID+"/logs/ws", nil)
	if err != nil {
		t.Fatalf("握手失败: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// shell 活跃节点：status → main 容器日志 → done(success)，不跟随 buildkit 容器序列
func TestNodeLogSessionShellFollowsMainOnly(t *testing.T) {
	logs := &fakeLogSource{
		pod: &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sh-pod"}},
		job: &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "sh-1"},
			Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
				Type:   batchv1.JobComplete,
				Status: corev1.ConditionTrue,
			}}},
		},
		logs: map[string][]string{
			"main":      {"hello from shell", "bye"},
			"buildkit":  {"SHOULD NOT APPEAR"},
			"git-clone": {"SHOULD NOT APPEAR"},
		},
	}
	node := &model.PipelineRunNode{ID: "rn-1", RunID: "run-1", NodeName: "lint", NodeType: model.NodeTypeShell, Status: model.NodeStatusRunning, ExternalRef: "sh-1"}
	srv := newNodeSessionServer(t, logs, node)
	conn := srv.dialNode(t)
	frames := collectFrames(t, conn, 3*time.Second)
	if len(frames) == 0 || frames[0].Type != "status" || frames[0].Status != model.NodeStatusRunning {
		t.Fatalf("首帧应为 status，实际 %+v", frames)
	}
	var lines []string
	for _, f := range frames[1:] {
		if f.Type == "log" {
			lines = append(lines, f.Content)
		}
	}
	if len(lines) != 2 || lines[0] != "hello from shell" {
		t.Fatalf("应只收到 main 容器日志，实际 %v", lines)
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != model.NodeStatusSuccess {
		t.Fatalf("终帧应为 done(success)，实际 %+v", last)
	}
}

// argocd_deploy 节点：无 K8s Job 日志流，活跃时推 ws_unsupported（前端降级信号）
func TestNodeLogSessionArgoCDUnsupported(t *testing.T) {
	logs := &fakeLogSource{}
	node := &model.PipelineRunNode{ID: "rn-2", RunID: "run-1", NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy, Status: model.NodeStatusRunning, ExternalRef: "deploy-rec-1"}
	srv := newNodeSessionServer(t, logs, node)
	conn := srv.dialNode(t)
	frames := collectFrames(t, conn, 3*time.Second)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Reason != "ws_unsupported" {
		t.Fatalf("期望单条 ws_unsupported 帧，实际 %+v", frames)
	}
	if logs.calls != 0 {
		t.Fatal("argocd 节点会话不应触碰 native 数据面")
	}
}

// 终态节点：回放 log_snapshot + done，不依赖集群侧 Job 存活
func TestNodeLogSessionTerminalReplaysSnapshot(t *testing.T) {
	logs := &fakeLogSource{}
	snapshot := "line one\nline two\n"
	node := &model.PipelineRunNode{ID: "rn-3", RunID: "run-1", NodeName: "build", NodeType: model.NodeTypeBuildKit, Status: model.NodeStatusFailed, ExternalRef: "build-1", LogSnapshot: &snapshot}
	srv := newNodeSessionServer(t, logs, node)
	conn := srv.dialNode(t)
	frames := collectFrames(t, conn, 3*time.Second)
	if len(frames) != 4 {
		t.Fatalf("期望 status+2 行日志+done，实际 %+v", frames)
	}
	if frames[0].Type != "status" || frames[0].Status != model.NodeStatusFailed {
		t.Fatalf("首帧应为 status(failed)，实际 %+v", frames[0])
	}
	if frames[1].Content != "line one" || frames[2].Content != "line two" {
		t.Fatalf("快照回放不符，实际 %+v", frames[1:])
	}
	last := frames[len(frames)-1]
	if last.Type != "done" || last.Status != model.NodeStatusFailed {
		t.Fatalf("终帧应为 done(failed)，实际 %+v", last)
	}
	if logs.calls != 0 {
		t.Fatal("终态回放不应触碰 native 数据面")
	}
}

// 活跃节点 external_ref 缺失（尚未拉起 Job）：推 missing_external_ref 由前端重连
func TestNodeLogSessionMissingExternalRef(t *testing.T) {
	logs := &fakeLogSource{}
	node := &model.PipelineRunNode{ID: "rn-4", RunID: "run-1", NodeName: "build", NodeType: model.NodeTypeShell, Status: model.NodeStatusPending, ExternalRef: ""}
	srv := newNodeSessionServer(t, logs, node)
	conn := srv.dialNode(t)
	frames := collectFrames(t, conn, 3*time.Second)
	if len(frames) != 1 || frames[0].Type != "error" || frames[0].Reason != "missing_external_ref" {
		t.Fatalf("期望单条 missing_external_ref 帧，实际 %+v", frames)
	}
}
