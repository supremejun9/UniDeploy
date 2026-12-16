package integration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// TestDashboardHealthEndpoint 交付健康度端点：结构断言（4 维度、分数范围、
// 评级枚举），不锁具体分数——共享库数据随其他用例变化
func TestDashboardHealthEndpoint(t *testing.T) {
	server := newTestServer(t)
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/health", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Score      *float64 `json:"score"`
		PrevScore  *float64 `json:"prev_score"`
		Grade      string   `json:"grade"`
		WindowDays int      `json:"window_days"`
		Dimensions []struct {
			Key    string   `json:"key"`
			Label  string   `json:"label"`
			Value  *float64 `json:"value"`
			Weight int      `json:"weight"`
		} `json:"dimensions"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析健康度失败: %v", err)
	}
	if result.WindowDays != 30 {
		t.Fatalf("统计窗口应为 30 天，实际 %d", result.WindowDays)
	}
	if len(result.Dimensions) != 4 {
		t.Fatalf("应返回 4 个维度，实际 %d", len(result.Dimensions))
	}
	wantKeys := map[string]bool{"build": false, "deploy": false, "approval": false, "gitops": false}
	for _, d := range result.Dimensions {
		if _, ok := wantKeys[d.Key]; !ok {
			t.Fatalf("未知维度 %q", d.Key)
		}
		wantKeys[d.Key] = true
		if d.Value != nil && (*d.Value < 0 || *d.Value > 100) {
			t.Fatalf("维度 %s 数值应落在 0-100，实际 %v", d.Key, *d.Value)
		}
	}
	for key, seen := range wantKeys {
		if !seen {
			t.Fatalf("缺少维度 %s", key)
		}
	}
	if result.Score != nil && (*result.Score < 0 || *result.Score > 100) {
		t.Fatalf("健康分应落在 0-100，实际 %v", *result.Score)
	}
}

// TestDashboardFailureReasonsEndpoint 失败原因分布端点：种子一条 failed 部署
// 与一条 failed 构建，归一化后应出现在 top 列表且计数正确
func TestDashboardFailureReasonsEndpoint(t *testing.T) {
	server := newTestServer(t)
	appID, envID := createAppAndEnv(t, server, "failreason-svc", "staging-failreason", "http://argocd-unused")
	pipeline := map[string]any{
		"id":               "f6000000-0000-0000-0000-000000000001",
		"application_id":   appID,
		"jenkins_job_name": "failreason-job",
	}
	if err := testDB.Table("pipelines").Create(pipeline).Error; err != nil {
		t.Fatalf("插入 pipeline 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = testDB.Exec("DELETE FROM pipelines WHERE id = ?", pipeline["id"]).Error
	})

	now := time.Now()
	deployID := "f7000000-0000-0000-0000-000000000001"
	runID := "f8000000-0000-0000-0000-000000000001"
	deploy := map[string]any{
		"id":             deployID,
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v1.0.0",
		"status":         "failed",
		"operator":       "tester",
		"description":    "发布备注不应作为失败原因",
		"error_message":  "健康检查未通过  ",
		"created_at":     now,
		"updated_at":     now,
	}
	if err := testDB.Table("deployment_records").Create(deploy).Error; err != nil {
		t.Fatalf("插入失败部署失败: %v", err)
	}
	run := map[string]any{
		"id":             runID,
		"pipeline_id":    pipeline["id"],
		"status":         "failed",
		"triggered_by":   "tester",
		"parameters":     []byte(`{}`),
		"failure_detail": []byte(`{"summary": "镜像拉取超时"}`),
		"created_at":     now,
		"updated_at":     now,
	}
	if err := testDB.Table("pipeline_runs").Create(run).Error; err != nil {
		t.Fatalf("插入失败构建失败: %v", err)
	}
	t.Cleanup(func() {
		_ = testDB.Exec("DELETE FROM deployment_records WHERE id = ?", deployID).Error
		_ = testDB.Exec("DELETE FROM pipeline_runs WHERE id = ?", runID).Error
	})

	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/failure-reasons", developerTok, nil), http.StatusOK, 0)
	var result struct {
		WindowHours int `json:"window_hours"`
		Total       int `json:"total"`
		Items       []struct {
			Reason string `json:"reason"`
			Count  int    `json:"count"`
		} `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析失败原因失败: %v", err)
	}
	if result.WindowHours != 24 {
		t.Fatalf("默认窗口应为 24h，实际 %d", result.WindowHours)
	}
	reasons := map[string]int{}
	for _, it := range result.Items {
		reasons[it.Reason] = it.Count
	}
	if reasons["健康检查未通过"] < 1 {
		t.Fatalf("部署失败原因应出现在分布中，实际 %+v", result.Items)
	}
	if _, ok := reasons["发布备注不应作为失败原因"]; ok {
		t.Fatalf("用户发布备注不得被当作失败原因: %+v", result.Items)
	}
	if reasons["镜像拉取超时"] < 1 {
		t.Fatalf("构建失败原因应出现在分布中，实际 %+v", result.Items)
	}
}

// TestDashboardHeatmapEndpoint 发布时段热力图端点：窗口与分桶结构断言
func TestDashboardHeatmapEndpoint(t *testing.T) {
	server := newTestServer(t)
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/heatmap?days=14", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Days  int `json:"days"`
		Cells []struct {
			Dow    int   `json:"dow"`
			Bucket int   `json:"bucket"`
			Count  int64 `json:"count"`
		} `json:"cells"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析热力图失败: %v", err)
	}
	if result.Days != 14 {
		t.Fatalf("热力图窗口应为 14 天，实际 %d", result.Days)
	}
	for _, c := range result.Cells {
		if c.Dow < 0 || c.Dow > 6 || c.Bucket < 0 || c.Bucket > 5 || c.Count < 1 {
			t.Fatalf("分桶越界: %+v", c)
		}
	}
}
