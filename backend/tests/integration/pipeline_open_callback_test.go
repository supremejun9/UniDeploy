package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// newOpenCallbackServer 构造带开放回调路由的测试服务（回调令牌固定）
func newOpenCallbackServer(t *testing.T) *gin.Engine {
	t.Helper()
	return newTestServer(t, withOpenCallbackToken("open-cb-token"))
}

func seedCallbackPipeline(t *testing.T, server *gin.Engine) (*model.Application, *model.Pipeline, *model.PipelineRun) {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", adminTok, map[string]any{
		"name":     "cb-app",
		"git_repo": "https://git.example.com/team/cb-app.git",
	}), http.StatusCreated, 0)
	var app model.Application
	_ = json.Unmarshal(env.Data, &app)

	env = requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+app.ID+"/pipeline", adminTok, map[string]any{
		"jenkins_job_name": "team/cb-job",
	}), http.StatusCreated, 0)
	var pipeline model.Pipeline
	_ = json.Unmarshal(env.Data, &pipeline)

	// 直接触发一次构建（Jenkins 未配置时触发被拒绝），改为直写运行记录 fixture
	run := &model.PipelineRun{
		PipelineID:  pipeline.ID,
		Status:      model.PipelineRunStatusPending,
		TriggeredBy: "ut",
		Parameters:  model.ParamMap{"BRANCH": "main"},
	}
	if err := testDB.Create(run).Error; err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	t.Cleanup(func() {
		testDB.Unscoped().Where("pipeline_id = ?", pipeline.ID).Delete(&model.PipelineRun{})
		testDB.Unscoped().Where("id = ?", pipeline.ID).Delete(&model.Pipeline{})
		testDB.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return &app, &pipeline, run
}

func postOpenCallback(t *testing.T, server *gin.Engine, token string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		t.Fatalf("编码请求体失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/open/pipelines/callback", &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-UniDeploy-Token", token)
	}
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	return w
}

// fail-closed：未配置令牌的路由（默认 server）一律 401
func TestOpenCallbackRejectedWithoutServerToken(t *testing.T) {
	server := newTestServer(t)
	w := postOpenCallback(t, server, "open-cb-token", map[string]any{
		"pipeline_id": "00000000-0000-0000-0000-00000000f001",
		"status":      "success",
	})
	requireEnvelope(t, w, http.StatusUnauthorized, 40101)
}

// 令牌不匹配 401
func TestOpenCallbackRejectsBadToken(t *testing.T) {
	server := newOpenCallbackServer(t)
	_, pipeline, _ := seedCallbackPipeline(t, server)
	w := postOpenCallback(t, server, "wrong-token", map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "success",
	})
	requireEnvelope(t, w, http.StatusUnauthorized, 40101)
}

// 非法 status 400
func TestOpenCallbackRejectsInvalidStatus(t *testing.T) {
	server := newOpenCallbackServer(t)
	_, pipeline, _ := seedCallbackPipeline(t, server)
	w := postOpenCallback(t, server, "open-cb-token", map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "deployed-to-prod",
	})
	requireEnvelope(t, w, http.StatusBadRequest, 40001)
}

// 合法回调推进终态：状态 success、IMAGE_TAG 合入参数、build_log 落为日志快照
func TestOpenCallbackAdvancesRun(t *testing.T) {
	server := newOpenCallbackServer(t)
	_, pipeline, run := seedCallbackPipeline(t, server)

	env := requireEnvelope(t, postOpenCallback(t, server, "open-cb-token", map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "success",
		"image_tag":   "v2.3.4",
		"build_log":   "gitlab ci log tail\n",
	}), http.StatusOK, 0)
	if !bytes.Contains(env.Data, []byte(`"updated":true`)) {
		t.Fatalf("回调应报告已更新，响应: %s", env.Data)
	}

	var fresh model.PipelineRun
	if err := testDB.Where("id = ?", run.ID).First(&fresh).Error; err != nil {
		t.Fatalf("查询运行记录失败: %v", err)
	}
	if fresh.Status != model.PipelineRunStatusSuccess {
		t.Fatalf("期望 success，实际 %s", fresh.Status)
	}
	if fresh.Parameters["IMAGE_TAG"] != "v2.3.4" || fresh.Parameters["BRANCH"] != "main" {
		t.Fatalf("参数合并结果不符合预期: %v", fresh.Parameters)
	}
	if fresh.LogSnapshot == nil || !bytes.Contains([]byte(*fresh.LogSnapshot), []byte("gitlab ci log tail")) {
		t.Fatalf("构建日志未落为快照: %v", fresh.LogSnapshot)
	}

	// 终态后重复回调：updated=false
	env = requireEnvelope(t, postOpenCallback(t, server, "open-cb-token", map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "failed",
	}), http.StatusOK, 0)
	if !bytes.Contains(env.Data, []byte(`"updated":false`)) {
		t.Fatalf("终态后重复回调不应再更新，响应: %s", env.Data)
	}
}

// running 回调推进 pending → running
func TestOpenCallbackMarksRunning(t *testing.T) {
	server := newOpenCallbackServer(t)
	_, pipeline, run := seedCallbackPipeline(t, server)

	requireEnvelope(t, postOpenCallback(t, server, "open-cb-token", map[string]any{
		"pipeline_id": pipeline.ID,
		"status":      "running",
	}), http.StatusOK, 0)

	var fresh model.PipelineRun
	if err := testDB.Where("id = ?", run.ID).First(&fresh).Error; err != nil {
		t.Fatalf("查询运行记录失败: %v", err)
	}
	if fresh.Status != model.PipelineRunStatusRunning {
		t.Fatalf("期望 running，实际 %s", fresh.Status)
	}
}
