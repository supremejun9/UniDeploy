package dashboard

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// ---- 纯函数：健康分合成与评级 ----

func dim(v *float64, w int) HealthDimension {
	return HealthDimension{Value: v, Weight: w, Sample: minHealthSample}
}

func fptr(v float64) *float64 { return &v }

func TestHealthScoreWeighted(t *testing.T) {
	dims := []HealthDimension{
		dim(fptr(80), 25), dim(fptr(100), 25), dim(fptr(90), 25), dim(fptr(90), 25),
	}
	if got := healthScore(dims); got == nil || *got != 90 {
		t.Fatalf("加权均分应为 90，实际 %v", got)
	}
}

// 无样本维度不参与合成：权重按剩余维度归一，而非把缺失维度当 0 分
func TestHealthScoreSkipsMissingDims(t *testing.T) {
	dims := []HealthDimension{
		dim(fptr(90), 25), dim(fptr(90), 25), dim(nil, 25), dim(nil, 25),
	}
	if got := healthScore(dims); got == nil || *got != 90 {
		t.Fatalf("缺失维度应被剔除后合成，期望 90，实际 %v", got)
	}
}

// 少样本维度不参与合成：上一窗口仅 1 次部署成功即得 100% 属统计噪声
func TestHealthScoreSkipsSmallSampleDims(t *testing.T) {
	small := HealthDimension{Value: fptr(100), Weight: 25, Sample: 1}
	enough := HealthDimension{Value: fptr(80), Weight: 25, Sample: minHealthSample}
	if got := healthScore([]HealthDimension{small, enough}); got == nil || *got != 80 {
		t.Fatalf("样本不足维度应被剔除，期望 80，实际 %v", got)
	}
	if got := healthScore([]HealthDimension{small}); got != nil {
		t.Fatalf("全部维度样本不足时应返回 nil，实际 %v", got)
	}
}

func TestHealthScoreAllMissing(t *testing.T) {
	dims := []HealthDimension{dim(nil, 25), dim(nil, 25)}
	if got := healthScore(dims); got != nil {
		t.Fatalf("全部维度无样本时应返回 nil，实际 %v", got)
	}
}

func TestHealthGradeBoundaries(t *testing.T) {
	cases := []struct {
		score float64
		want  string
	}{
		{90, "优秀"}, {89.9, "良好"}, {75, "良好"}, {74.9, "中等"}, {60, "中等"}, {59.9, "需关注"},
	}
	for _, c := range cases {
		if got := healthGrade(fptr(c.score)); got != c.want {
			t.Fatalf("grade(%v)=%q，期望 %q", c.score, got, c.want)
		}
	}
	if healthGrade(nil) != "" {
		t.Fatal("无分数时评级应为空串")
	}
}

func TestNormalizeHealthWeights(t *testing.T) {
	p := model.PlatformSettings{}
	p.NormalizeHealthWeights()
	if p.HealthWeightBuild != 25 || p.HealthWeightDeploy != 25 ||
		p.HealthWeightApproval != 25 || p.HealthWeightGitops != 25 {
		t.Fatalf("全 0 应归一化为各 25，实际 %+v", p)
	}
	p = model.PlatformSettings{HealthWeightBuild: 40, HealthWeightDeploy: 30, HealthWeightApproval: 20, HealthWeightGitops: 10}
	p.NormalizeHealthWeights()
	if p.HealthWeightBuild != 40 {
		t.Fatalf("非全 0 不应被改写，实际 %+v", p)
	}
}

// ---- 数据库用例（共享 ut_dashboard，库不可达时跳过） ----

func TestApprovalSLA(t *testing.T) {
	dashTestDBHandle(t)
	svc := &Service{db: dashTestDB}
	now := time.Now()
	start := now.Add(-24 * time.Hour)
	end := now.Add(time.Hour)

	appID, envID := seedHealthApp(t)

	// 审批单对部署记录有 FK：先落部署行，再以相同 ID 前缀挂审批单
	deployID := func(seq int) string { return fmt.Sprintf("b1000000-0000-0000-0000-%012d", seq) }
	for seq := 1; seq <= 5; seq++ {
		created := now.Add(-time.Duration(seq) * time.Hour)
		record := map[string]any{
			"id":             deployID(seq),
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
			"status":         "success",
			"operator":       "tester",
			"created_at":     created,
			"updated_at":     created,
		}
		if err := dashTestDB.Table("deployment_records").Create(record).Error; err != nil {
			t.Fatalf("插入审批用部署记录 %d 失败: %v", seq, err)
		}
		t.Cleanup(func() {
			_ = dashTestDB.Unscoped().Table("deployment_records").Where("id = ?", deployID(seq)).Delete(nil).Error
		})
	}

	// 前缀隔离：窗口过滤 + 唯一前缀，避免共享库遗留数据干扰
	prefix := "b0000000-0000-0000-0000-" // 本文件审批单专用前缀
	_ = dashTestDB.Unscoped().Table("deployment_approvals").
		Where("id LIKE ?", prefix+"%").Delete(&model.DeploymentApproval{}).Error

	seed := []struct {
		seq          int
		status       string
		created      time.Time
		decidedAfter time.Duration
	}{
		{1, "approved", now.Add(-10 * time.Hour), 30 * time.Minute}, // 达标
		{2, "approved", now.Add(-9 * time.Hour), 5 * time.Hour},     // 超时
		{3, "rejected", now.Add(-8 * time.Hour), 1 * time.Hour},     // 达标
		{4, "expired", now.Add(-7 * time.Hour), 72 * time.Hour},     // 不达标
		{5, "approved", now.AddDate(0, 0, -3), time.Hour},           // 窗口外，不计
	}
	for _, s := range seed {
		id := prefix + fmt.Sprintf("%012d", s.seq)
		row := map[string]any{
			"id":            id,
			"deployment_id": deployID(s.seq),
			"status":        s.status,
			"approvers":     []byte(`["tester"]`),
			"expires_at":    s.created.Add(48 * time.Hour),
			"created_at":    s.created,
			"updated_at":    s.created.Add(s.decidedAfter),
		}
		if err := dashTestDB.Table("deployment_approvals").Create(row).Error; err != nil {
			t.Fatalf("插入审批单 %s 失败: %v", id, err)
		}
		t.Cleanup(func() {
			_ = dashTestDB.Exec("DELETE FROM deployment_approvals WHERE id = ?", id).Error
		})
	}

	rate, decided, err := svc.approvalSLA(context.Background(), start, end)
	if err != nil {
		t.Fatalf("approvalSLA 失败: %v", err)
	}
	if decided != 4 {
		t.Fatalf("decided 应为 4（approved/rejected/expired），实际 %d", decided)
	}
	if rate == nil || *rate != 50 {
		t.Fatalf("SLA 达成率应为 50%%，实际 %v", rate)
	}
}

func TestFailureReasonsGrouping(t *testing.T) {
	dashTestDBHandle(t)
	svc := &Service{db: dashTestDB}
	now := time.Now()

	appID, envID := seedHealthApp(t)

	pipeline := map[string]any{
		"id":               "f1000000-0000-0000-0000-000000000001",
		"application_id":   appID,
		"jenkins_job_name": "health-fail-job",
	}
	if err := dashTestDB.Table("pipelines").Create(pipeline).Error; err != nil {
		t.Fatalf("插入 pipeline 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = dashTestDB.Unscoped().Table("pipelines").Where("id = ?", pipeline["id"]).Delete(nil).Error
	})

	mkDeploy := func(id, status, reason, desc string) {
		record := map[string]any{
			"id":             id,
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
			"status":         status,
			"operator":       "tester",
			"description":    desc,
			"error_message":  reason,
			"created_at":     now,
			"updated_at":     now,
		}
		if err := dashTestDB.Table("deployment_records").Create(record).Error; err != nil {
			t.Fatalf("插入部署记录 %s 失败: %v", id, err)
		}
		t.Cleanup(func() {
			_ = dashTestDB.Exec("DELETE FROM deployment_records WHERE id = ?", id).Error
		})
	}
	// 归一化语义：首尾空白剔除、连续空白折叠为单个空格——
	// 两行差异仅首尾空白的合并为一条；中间空白的折叠为另一条
	mkDeploy("f2000000-0000-0000-0000-000000000001", "failed", "镜像拉取超时", "发布备注 A")
	mkDeploy("f2000000-0000-0000-0000-000000000002", "failed", "  镜像拉取超时\t", "")
	mkDeploy("f2000000-0000-0000-0000-000000000003", "aborted", " 镜像拉取超时 ", "发布备注 C")
	mkDeploy("f2000000-0000-0000-0000-000000000004", "success", "不应计入", "")
	// 只有用户发布备注、无系统失败原因：不得把 description 当失败原因计入
	mkDeploy("f2000000-0000-0000-0000-000000000005", "failed", "", "仅发布备注不是失败原因")

	mkBuild := func(id, summary string) {
		record := map[string]any{
			"id":             id,
			"pipeline_id":    pipeline["id"],
			"status":         "failed",
			"triggered_by":   "tester",
			"parameters":     []byte(`{}`),
			"failure_detail": []byte(`{"summary": "` + summary + `"}`),
			"created_at":     now,
			"updated_at":     now,
		}
		if err := dashTestDB.Table("pipeline_runs").Create(record).Error; err != nil {
			t.Fatalf("插入构建记录 %s 失败: %v", id, err)
		}
		t.Cleanup(func() {
			_ = dashTestDB.Exec("DELETE FROM pipeline_runs WHERE id = ?", id).Error
		})
	}
	mkBuild("f3000000-0000-0000-0000-000000000001", "节点 config 缺少必填字段 script")
	mkBuild("f3000000-0000-0000-0000-000000000002", "节点 config 缺少必填字段 script")

	result, err := svc.FailureReasons(context.Background(), 24)
	if err != nil {
		t.Fatalf("FailureReasons 失败: %v", err)
	}
	if result.Total != 5 {
		t.Fatalf("失败总数应为 5，实际 %d", result.Total)
	}
	if len(result.Items) == 0 || result.Items[0].Reason != "镜像拉取超时" || result.Items[0].Count != 3 {
		t.Fatalf("首行应为「镜像拉取超时」×3，实际 %+v", result.Items)
	}
	found := false
	for _, it := range result.Items {
		if it.Reason == "节点 config 缺少必填字段 script" && it.Count == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("构建失败原因未合并计数: %+v", result.Items)
	}
}

func TestHeatmapBuckets(t *testing.T) {
	dashTestDBHandle(t)
	svc := &Service{db: dashTestDB}
	appID, envID := seedHealthApp(t)

	// 按 reportTimeZone（Asia/Shanghai）取最近一个周三的 02:30（UTC 前一天 18:30，验证跨日归日）、
	// 14:30（桶 3）与 21:30（桶 5），与 overview/trends/DORA 翻日口径一致
	loc := dashboardReportLocation()
	nowLocal := time.Now().In(loc)
	todayLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	monday := todayLocal.AddDate(0, 0, -((int(todayLocal.Weekday()) + 6) % 7))
	wednesday := monday.AddDate(0, 0, 2)
	if wednesday.After(todayLocal) {
		wednesday = wednesday.AddDate(0, 0, -7)
	}
	earlyMorning := time.Date(wednesday.Year(), wednesday.Month(), wednesday.Day(), 2, 30, 0, 0, loc)
	afternoon := time.Date(wednesday.Year(), wednesday.Month(), wednesday.Day(), 14, 30, 0, 0, loc)
	evening := time.Date(wednesday.Year(), wednesday.Month(), wednesday.Day(), 21, 30, 0, 0, loc)

	seed := []struct {
		id     string
		at     time.Time
		bucket int
	}{
		{"f4000000-0000-0000-0000-000000000001", afternoon, 3},
		{"f4000000-0000-0000-0000-000000000002", evening, 5},
		{"f4000000-0000-0000-0000-000000000003", earlyMorning, 0},
	}
	for i, row := range seed {
		record := map[string]any{
			"id":             row.id,
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
			"status":         "success",
			"operator":       "tester",
			"created_at":     row.at,
			"updated_at":     row.at,
		}
		if err := dashTestDB.Table("deployment_records").Create(record).Error; err != nil {
			t.Fatalf("插入热力图部署 %d 失败: %v", i, err)
		}
		t.Cleanup(func() {
			_ = dashTestDB.Exec("DELETE FROM deployment_records WHERE id = ?", row.id).Error
		})
	}

	result, err := svc.Heatmap(context.Background(), 14)
	if err != nil {
		t.Fatalf("Heatmap 失败: %v", err)
	}
	if result.Days != 14 || len(result.Cells) == 0 {
		t.Fatalf("热力图应返回 14 天窗口与分桶数据，实际 days=%d cells=%d", result.Days, len(result.Cells))
	}
	dow := int(wednesday.Weekday()) // PostgreSQL DOW：周日=0，按 Asia/Shanghai 归日
	var countFirst, countSecond, countEarly int64
	for _, c := range result.Cells {
		if c.Dow == dow && c.Bucket == seed[0].bucket {
			countFirst += c.Count
		}
		if c.Dow == dow && c.Bucket == seed[1].bucket {
			countSecond += c.Count
		}
		if c.Dow == dow && c.Bucket == seed[2].bucket {
			countEarly += c.Count
		}
	}
	if countFirst < 1 {
		t.Fatalf("周三首条部署应落在桶 %d（dow=%d），cells=%+v", seed[0].bucket, dow, result.Cells)
	}
	if countSecond < 1 {
		t.Fatalf("周三第二条部署应落在桶 %d（dow=%d），cells=%+v", seed[1].bucket, dow, result.Cells)
	}
	if countEarly < 1 {
		t.Fatalf("周三东八区凌晨 02:30 部署应落在周三桶 %d（dow=%d）而非按 UTC 落周二，cells=%+v", seed[2].bucket, dow, result.Cells)
	}
}

// seedHealthApp 创建本文件专用的应用+环境（前缀隔离，结束清理），返回 appID/envID
func seedHealthApp(t *testing.T) (string, string) {
	t.Helper()
	appID := "f5000000-0000-0000-0000-000000000001"
	envID := "f5000000-0000-0000-0000-000000000002"
	app := map[string]any{
		"id":         appID,
		"name":       "health-test-app",
		"git_repo":   "https://example.com/health-test.git",
		"created_by": "tester",
	}
	if err := dashTestDB.Table("applications").Create(app).Error; err != nil {
		t.Fatalf("插入应用失败: %v", err)
	}
	env := map[string]any{
		"id":              envID,
		"name":            "health-test-env",
		"k8s_cluster_url": "http://127.0.0.1:1",
		"k8s_kubeconfig":  "unused",
		"argocd_url":      "http://127.0.0.1:1",
		"argocd_token":    "unused",
		"registry_url":    "unused",
		"is_active":       true,
	}
	if err := dashTestDB.Table("environments").Create(env).Error; err != nil {
		t.Fatalf("插入环境失败: %v", err)
	}
	t.Cleanup(func() {
		_ = dashTestDB.Exec("DELETE FROM applications WHERE id = ?", appID).Error
		_ = dashTestDB.Exec("DELETE FROM environments WHERE id = ?", envID).Error
	})
	return appID, envID
}

// Health 端到端：真实库 + 空 drift（无环境配置 ArgoCD，consistency 为 nil），
// score 仅由 build/deploy 两维合成或为 nil
func TestHealthEndToEnd(t *testing.T) {
	dashTestDBHandle(t)
	envRepo := setupHealthEnvRepo(t)
	svc := NewService(dashTestDB, envRepo)
	result, err := svc.Health(context.Background())
	if err != nil {
		t.Fatalf("Health 失败: %v", err)
	}
	if len(result.Dimensions) != 4 {
		t.Fatalf("应返回 4 个维度，实际 %d", len(result.Dimensions))
	}
	if result.Score != nil && (*result.Score < 0 || *result.Score > 100) {
		t.Fatalf("健康分应落在 0-100，实际 %v", *result.Score)
	}
	weights := map[string]int{}
	for _, d := range result.Dimensions {
		weights[d.Key] = d.Weight
	}
	if weights["build"] != 25 || weights["deploy"] != 25 {
		t.Fatalf("默认权重应为各 25，实际 %+v", weights)
	}
}

func setupHealthEnvRepo(t *testing.T) *repository.EnvironmentRepository {
	t.Helper()
	return repository.NewEnvironmentRepository(dashTestDB)
}
