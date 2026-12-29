package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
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

// TestDORAIncludesTakeoverItems E5：接管应用纳入 DORA 部署频率与逐日趋势。
// 口径：接管 item 的 ArgoCD sync 成功（status='success' 且 argocd_app_name 非空）
// 按 (task_id, app_name, namespace) 去重取 MIN(finished_at) 计入部署频率与逐日趋势；
// rolled_back / 未到 ArgoCD 阶段（argocd_app_name=”）/ MR 模式（options.create_mr）排除；
// lead time / MTTR / 变更失败率保持不含接管。
func TestDORAIncludesTakeoverItems(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	testDB.Exec(`TRUNCATE deployment_records, pipelines, pipeline_runs, deployment_approvals, notification_outbox, artifacts, applications, environments, takeover_items, takeover_tasks CASCADE`)

	now := time.Now().UTC()
	// 锚点：12 小时前的 UTC 时刻。不用「当日 01:00 UTC」这类当日确定点：
	// 查询窗口上界为 now，00:00–01:00 UTC 运行时该点在未来会被过滤；
	// 相对锚点则永不落窗外，且断言日期取锚点自身，与夹具恒同日，消除午夜 flaky。
	anchor := now.Add(-12 * time.Hour)
	app := &model.Application{Name: "dora-takeover-app", GitRepo: "https://git.example.com/team/dora-takeover.git", CreatedBy: "dora-user"}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:          "dora-takeover-env",
		K8sClusterURL: "https://k8s-dora-takeover.example.com:6443",
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		ArgoCDURL:     "https://argocd-dora-takeover.example.com",
		ArgoCDToken:   "dora-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	// 平台基线：1 条 success 部署（锚点时刻）
	if err := testDB.Create(&model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "dora-user",
		CreatedAt:     anchor,
	}).Error; err != nil {
		t.Fatalf("创建部署记录失败: %v", err)
	}

	task := &model.TakeoverTask{
		EnvID:      env.ID,
		Status:     model.TakeoverStatusSuccess,
		Options:    model.TakeoverTaskOptions{AutoSync: true},
		FinishedAt: &anchor,
	}
	if err := testDB.Create(task).Error; err != nil {
		t.Fatalf("创建接管任务失败: %v", err)
	}
	// MR 模式任务：首次 sync 在合并后，平台无感知，排除
	mrTask := &model.TakeoverTask{
		EnvID:      env.ID,
		Status:     model.TakeoverStatusSuccess,
		Options:    model.TakeoverTaskOptions{CreateMR: true},
		FinishedAt: &anchor,
	}
	if err := testDB.Create(mrTask).Error; err != nil {
		t.Fatalf("创建 MR 接管任务失败: %v", err)
	}

	finished := func(offset time.Duration) *time.Time {
		ts := anchor.Add(offset)
		return &ts
	}
	createItem := func(taskID, appName, status, argoApp string, finishedAt *time.Time) {
		t.Helper()
		if err := testDB.Create(&model.TakeoverItem{
			TaskID:        taskID,
			AppName:       appName,
			Namespace:     "default",
			Status:        status,
			ArgoCDAppName: argoApp,
			FinishedAt:    finishedAt,
		}).Error; err != nil {
			t.Fatalf("创建接管 item 失败: %v", err)
		}
	}
	// item1：success + ArgoCD sync 成功 → 计入（去重组的 MIN，锚点当日）
	createItem(task.ID, "takeover-app-1", model.TakeoverStatusSuccess, "takeover-app-1-default", finished(0))
	// item2：同 (task, app, ns) 重复行（retry 重跑，finished_at 更晚）→ 与 item1 去重后计 1
	createItem(task.ID, "takeover-app-1", model.TakeoverStatusSuccess, "takeover-app-1-default", finished(time.Minute))
	// item3：rolled_back → 排除
	createItem(task.ID, "takeover-app-2", model.TakeoverStatusRolledBack, "takeover-app-2-default", finished(0))
	// item4：success 但未到 ArgoCD 阶段（argocd_app_name=''）→ 排除
	createItem(task.ID, "takeover-app-3", model.TakeoverStatusSuccess, "", finished(0))
	// item5：MR 模式任务的 sync 成功 → 排除
	createItem(mrTask.ID, "takeover-app-4", model.TakeoverStatusSuccess, "takeover-app-4-default", finished(0))

	resp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/dora?days=30", adminTok, nil), http.StatusOK, 0)
	var dora struct {
		DeploymentFrequency float64  `json:"deployment_frequency"`
		LeadTimeSeconds     *float64 `json:"lead_time_seconds"`
		MTTRSeconds         *float64 `json:"mttr_seconds"`
		ChangeFailureRate   float64  `json:"change_failure_rate"`
		Methodology         string   `json:"methodology"`
		Daily               []struct {
			Date        string `json:"date"`
			Deployments int64  `json:"deployments"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(resp.Data, &dora); err != nil {
		t.Fatalf("解析 DORA 响应失败: %v", err)
	}
	// 部署频率：平台 1 + 接管去重 1 = 2 次 / 30 天 = 0.07
	if dora.DeploymentFrequency != 0.07 {
		t.Fatalf("部署频率应 0.07（平台 1 + 接管去重 1）: %v", dora.DeploymentFrequency)
	}
	// 逐日趋势锚点日：平台 1 + 接管去重 1 = 2（日期取夹具锚点，与运行时刻解耦）
	// 逐日趋势按看板受众时区（Asia/Shanghai）翻日，断言同步换算
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	day := anchor.In(loc).Format("2006-01-02")
	found := false
	for _, p := range dora.Daily {
		if p.Date != day {
			continue
		}
		found = true
		if p.Deployments != 2 {
			t.Fatalf("逐日趋势锚点日应 2（平台 1 + 接管去重 1）: %d", p.Deployments)
		}
	}
	if !found {
		t.Fatalf("逐日趋势缺少锚点日 %s", day)
	}
	// lead time / MTTR / 变更失败率保持不含接管
	if dora.LeadTimeSeconds != nil || dora.MTTRSeconds != nil {
		t.Fatalf("lead time / MTTR 不得含接管: %v / %v", dora.LeadTimeSeconds, dora.MTTRSeconds)
	}
	if dora.ChangeFailureRate != 0 {
		t.Fatalf("变更失败率不得含接管: %v", dora.ChangeFailureRate)
	}
	// 口径声明必须显式含接管
	if !strings.Contains(dora.Methodology, "接管") {
		t.Fatalf("methodology 必须声明接管口径: %s", dora.Methodology)
	}
}

// TestDashboardDrift R29：ArgoCD OutOfSync 应用聚合展示（v2.0 平台绑定口径，排除未纳管外部应用）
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
			{"metadata":{"name":"unmanaged-app"},"spec":{"destination":{"server":"` + clusterURL + `"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}},
			{"metadata":{"name":"other-cluster"},"spec":{"destination":{"server":"https://elsewhere.example.com"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}}
		]}`))
	})
	fakeArgo := httptest.NewServer(mux)
	t.Cleanup(fakeArgo.Close)

	env := &model.Environment{
		Name:          "drift-env",
		K8sClusterURL: clusterURL,
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		ArgoCDURL:     fakeArgo.URL,
		ArgoCDToken:   "drift-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	seedBoundApp := func(appName, argoName string, targetEnv *model.Environment) {
		app := &model.Application{Name: appName, CreatedBy: "admin"}
		if err := testDB.Create(app).Error; err != nil {
			t.Fatalf("创建应用 %s 失败: %v", appName, err)
		}
		binding := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     targetEnv.ID,
			Namespace:         appName,
			RepoURL:           "https://gitlab.example.com/team/config.git",
			Revision:          "master",
			KustomizePath:     "envs/" + targetEnv.Name + "/" + appName,
			WorkloadKind:      model.WorkloadKindDeployment,
			WorkloadName:      appName,
			ArgoCDApplication: argoName,
		}
		if err := testDB.Create(binding).Error; err != nil {
			t.Fatalf("创建绑定 %s 失败: %v", argoName, err)
		}
	}
	seedBoundApp("drift-app", "drift-app", env)
	seedBoundApp("synced-app", "synced-app", env)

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
	// 只统计平台已绑定纳管的应用：unmanaged-app 与 other-cluster 均被排除
	if drift.TotalApps != 2 {
		t.Fatalf("本集群平台纳管应用总数应 2: %d", drift.TotalApps)
	}
	if drift.DriftApps != 1 || len(drift.Items) != 1 {
		t.Fatalf("漂移应用应 1: %d / %d", drift.DriftApps, len(drift.Items))
	}
	if drift.Items[0].Application != "drift-app" || drift.Items[0].Environment != "drift-env" || drift.Items[0].SyncStatus != "OutOfSync" {
		t.Fatalf("漂移条目不正确: %+v", drift.Items[0])
	}
	for _, it := range drift.Items {
		if it.Application == "unmanaged-app" || it.Application == "other-cluster" {
			t.Fatalf("未纳管外部 ArgoCD 应用不应出现在漂移列表中: %+v", it)
		}
	}

	// 第二环境共享同一 ArgoCD 实例 + 同一集群：漂移汇总不得重复计数
	envB := &model.Environment{
		Name:          "drift-env-b",
		K8sClusterURL: clusterURL,
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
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

// 共享同一 ArgoCD 的多个环境：按 application_gitops_bindings 精确归属对应环境，
// 并排除未在平台绑定的外部游离 ArgoCD 应用
func TestDashboardDriftSharedArgoCDInClusterAttribution(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	stamp := fmt.Sprintf("%d", time.Now().UnixNano())
	envAName := "inc-a-" + stamp
	envBName := "inc-b-" + stamp
	argoPayload := fmt.Sprintf(`{"items":[
		{"metadata":{"name":"svc-%s"},"spec":{"destination":{"server":"https://kubernetes.default.svc"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}},
		{"metadata":{"name":"svc-%s"},"spec":{"destination":{"server":"https://kubernetes.default.svc"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}},
		{"metadata":{"name":"orphan-%s"},"spec":{"destination":{"server":"https://kubernetes.default.svc"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}},
		{"metadata":{"name":"synced-%s"},"spec":{"destination":{"server":"https://kubernetes.default.svc"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}},
		{"metadata":{"name":"unmanaged-%s"},"spec":{"destination":{"server":"https://kubernetes.default.svc"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}}
	]}`, envAName, envBName, stamp, stamp, stamp)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(argoPayload))
	})
	fakeArgo := httptest.NewServer(mux)
	t.Cleanup(fakeArgo.Close)

	mkEnv := func(name string) *model.Environment {
		return &model.Environment{
			Name:          name,
			K8sClusterURL: "https://unused-" + name + ".example.com:6443",
			K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
			ArgoCDURL:     fakeArgo.URL,
			ArgoCDToken:   "tok",
			RegistryURL:   "registry.example.com/team",
		}
	}
	envA := mkEnv(envAName)
	envB := mkEnv(envBName)
	if err := testDB.Create(envA).Error; err != nil {
		t.Fatalf("创建环境 A 失败: %v", err)
	}
	if err := testDB.Create(envB).Error; err != nil {
		t.Fatalf("创建环境 B 失败: %v", err)
	}
	seedBinding := func(appName, argoName string, targetEnv *model.Environment) {
		app := &model.Application{Name: appName, CreatedBy: "admin"}
		if err := testDB.Create(app).Error; err != nil {
			t.Fatalf("创建应用 %s 失败: %v", appName, err)
		}
		binding := &model.ApplicationGitOpsBinding{
			ApplicationID:     app.ID,
			EnvironmentID:     targetEnv.ID,
			Namespace:         appName,
			RepoURL:           "https://gitlab.example.com/team/config.git",
			Revision:          "master",
			KustomizePath:     "envs/" + targetEnv.Name + "/" + appName,
			WorkloadKind:      model.WorkloadKindDeployment,
			WorkloadName:      appName,
			ArgoCDApplication: argoName,
		}
		if err := testDB.Create(binding).Error; err != nil {
			t.Fatalf("创建绑定 %s 失败: %v", argoName, err)
		}
	}
	seedBinding("svc-a-"+stamp, "svc-"+envAName, envA)
	seedBinding("svc-b-"+stamp, "svc-"+envBName, envB)
	seedBinding("orphan-"+stamp, "orphan-"+stamp, envA)
	seedBinding("synced-"+stamp, "synced-"+stamp, envA)

	resp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/drift", adminTok, nil), http.StatusOK, 0)
	var drift struct {
		TotalApps int `json:"total_apps"`
		DriftApps int `json:"drift_apps"`
		Items     []struct {
			Application string `json:"application"`
			Environment string `json:"environment"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Data, &drift); err != nil {
		t.Fatalf("解析漂移响应失败: %v", err)
	}
	if drift.TotalApps != 4 {
		t.Fatalf("共享 ArgoCD 组平台纳管总应用应 4（排除未纳管 unmanaged，不重复/不丢失）: %d items=%+v", drift.TotalApps, drift.Items)
	}
	if drift.DriftApps != 3 {
		t.Fatalf("共享 ArgoCD 组漂移应 3: %d", drift.DriftApps)
	}
	gotEnv := map[string]string{}
	for _, it := range drift.Items {
		gotEnv[it.Application] = it.Environment
	}
	if gotEnv["svc-"+envAName] != envAName {
		t.Fatalf("svc-%s 应归属 %s，实际 %q", envAName, envAName, gotEnv["svc-"+envAName])
	}
	if gotEnv["svc-"+envBName] != envBName {
		t.Fatalf("svc-%s 应归属 %s（不得算给首个环境），实际 %q", envBName, envBName, gotEnv["svc-"+envBName])
	}
	if gotEnv["orphan-"+stamp] != envAName {
		t.Fatalf("orphan-%s 应归属绑定环境 %s，实际 %q", stamp, envAName, gotEnv["orphan-"+stamp])
	}
	if _, ok := gotEnv["synced-"+stamp]; ok {
		t.Fatal("Synced 应用不应出现在漂移条目")
	}
	if _, ok := gotEnv["unmanaged-"+stamp]; ok {
		t.Fatal("未绑定纳管的外部 ArgoCD 应用不应出现在漂移条目")
	}
}
