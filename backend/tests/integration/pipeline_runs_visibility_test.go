package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// R01 聚合列表资源级隔离（复核遗留）：GET /pipeline-runs 不带 pipeline_id 时，
// 非成员仅能见到自己可见应用的 run 元数据（状态/triggered_by/参数不泄露给
// 仅持 pipelines:view 的横向用户）；单流水线路径（/pipelines/{id}/runs 与
// 带 pipeline_id 的聚合调用）维持 requirePipelineVisible 不变
func TestPipelineRunsAggregateVisibility(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)

	// 应用 A：developer 创建（owner，自己可见）；应用 B：dev2 创建（developer 非成员）
	appA := createAppAs(t, server, developerTok, "runs-vis-app-a")
	appB := createAppAs(t, server, dev2Tok, "runs-vis-app-b")
	pipelineA := createPipelineForApp(t, server, appA, map[string]any{"jenkins_job_name": "runs-vis-job-a", "auto_trigger": false})
	pipelineB := createPipelineForApp(t, server, appB, map[string]any{"jenkins_job_name": "runs-vis-job-b", "auto_trigger": false})

	runA := model.PipelineRun{PipelineID: pipelineA, Status: model.PipelineRunStatusSuccess, TriggeredBy: "dev-user"}
	if err := testDB.Create(&runA).Error; err != nil {
		t.Fatal(err)
	}
	runB := model.PipelineRun{PipelineID: pipelineB, Status: model.PipelineRunStatusSuccess, TriggeredBy: "dev2-user"}
	if err := testDB.Create(&runB).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testDB.Where("pipeline_id = ?", pipelineA).Delete(&model.PipelineRun{})
		testDB.Where("pipeline_id = ?", pipelineB).Delete(&model.PipelineRun{})
	})

	type runPage struct {
		Items []struct {
			ID         string `json:"id"`
			PipelineID string `json:"pipeline_id"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	collect := func(t *testing.T, token string) map[string]bool {
		t.Helper()
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs", token, nil), http.StatusOK, 0)
		var page runPage
		if err := json.Unmarshal(env.Data, &page); err != nil {
			t.Fatalf("解析聚合列表失败: %v", err)
		}
		seen := map[string]bool{}
		for _, item := range page.Items {
			seen[item.PipelineID] = true
		}
		return seen
	}

	// 非成员 developer：仅见自己参与的应用 run，dev2 应用的 run 不可见
	seen := collect(t, developerTok)
	if !seen[pipelineA] {
		t.Fatal("聚合列表应包含自己应用的 run")
	}
	if seen[pipelineB] {
		t.Fatal("非成员不应枚举到他人应用的 run")
	}

	// dev2 对称：仅见应用 B 的 run
	seen = collect(t, dev2Tok)
	if !seen[pipelineB] {
		t.Fatal("聚合列表应包含自己应用的 run")
	}
	if seen[pipelineA] {
		t.Fatal("非成员不应枚举到他人应用的 run")
	}

	// admin 绕过归属：全量可见
	seen = collect(t, adminTok)
	if !seen[pipelineA] || !seen[pipelineB] {
		t.Fatal("admin 聚合列表应同时包含两个应用的 run")
	}
}
