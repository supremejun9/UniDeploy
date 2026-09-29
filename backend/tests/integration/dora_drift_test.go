package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// TestDashboardDORA R28：DORA 四指标统计——独占窗口内造精确数据，断言四个数值。
// 本测试清空部署/构建/应用相关表（集成测试串行执行，先行测试的数据已使用完毕，
// 后续测试均自建数据，不受影响）
func TestDashboardDORA(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	testDB.Exec(`TRUNCATE deployment_records, pipelines, pipeline_runs, deployment_approvals, notification_outbox, artifacts, applications, environments CASCADE`)

	now := time.Now()
	app := &model.Application{Name: "dora-app", GitRepo: "https://git.example.com/team/dora.git", CreatedBy: "dora-user"}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:          "dora-env",
		K8sClusterURL: "https://k8s-dora.example.com:6443",
		K8sKubeconfig: fakeKubeconfig("https://unused.example.com"),
		ArgoCDURL:     "https://argocd-dora.example.com",
		ArgoCDToken:   "dora-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	// 成功构建：5h 前结束 → 距离部署 started_at（4h 前）恰好 3600s（lead time 中位数）
	pipeline := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "dora-job"}
	if err := testDB.Create(pipeline).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	buildFinished := now.Add(-5 * time.Hour)
	buildStarted := buildFinished.Add(-30 * time.Minute)
	if err := testDB.Create(&model.PipelineRun{
		PipelineID:  pipeline.ID,
		Status:      model.PipelineRunStatusSuccess,
		TriggeredBy: "dora-user",
		StartedAt:   &buildStarted,
		FinishedAt:  &buildFinished,
	}).Error; err != nil {
		t.Fatalf("创建构建记录失败: %v", err)
	}

	createDeployment := func(status string, createdAt, startedAt, finishedAt time.Time) {
		t.Helper()
		s, f := startedAt, finishedAt
		if err := testDB.Create(&model.DeploymentRecord{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			ImageTag:      "v1.0.0",
			Status:        status,
			Operator:      "dora-user",
			CreatedAt:     createdAt,
			StartedAt:     &s,
			FinishedAt:    &f,
		}).Error; err != nil {
			t.Fatalf("创建部署记录失败: %v", err)
		}
	}
	// success：4h 前（lead time 样本）
	createDeployment(model.DeploymentStatusSuccess, now.Add(-4*time.Hour), now.Add(-4*time.Hour), now.Add(-3*time.Hour-time.Minute))
	// success：2h 前
	createDeployment(model.DeploymentStatusSuccess, now.Add(-2*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour))
	// failed：10h 前结束 → 下一次 success 在 8h 前 → MTTR = 7200s
	createDeployment(model.DeploymentStatusFailed, now.Add(-12*time.Hour), now.Add(-11*time.Hour), now.Add(-10*time.Hour))
	createDeployment(model.DeploymentStatusSuccess, now.Add(-8*time.Hour), now.Add(-8*time.Hour), now.Add(-7*time.Hour))

	resp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/dora?days=30", adminTok, nil), http.StatusOK, 0)
	var dora struct {
		Days                int      `json:"days"`
		DeploymentFrequency float64  `json:"deployment_frequency"`
		LeadTimeSeconds     *float64 `json:"lead_time_seconds"`
		MTTRSeconds         *float64 `json:"mttr_seconds"`
		ChangeFailureRate   float64  `json:"change_failure_rate"`
		Methodology         string   `json:"methodology"`
	}
	if err := json.Unmarshal(resp.Data, &dora); err != nil {
		t.Fatalf("解析 DORA 响应失败: %v", err)
	}
	if dora.Days != 30 {
		t.Fatalf("days 应为 30: %d", dora.Days)
	}
	if dora.LeadTimeSeconds != nil {
	}
	if dora.MTTRSeconds != nil {
	}
	// 部署频率：3 次 success / 30 天 = 0.1
	if dora.DeploymentFrequency != 0.1 {
		t.Fatalf("部署频率应 0.1: %v", dora.DeploymentFrequency)
	}
	// 变更失败率：1 failed / (3 success + 1 failed) = 0.25
	if dora.ChangeFailureRate != 0.25 {
		t.Fatalf("变更失败率应 0.25: %v", dora.ChangeFailureRate)
	}
	// lead time：两个 success 部署各自匹配窗口内最近构建——
	// d1（started -4h）对应构建（finished -5h）lead=3600；
	// d2（started -2h）同窗口内也命中该构建 lead=10800 → 中位 7200
	if dora.LeadTimeSeconds == nil || *dora.LeadTimeSeconds != 7200 {
		t.Fatalf("lead time 应 7200: %v", dora.LeadTimeSeconds)
	}
	// MTTR：唯一 failed → 下一次 success 间隔 7200s
	if dora.MTTRSeconds == nil || *dora.MTTRSeconds != 7200 {
		t.Fatalf("MTTR 应 7200: %v", dora.MTTRSeconds)
	}
	// 近似口径必须在 methodology 字段显式声明（禁区：不许静默近似）
	if dora.Methodology == "" {
		t.Fatal("methodology 不得为空（lead time 近似口径必须声明）")
	}
}

// TestDashboardDrift R29：ArgoCD OutOfSync 应用聚合展示
func TestDashboardDrift(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)

	const clusterURL = "https://k8s-drift.example.com:6443"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[
			{"metadata":{"name":"drift-app"},"spec":{"destination":{"server":"` + clusterURL + `"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}},
			{"metadata":{"name":"synced-app"},"spec":{"destination":{"server":"` + clusterURL + `"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}},
			{"metadata":{"name":"other-cluster"},"spec":{"destination":{"server":"https://elsewhere.example.com"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}}
		]}`))
	})
	fakeArgo := httptest.NewServer(mux)
	t.Cleanup(fakeArgo.Close)

	env := &model.Environment{
		Name:          "drift-env",
		K8sClusterURL: clusterURL,
		K8sKubeconfig: fakeKubeconfig("https://unused.example.com"),
		ArgoCDURL:     fakeArgo.URL,
		ArgoCDToken:   "drift-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	resp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/drift", adminTok, nil), http.StatusOK, 0)
	var drift struct {
		TotalApps int `json:"total_apps"`
		DriftApps int `json:"drift_apps"`
		Items     []struct {
			Application string `json:"application"`
			Environment string `json:"environment"`
			SyncStatus  string `json:"sync_status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Data, &drift); err != nil {
		t.Fatalf("解析漂移响应失败: %v", err)
	}
	// 只统计指向本集群的应用：other-cluster 被过滤
	if drift.TotalApps != 2 {
		t.Fatalf("本集群应用总数应 2: %d", drift.TotalApps)
	}
	if drift.DriftApps != 1 || len(drift.Items) != 1 {
		t.Fatalf("漂移应用应 1: %d / %d", drift.DriftApps, len(drift.Items))
	}
	if drift.Items[0].Application != "drift-app" || drift.Items[0].Environment != "drift-env" || drift.Items[0].SyncStatus != "OutOfSync" {
		t.Fatalf("漂移条目不正确: %+v", drift.Items[0])
	}

	// 第二环境共享同一 ArgoCD 实例 + 同一集群：漂移汇总不得重复计数
	envB := &model.Environment{
		Name:          "drift-env-b",
		K8sClusterURL: clusterURL,
		K8sKubeconfig: fakeKubeconfig("https://unused.example.com"),
		ArgoCDURL:     fakeArgo.URL,
		ArgoCDToken:   "drift-token-b",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(envB).Error; err != nil {
		t.Fatalf("创建第二环境失败: %v", err)
	}

	resp = requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/drift", adminTok, nil), http.StatusOK, 0)
	if err := json.Unmarshal(resp.Data, &drift); err != nil {
		t.Fatalf("解析漂移响应失败: %v", err)
	}
	// 同一 drifted app 只计一条:drift_apps 与单环境口径一致;
	// synced-app 也不得跨环境重复计入 total_apps(否则为 3)
	if drift.TotalApps != 2 {
		t.Fatalf("共享 ArgoCD 的双环境本集群应用总数应去重为 2: %d", drift.TotalApps)
	}
	if drift.DriftApps != 1 || len(drift.Items) != 1 {
		t.Fatalf("共享 ArgoCD 的双环境漂移应去重为 1: %d / %d", drift.DriftApps, len(drift.Items))
	}
	if drift.Items[0].Application != "drift-app" || drift.Items[0].Environment != "drift-env" {
		t.Fatalf("去重后应保留首个命中环境条目: %+v", drift.Items[0])
	}
}
