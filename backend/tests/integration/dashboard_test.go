package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

func TestDashboardOverview(t *testing.T) {
	server := newTestServer(t)
	mock := newMockJenkinsServer()
	_ = mock

	appID, envID := createAppAndEnv(t, server, "dash-svc-a", "staging-dash", "http://argocd-unused")
	appID2, _ := createAppAndEnv(t, server, "dash-svc-b", "staging-dash2", "http://argocd-unused")

	uuid := func(i int) string {
		return "d0000000-0000-0000-0000-" + fmt.Sprintf("%012d", i)
	}
	pipeline := map[string]any{
		"id":               "e0000000-0000-0000-0000-000000000001",
		"application_id":   appID,
		"jenkins_job_name": "dash-job",
	}
	if err := testDB.Table("pipelines").Create(pipeline).Error; err != nil {
		t.Fatalf("插入 pipeline 失败: %v", err)
	}

	type seedRow struct {
		id     string
		app    string
		tag    string
		status string
		dur    int
		at     time.Time
	}
	// 统计口径为 UTC 天：种子直接构造 UTC 绝对时间，避免时区歧义
	utcToday := time.Now().UTC().Truncate(24 * time.Hour)
	rows := []seedRow{
		// 今日部署：3 条（2 成功 1 失败）
		{uuid(1), appID, "v1.0.0", "success", 30, utcToday.Add(3 * time.Hour)},
		{uuid(2), appID, "v1.0.1", "success", 50, utcToday.Add(4 * time.Hour)},
		{uuid(3), appID2, "v1.0.0", "failed", 40, utcToday.Add(5 * time.Hour)},
		// 昨日部署：1 条成功
		{uuid(4), appID, "v0.9.0", "success", 20, utcToday.Add(-24 * time.Hour).Add(3 * time.Hour)},
		// 40 天前的旧数据（不应计入 30 天平均）
		{uuid(5), appID, "v0.1.0", "success", 9999, utcToday.AddDate(0, 0, -40)},
	}
	for i, row := range rows {
		created := row.at
		record := map[string]any{
			"id":               row.id,
			"application_id":   row.app,
			"environment_id":   envID,
			"image_tag":        row.tag,
			"status":           row.status,
			"operator":         "tester",
			"started_at":       created,
			"finished_at":      created,
			"duration_seconds": row.dur,
			"created_at":       created,
			"updated_at":       created,
		}
		if err := testDB.Table("deployment_records").Create(record).Error; err != nil {
			t.Fatalf("插入部署记录 %d 失败: %v", i, err)
		}
	}

	// 构建记录：今日 2 条（1 成功 1 失败），昨日 1 条成功
	type seedBuild struct {
		id     string
		status string
		dur    int
		at     time.Time
		build  int
	}
	builds := []seedBuild{
		{"c0000000-0000-0000-0000-000000000001", "success", 80, utcToday.Add(3 * time.Hour), 1},
		{"c0000000-0000-0000-0000-000000000002", "failed", 100, utcToday.Add(5 * time.Hour), 2},
		{"c0000000-0000-0000-0000-000000000003", "success", 60, utcToday.Add(-24 * time.Hour).Add(3 * time.Hour), 3},
	}
	for i, b := range builds {
		created := b.at
		run := map[string]any{
			"id":               b.id,
			"pipeline_id":      pipeline["id"],
			"jenkins_build_id": b.build,
			"status":           b.status,
			"triggered_by":     "tester",
			"parameters":       []byte(`{}`),
			"started_at":       created,
			"finished_at":      created,
			"duration_seconds": b.dur,
			"created_at":       created,
			"updated_at":       created,
		}
		if err := testDB.Table("pipeline_runs").Create(run).Error; err != nil {
			t.Fatalf("插入构建记录 %d 失败: %v", i, err)
		}
	}

	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/overview", developerTok, nil), http.StatusOK, 0)
	var result struct {
		TotalApplications     int64   `json:"total_applications"`
		TotalDeploymentsToday int64   `json:"total_deployments_today"`
		DeploymentsYesterday  int64   `json:"deployments_yesterday"`
		DeploymentSuccessRate float64 `json:"deployment_success_rate"`
		TotalBuildsToday      int64   `json:"total_builds_today"`
		BuildsYesterday       int64   `json:"builds_yesterday"`
		BuildSuccessRate      float64 `json:"build_success_rate"`
		AvgDeploymentDuration *int    `json:"avg_deployment_duration"`
		AvgBuildDuration      *int    `json:"avg_build_duration"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析概览失败: %v", err)
	}
	// 前置测试也插入了应用/记录，这里断言相对关系而非精确值
	if result.TotalApplications < 2 {
		t.Fatalf("应用总数应 >= 2，实际 %d", result.TotalApplications)
	}
	if result.TotalDeploymentsToday < 3 {
		t.Fatalf("今日部署应 >= 3，实际 %d", result.TotalDeploymentsToday)
	}
	if result.DeploymentsYesterday < 1 {
		t.Fatalf("昨日部署应 >= 1，实际 %d", result.DeploymentsYesterday)
	}
	if result.TotalBuildsToday < 2 {
		t.Fatalf("今日构建应 >= 2，实际 %d", result.TotalBuildsToday)
	}
	if result.BuildsYesterday < 1 {
		t.Fatalf("昨日构建应 >= 1，实际 %d", result.BuildsYesterday)
	}
	if result.AvgDeploymentDuration == nil {
		t.Fatal("应返回近 30 天平均部署耗时")
	} else if *result.AvgDeploymentDuration > 300 {
		t.Fatalf("平均部署耗时应排除 40 天前旧数据（9999s），实际 %d", *result.AvgDeploymentDuration)
	}
	if result.AvgBuildDuration == nil || *result.AvgBuildDuration <= 0 {
		t.Fatal("应返回平均构建耗时")
	}
}

func TestDashboardActivity(t *testing.T) {
	server := newTestServer(t)
	appID, envID := createAppAndEnv(t, server, "activity-svc", "staging-act", "http://argocd-unused")

	pipeline := map[string]any{
		"id":               "e1000000-0000-0000-0000-000000000001",
		"application_id":   appID,
		"jenkins_job_name": "activity-job",
	}
	if err := testDB.Table("pipelines").Create(pipeline).Error; err != nil {
		t.Fatalf("插入 pipeline 失败: %v", err)
	}

	now := time.Now()
	// 交替插入部署与构建，验证合并倒序。
	// 时间取「刚发生」：全量跑时前序测试的记录都在过去，本测试两条必进
	// Activity 的 LIMIT 20 窗口（-30min 造数在 race 全量下会被挤出截断面）
	deployID := "b1000000-0000-0000-0000-000000000001"
	created := now.Add(-2 * time.Second)
	if err := testDB.Table("deployment_records").Create(map[string]any{
		"id":               deployID,
		"application_id":   appID,
		"environment_id":   envID,
		"image_tag":        "v2.0.0",
		"status":           "success",
		"operator":         "zhangsan",
		"started_at":       created,
		"finished_at":      created,
		"duration_seconds": 38,
		"created_at":       created,
		"updated_at":       created,
	}).Error; err != nil {
		t.Fatalf("插入部署记录失败: %v", err)
	}

	// 失败部署：error_summary 必须取系统写入的 error_message，而不是用户发布备注 description
	failedWithReasonID := "b1000000-0000-0000-0000-000000000002"
	created = now.Add(-3 * time.Second)
	if err := testDB.Table("deployment_records").Create(map[string]any{
		"id":               failedWithReasonID,
		"application_id":   appID,
		"environment_id":   envID,
		"image_tag":        "v2.0.1",
		"status":           "failed",
		"operator":         "zhangsan",
		"description":      "用户发布备注（不应作为失败原因）",
		"error_message":    "健康检查未通过",
		"started_at":       created,
		"finished_at":      created,
		"duration_seconds": 12,
		"created_at":       created,
		"updated_at":       created,
	}).Error; err != nil {
		t.Fatalf("插入失败部署记录失败: %v", err)
	}
	// 仅有发布备注、无 error_message 的失败部署：error_summary 应为空而不是回退 description
	failedWithoutReasonID := "b1000000-0000-0000-0000-000000000003"
	created = now.Add(-4 * time.Second)
	if err := testDB.Table("deployment_records").Create(map[string]any{
		"id":               failedWithoutReasonID,
		"application_id":   appID,
		"environment_id":   envID,
		"image_tag":        "v2.0.2",
		"status":           "failed",
		"operator":         "zhangsan",
		"description":      "仅发布备注不是失败原因",
		"started_at":       created,
		"finished_at":      created,
		"duration_seconds": 12,
		"created_at":       created,
		"updated_at":       created,
	}).Error; err != nil {
		t.Fatalf("插入无失败原因部署记录失败: %v", err)
	}

	buildID := "c1000000-0000-0000-0000-000000000001"
	created = now.Add(-1 * time.Second)
	if err := testDB.Table("pipeline_runs").Create(map[string]any{
		"id":               buildID,
		"pipeline_id":      pipeline["id"],
		"jenkins_build_id": 234,
		"status":           "success",
		"triggered_by":     "webhook",
		"parameters":       []byte(`{}`),
		"started_at":       created,
		"finished_at":      created,
		"duration_seconds": 86,
		"created_at":       created,
		"updated_at":       created,
	}).Error; err != nil {
		t.Fatalf("插入构建记录失败: %v", err)
	}

	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/activity", developerTok, nil), http.StatusOK, 0)
	var items []struct {
		ID              string  `json:"id"`
		Type            string  `json:"type"`
		ApplicationName string  `json:"application_name"`
		Environment     *string `json:"environment"`
		ImageTag        *string `json:"image_tag"`
		Status          string  `json:"status"`
		Operator        string  `json:"operator"`
		DurationSeconds *int    `json:"duration_seconds"`
		ErrorSummary    *string `json:"error_summary"`
		CreatedAt       string  `json:"created_at"`
		DetailURL       string  `json:"detail_url"`
	}
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatalf("解析活动列表失败: %v", err)
	}
	if len(items) < 2 {
		t.Fatalf("至少应有 2 条活动，实际 %d", len(items))
	}
	// 其他测试可能插入了更新/更旧的数据，这里只对本测试的两条记录断言合并与排序
	var deployItem, buildItem *struct {
		ID              string  `json:"id"`
		Type            string  `json:"type"`
		ApplicationName string  `json:"application_name"`
		Environment     *string `json:"environment"`
		ImageTag        *string `json:"image_tag"`
		Status          string  `json:"status"`
		Operator        string  `json:"operator"`
		DurationSeconds *int    `json:"duration_seconds"`
		ErrorSummary    *string `json:"error_summary"`
		CreatedAt       string  `json:"created_at"`
		DetailURL       string  `json:"detail_url"`
	}
	var failedItem, failedNoReasonItem *struct {
		ID              string  `json:"id"`
		Type            string  `json:"type"`
		ApplicationName string  `json:"application_name"`
		Environment     *string `json:"environment"`
		ImageTag        *string `json:"image_tag"`
		Status          string  `json:"status"`
		Operator        string  `json:"operator"`
		DurationSeconds *int    `json:"duration_seconds"`
		ErrorSummary    *string `json:"error_summary"`
		CreatedAt       string  `json:"created_at"`
		DetailURL       string  `json:"detail_url"`
	}
	for i := range items {
		switch items[i].ID {
		case deployID:
			deployItem = &items[i]
		case buildID:
			buildItem = &items[i]
		case failedWithReasonID:
			failedItem = &items[i]
		case failedWithoutReasonID:
			failedNoReasonItem = &items[i]
		}
	}
	if buildItem == nil || deployItem == nil {
		t.Fatalf("活动列表应同时包含部署与构建记录: deploy=%v build=%v", deployItem != nil, buildItem != nil)
	}
	if failedItem == nil || failedNoReasonItem == nil {
		t.Fatalf("活动列表应包含失败部署记录: withReason=%v withoutReason=%v", failedItem != nil, failedNoReasonItem != nil)
	}
	if failedItem.ErrorSummary == nil || *failedItem.ErrorSummary != "健康检查未通过" {
		t.Fatalf("失败部署活动简报应取 error_message，实际 %v", failedItem.ErrorSummary)
	}
	if failedNoReasonItem.ErrorSummary != nil {
		t.Fatalf("缺少 error_message 时不得把发布备注当失败原因: %q", *failedNoReasonItem.ErrorSummary)
	}
	if buildItem.Type != "build" {
		t.Fatalf("构建活动类型不正确: %s", buildItem.Type)
	}
	if buildItem.Operator != "webhook" || buildItem.Environment != nil {
		t.Fatalf("构建活动字段不正确: operator=%s env=%v", buildItem.Operator, buildItem.Environment)
	}
	if buildItem.DetailURL != "/pipelines" {
		t.Fatalf("构建活动跳转不正确: %s", buildItem.DetailURL)
	}
	// 合并倒序：构建（-1s）应排在部署（-2s）之前
	deployIdx, buildIdx := -1, -1
	for i := range items {
		if items[i].ID == deployID {
			deployIdx = i
		}
		if items[i].ID == buildID {
			buildIdx = i
		}
	}
	if buildIdx > deployIdx {
		t.Fatalf("构建应排在部署之前（时间倒序）: build=%d deploy=%d", buildIdx, deployIdx)
	}
	// 部署活动字段
	if deployItem.Type != "deployment" || deployItem.Environment == nil || deployItem.ImageTag == nil || *deployItem.ImageTag != "v2.0.0" {
		t.Fatalf("部署活动字段不正确: %+v", *deployItem)
	}
	if deployItem.DetailURL != "/deployments/history?id="+deployID {
		t.Fatalf("部署活动跳转不正确: %s", deployItem.DetailURL)
	}
	// 全列表倒序
	for i := 1; i < len(items); i++ {
		if items[i-1].CreatedAt < items[i].CreatedAt {
			t.Fatal("活动应按时间倒序")
		}
	}
}

func TestDashboardEnvironments(t *testing.T) {
	server := newTestServer(t)
	appID, envID := createAppAndEnv(t, server, "envdash-svc", "staging-env", "http://argocd-unused")

	now := time.Now()
	// 24h 内：2 成功 1 失败 + 1 在途（pending_approval 不计入成功率分母）
	type envSeed struct {
		id     string
		status string
		ago    time.Duration
	}
	seed := []envSeed{
		{"b2000000-0000-0000-0000-000000000001", "success", 1 * time.Hour},
		{"b2000000-0000-0000-0000-000000000002", "success", 2 * time.Hour},
		{"b2000000-0000-0000-0000-000000000003", "failed", 3 * time.Hour},
		{"b2000000-0000-0000-0000-000000000004", "pending_approval", 4 * time.Hour},
	}
	for i, row := range seed {
		created := now.Add(-row.ago)
		if err := testDB.Table("deployment_records").Create(map[string]any{
			"id":             row.id,
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
			"status":         row.status,
			"operator":       "tester",
			"created_at":     created,
			"updated_at":     created,
		}).Error; err != nil {
			t.Fatalf("插入部署记录 %d 失败: %v", i, err)
		}
	}

	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/environments", developerTok, nil), http.StatusOK, 0)
	var items []struct {
		Environment           string  `json:"environment"`
		IsActive              bool    `json:"is_active"`
		ClusterStatus         string  `json:"cluster_status"`
		TotalPods             int     `json:"total_pods"`
		DeploymentsLast24h    int64   `json:"deployments_last_24h"`
		DeploymentSuccessRate float64 `json:"deployment_success_rate"`
		DegradedApps          int     `json:"degraded_apps"`
	}
	if err := json.Unmarshal(env.Data, &items); err != nil {
		t.Fatalf("解析环境健康失败: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("应返回环境列表")
	}
	targetIdx := -1
	for i := range items {
		if items[i].Environment == "staging-env" {
			targetIdx = i
		}
	}
	if targetIdx < 0 {
		t.Fatal("应包含 staging-env")
	}
	target := items[targetIdx]
	if target.ClusterStatus != "unknown" {
		t.Fatalf("未做过连通性测试的环境应为 unknown，实际 %s", target.ClusterStatus)
	}
	if target.DeploymentsLast24h < 3 {
		t.Fatalf("24h 部署数应 >= 3，实际 %d", target.DeploymentsLast24h)
	}
	if target.DeploymentSuccessRate != 66.7 {
		t.Fatalf("成功率应为 66.7，实际 %v", target.DeploymentSuccessRate)
	}
}

func TestDashboardTrends(t *testing.T) {
	server := newTestServer(t)
	appID, envID := createAppAndEnv(t, server, "trend-svc", "staging-trend", "http://argocd-unused")

	pipeline := map[string]any{
		"id":               "e2000000-0000-0000-0000-000000000001",
		"application_id":   appID,
		"jenkins_job_name": "trend-job",
	}
	if err := testDB.Table("pipelines").Create(pipeline).Error; err != nil {
		t.Fatalf("插入 pipeline 失败: %v", err)
	}

	utcToday := time.Now().UTC().Truncate(24 * time.Hour)
	// 今天 2 条部署 + 1 条构建；6 天前 1 条部署（UTC 绝对时间，消除时区歧义）
	seed := []struct {
		table string
		id    string
		pipe  bool
		at    time.Time
	}{
		{"deployment_records", "b3000000-0000-0000-0000-000000000001", false, utcToday.Add(3 * time.Hour)},
		{"deployment_records", "b3000000-0000-0000-0000-000000000002", false, utcToday.Add(5 * time.Hour)},
		{"deployment_records", "b3000000-0000-0000-0000-000000000003", false, utcToday.AddDate(0, 0, -6).Add(3 * time.Hour)},
		{"pipeline_runs", "c3000000-0000-0000-0000-000000000001", true, utcToday.Add(4 * time.Hour)},
	}
	for i, row := range seed {
		created := row.at
		record := map[string]any{
			"id":         row.id,
			"status":     "success",
			"created_at": created,
			"updated_at": created,
		}
		if row.pipe {
			record["pipeline_id"] = pipeline["id"]
			record["triggered_by"] = "tester"
			record["parameters"] = []byte(`{}`)
			record["started_at"] = created
		} else {
			record["application_id"] = appID
			record["environment_id"] = envID
			record["image_tag"] = "v1.0.0"
			record["operator"] = "tester"
		}
		if err := testDB.Table(row.table).Create(record).Error; err != nil {
			t.Fatalf("插入趋势数据 %d 失败: %v", i, err)
		}
	}
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/dashboard/trends", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Deployments []struct {
			Date  string `json:"date"`
			Count int64  `json:"count"`
		} `json:"deployments"`
		Builds []struct {
			Date  string `json:"date"`
			Count int64  `json:"count"`
		} `json:"builds"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析趋势失败: %v", err)
	}
	if len(result.Deployments) != 7 || len(result.Builds) != 7 {
		t.Fatalf("趋势应返回 7 天数据，实际 %d/%d", len(result.Deployments), len(result.Builds))
	}
	todayStr := utcToday.Format("2006-01-02")
	var todayDeploy, todayBuild int64
	for _, p := range result.Deployments {
		if p.Date == todayStr {
			todayDeploy = p.Count
		}
	}
	for _, p := range result.Builds {
		if p.Date == todayStr {
			todayBuild = p.Count
		}
	}
	if todayDeploy < 2 {
		t.Fatalf("今日部署趋势应 >= 2，实际 %d", todayDeploy)
	}
	if todayBuild < 1 {
		t.Fatalf("今日构建趋势应 >= 1，实际 %d", todayBuild)
	}
	// 第一天（6 天前）应有 1 条部署
	if result.Deployments[0].Count < 1 {
		t.Fatalf("6 天前应有部署数据点，实际 %d", result.Deployments[0].Count)
	}
	// 中间无数据日期应补 0
	if result.Builds[1].Count != 0 {
		t.Fatalf("无数据日期应补 0，实际 %d", result.Builds[1].Count)
	}
}

// TestDashboardPermission 验证 dashboard 6 接口按数据语义受权限控制：
// overview/activity/trends/dora 需 deployments:view，environments/drift 需 environments:view。
// 既有用例以 developer token 断言 200（developer 内置含两权限点）即正向覆盖。
const noDashPermUserID = "00000000-0000-0000-0000-00000000a007"

func TestDashboardPermission(t *testing.T) {
	server := newTestServer(t)

	// 自定义角色仅含 users:manage：显式角色并集非空（不触发内置 developer 回退），
	// 且不含 deployments:view / environments:view → dashboard 全部 403
	role := &model.Role{Name: "dash-noperm-role", Permissions: model.StringList{model.PermUsersManage}}
	if err := testDB.Where("name = ?", role.Name).First(role).Error; err != nil {
		if err := testDB.Create(role).Error; err != nil {
			t.Fatalf("创建自定义角色失败: %v", err)
		}
	}
	u := model.User{ID: noDashPermUserID, Username: "noperm-user", Role: "dash-noperm-role", AuthSource: model.AuthSourceLocal}
	if err := testDB.Create(&u).Error; err != nil {
		var count int64
		if err := testDB.Model(&model.User{}).Where("id = ?", noDashPermUserID).Count(&count).Error; err != nil || count == 0 {
			t.Fatalf("创建无权限用户失败: %v", err)
		}
	}
	// 重建绑定，保证幂等且不受上次运行遗留关联影响
	if err := testDB.Where("user_id = ?", noDashPermUserID).Delete(&model.UserRole{}).Error; err != nil {
		t.Fatalf("清理旧角色绑定失败: %v", err)
	}
	if err := testDB.Create(&model.UserRole{UserID: noDashPermUserID, RoleID: role.ID}).Error; err != nil {
		t.Fatalf("绑定自定义角色失败: %v", err)
	}
	tok, err := testJWT.Generate(noDashPermUserID, "noperm-user", "dash-noperm-role", 0)
	if err != nil {
		t.Fatalf("生成 Token 失败: %v", err)
	}

	for _, path := range []string{
		"/api/v1/dashboard/overview",
		"/api/v1/dashboard/activity",
		"/api/v1/dashboard/resources",
		"/api/v1/dashboard/trends",
		"/api/v1/dashboard/dora",
		"/api/v1/dashboard/environments",
		"/api/v1/dashboard/drift",
	} {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, path, tok, nil), http.StatusForbidden, 40301)
	}
}

// TestDashboardPermissionDeployViewOnly 锁定语义分组：仅持 deployments:view 的角色
// 应可访问 overview/activity/trends/dora（200），environments/drift 仍 403。
// 若路由权限点张冠李戴（environments/drift 挂 deployments:view）此用例将失败。
const dashDeployViewUserID = "00000000-0000-0000-0000-00000000a008"

func TestDashboardPermissionDeployViewOnly(t *testing.T) {
	server := newTestServer(t)

	role := &model.Role{Name: "dash-deployview-role", Permissions: model.StringList{model.PermDeploymentsView}}
	if err := testDB.Where("name = ?", role.Name).First(role).Error; err != nil {
		if err := testDB.Create(role).Error; err != nil {
			t.Fatalf("创建自定义角色失败: %v", err)
		}
	}
	u := model.User{ID: dashDeployViewUserID, Username: "deployview-user", Role: "dash-deployview-role", AuthSource: model.AuthSourceLocal}
	if err := testDB.Create(&u).Error; err != nil {
		var count int64
		if err := testDB.Model(&model.User{}).Where("id = ?", dashDeployViewUserID).Count(&count).Error; err != nil || count == 0 {
			t.Fatalf("创建仅 deployments:view 用户失败: %v", err)
		}
	}
	if err := testDB.Where("user_id = ?", dashDeployViewUserID).Delete(&model.UserRole{}).Error; err != nil {
		t.Fatalf("清理旧角色绑定失败: %v", err)
	}
	if err := testDB.Create(&model.UserRole{UserID: dashDeployViewUserID, RoleID: role.ID}).Error; err != nil {
		t.Fatalf("绑定自定义角色失败: %v", err)
	}
	tok, err := testJWT.Generate(dashDeployViewUserID, "deployview-user", "dash-deployview-role", 0)
	if err != nil {
		t.Fatalf("生成 Token 失败: %v", err)
	}

	for _, path := range []string{
		"/api/v1/dashboard/overview",
		"/api/v1/dashboard/activity",
		"/api/v1/dashboard/resources",
		"/api/v1/dashboard/trends",
		"/api/v1/dashboard/dora",
	} {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, path, tok, nil), http.StatusOK, 0)
	}
	for _, path := range []string{
		"/api/v1/dashboard/environments",
		"/api/v1/dashboard/drift",
	} {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, path, tok, nil), http.StatusForbidden, 40301)
	}
}
