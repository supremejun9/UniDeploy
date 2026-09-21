// Package dashboard 提供仪表盘聚合查询：全局概览、最近活动、环境健康、趋势。
// 聚合查询全部使用 COUNT/GROUP BY 一次取回；K8s / ArgoCD 外部调用带 60s 内存缓存。
package dashboard

import (
	"context"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

const (
	externalCacheTTL    = 60 * time.Second
	externalCallTimeout = 3 * time.Second
	trendDays           = 7
)

// 外部调用（K8s / ArgoCD）缓存为进程级：仪表盘高频刷新不会穿透到集群
var (
	externalMu sync.Mutex
	podCache   = make(map[string]cachedValue[int])
	argoCache  = make(map[string]cachedValue[argoHealth])
)

type Service struct {
	db   *gorm.DB
	envs *repository.EnvironmentRepository
}

type cachedValue[T any] struct {
	value   T
	expires time.Time
}

type argoHealth struct {
	degraded int
	total    int
}

func NewService(db *gorm.DB, envs *repository.EnvironmentRepository) *Service {
	return &Service{
		db:   db,
		envs: envs,
	}
}

type OverviewResult struct {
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

type ActivityItem struct {
	ID              string    `json:"id"`
	Type            string    `json:"type"`
	ApplicationName string    `json:"application_name"`
	Environment     *string   `json:"environment"`
	ImageTag        *string   `json:"image_tag"`
	Status          string    `json:"status"`
	Operator        string    `json:"operator"`
	DurationSeconds *int      `json:"duration_seconds"`
	BuildNumber     *int      `json:"build_number"`
	CreatedAt       time.Time `json:"created_at"`
	DetailURL       string    `json:"detail_url"`
}

type EnvironmentHealth struct {
	Environment           string  `json:"environment"`
	IsActive              bool    `json:"is_active"`
	ClusterStatus         string  `json:"cluster_status"`
	TotalPods             int     `json:"total_pods"`
	DeploymentsLast24h    int64   `json:"deployments_last_24h"`
	DeploymentSuccessRate float64 `json:"deployment_success_rate"`
	DegradedApps          int     `json:"degraded_apps"`
}

type TrendPoint struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

type TrendsResult struct {
	Deployments []TrendPoint `json:"deployments"`
	Builds      []TrendPoint `json:"builds"`
}

func (s *Service) Overview(ctx context.Context) (*OverviewResult, error) {
	result := &OverviewResult{}
	startOfDay := time.Now().Truncate(24 * time.Hour)
	startOfYesterday := startOfDay.Add(-24 * time.Hour)
	thirtyDaysAgo := time.Now().Add(-30 * 24 * time.Hour)

	if err := s.db.WithContext(ctx).
		Model(&model.Application{}).
		Count(&result.TotalApplications).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("created_at >= ?", startOfDay).
		Count(&result.TotalDeploymentsToday).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).
		Model(&model.DeploymentRecord{}).
		Where("created_at >= ? AND created_at < ?", startOfYesterday, startOfDay).
		Count(&result.DeploymentsYesterday).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).
		Model(&model.PipelineRun{}).
		Where("created_at >= ?", startOfDay).
		Count(&result.TotalBuildsToday).Error; err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).
		Model(&model.PipelineRun{}).
		Where("created_at >= ? AND created_at < ?", startOfYesterday, startOfDay).
		Count(&result.BuildsYesterday).Error; err != nil {
		return nil, err
	}

	// 成功率 = success / (success + failed + rollback)，单条 GROUP BY 查询取回
	deployStatusCounts, err := s.countByStatus(ctx, "deployment_records")
	if err != nil {
		return nil, err
	}
	result.DeploymentSuccessRate = successRate(deployStatusCounts["success"], deployStatusCounts)

	buildStatusCounts, err := s.countByStatus(ctx, "pipeline_runs")
	if err != nil {
		return nil, err
	}
	result.BuildSuccessRate = successRate(buildStatusCounts["success"], buildStatusCounts)

	result.AvgDeploymentDuration, err = s.avgDuration(ctx, "deployment_records", thirtyDaysAgo)
	if err != nil {
		return nil, err
	}
	result.AvgBuildDuration, err = s.avgDuration(ctx, "pipeline_runs", thirtyDaysAgo)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) countByStatus(ctx context.Context, table string) (map[string]int64, error) {
	var rows []struct {
		Status string `json:"status"`
		Count  int64  `json:"count"`
	}
	if err := s.db.WithContext(ctx).
		Table(table).
		Select("status, COUNT(*) AS count").
		Group("status").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(rows))
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	return counts, nil
}

func successRate(success int64, counts map[string]int64) float64 {
	denominator := counts["success"] + counts["failed"] + counts["rollback"] + counts["aborted"]
	if denominator == 0 {
		return 0
	}
	return round1(float64(success) / float64(denominator) * 100)
}

func (s *Service) avgDuration(ctx context.Context, table string, since time.Time) (*int, error) {
	var row struct {
		Avg *float64 `json:"avg"`
	}
	if err := s.db.WithContext(ctx).
		Table(table).
		Select("AVG(duration_seconds) AS avg").
		Where("duration_seconds IS NOT NULL AND created_at >= ?", since).
		Scan(&row).Error; err != nil {
		return nil, err
	}
	if row.Avg == nil {
		return nil, nil
	}
	avg := int(*row.Avg + 0.5)
	return &avg, nil
}

func (s *Service) Activity(ctx context.Context) ([]ActivityItem, error) {
	var items []ActivityItem
	// 分支内先按 created_at DESC 取各自前 20 再合并（LIMIT 下推）：
	// 全局前 20 必然落在各分支前 20 的并集内，语义与全量归并排序等价；
	// 配合 idx_deployments_created_at / idx_pipeline_runs_created_at（migrations/0019），
	// 每个分支沿索引倒序扫描 20 行即止，避免大表全量 JOIN + 归并排序
	err := s.db.WithContext(ctx).Raw(`
SELECT * FROM (
	SELECT d.id, 'deployment' AS type, a.name AS application_name, e.name AS environment,
	       d.image_tag, d.status, d.operator, d.duration_seconds, NULL::int AS build_number, d.created_at
	FROM deployment_records d
	JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL
	LEFT JOIN environments e ON e.id = d.environment_id
	ORDER BY d.created_at DESC
	LIMIT 20
) dep
UNION ALL
SELECT * FROM (
	SELECT r.id, 'build', a.name, NULL::varchar, NULL::varchar, r.status, r.triggered_by,
	       r.duration_seconds, r.jenkins_build_id, r.created_at
	FROM pipeline_runs r
	JOIN pipelines p ON p.id = r.pipeline_id AND p.deleted_at IS NULL
	JOIN applications a ON a.id = p.application_id AND a.deleted_at IS NULL
	ORDER BY r.created_at DESC
	LIMIT 20
) builds
ORDER BY created_at DESC
LIMIT 20`).Scan(&items).Error
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Type == "deployment" {
			items[i].DetailURL = "/deployments/history?id=" + items[i].ID
		} else {
			items[i].DetailURL = "/pipelines"
		}
	}
	return items, nil
}

func (s *Service) Environments(ctx context.Context) ([]EnvironmentHealth, error) {
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	type envStat struct {
		EnvironmentID string `json:"environment_id"`
		Total         int64  `json:"total"`
		Success       int64  `json:"success"`
	}
	var stats []envStat
	if err := s.db.WithContext(ctx).
		Table("deployment_records").
		Select("environment_id, COUNT(*) AS total, COUNT(*) FILTER (WHERE status = 'success') AS success").
		Where("created_at >= ?", cutoff).
		Group("environment_id").
		Scan(&stats).Error; err != nil {
		return nil, err
	}
	statByEnv := make(map[string]envStat, len(stats))
	for _, st := range stats {
		statByEnv[st.EnvironmentID] = st
	}

	result := make([]EnvironmentHealth, 0, len(envs))
	for _, env := range envs {
		health := EnvironmentHealth{
			Environment:   env.Name,
			IsActive:      env.IsActive,
			ClusterStatus: env.LastConnectionStatus,
		}
		if health.ClusterStatus == "" {
			health.ClusterStatus = "unknown"
		}
		if st, ok := statByEnv[env.ID]; ok {
			health.DeploymentsLast24h = st.Total
			if st.Total > 0 {
				health.DeploymentSuccessRate = round1(float64(st.Success) / float64(st.Total) * 100)
			}
		}
		// 外部调用带缓存，避免自动刷新打爆集群/ArgoCD
		health.TotalPods = s.podCount(ctx, &env)
		health.DegradedApps = s.degradedApps(ctx, &env)
		result = append(result, health)
	}
	return result, nil
}

func (s *Service) podCount(ctx context.Context, env *model.Environment) int {
	cacheKey := env.ID
	externalMu.Lock()
	if cached, ok := podCache[cacheKey]; ok && time.Now().Before(cached.expires) {
		externalMu.Unlock()
		return cached.value
	}
	externalMu.Unlock()

	count := 0
	callCtx, cancel := context.WithTimeout(ctx, externalCallTimeout)
	defer cancel()
	if n, err := k8s.CountPods(callCtx, []byte(env.K8sKubeconfig)); err == nil && n >= 0 {
		count = n
	}
	externalMu.Lock()
	podCache[cacheKey] = cachedValue[int]{value: count, expires: time.Now().Add(externalCacheTTL)}
	externalMu.Unlock()
	return count
}

func (s *Service) degradedApps(ctx context.Context, env *model.Environment) int {
	cacheKey := env.ID
	externalMu.Lock()
	if cached, ok := argoCache[cacheKey]; ok && time.Now().Before(cached.expires) {
		externalMu.Unlock()
		return cached.value.degraded
	}
	externalMu.Unlock()

	health := argoHealth{}
	callCtx, cancel := context.WithTimeout(ctx, externalCallTimeout)
	defer cancel()
	client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
	if apps, err := client.ListApplications(callCtx); err == nil {
		for _, app := range apps {
			if app.DestinationServer != "" && app.DestinationServer != env.K8sClusterURL {
				continue
			}
			health.total++
			if app.Health == "Degraded" {
				health.degraded++
			}
		}
	}
	externalMu.Lock()
	argoCache[cacheKey] = cachedValue[argoHealth]{value: health, expires: time.Now().Add(externalCacheTTL)}
	externalMu.Unlock()
	return health.degraded
}

func (s *Service) Trends(ctx context.Context) (*TrendsResult, error) {
	start := time.Now().AddDate(0, 0, -(trendDays - 1)).Truncate(24 * time.Hour)
	deployments, err := s.trendCounts(ctx, "deployment_records", start)
	if err != nil {
		return nil, err
	}
	builds, err := s.trendCounts(ctx, "pipeline_runs", start)
	if err != nil {
		return nil, err
	}
	return &TrendsResult{Deployments: deployments, Builds: builds}, nil
}

func (s *Service) trendCounts(ctx context.Context, table string, start time.Time) ([]TrendPoint, error) {
	var rows []struct {
		Day   string `json:"day"`
		Count int64  `json:"count"`
	}
	if err := s.db.WithContext(ctx).
		Table(table).
		Select("TO_CHAR(created_at, 'YYYY-MM-DD') AS day, COUNT(*) AS count").
		Where("created_at >= ?", start).
		Group("day").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	byDay := make(map[string]int64, len(rows))
	for _, row := range rows {
		byDay[row.Day] = row.Count
	}
	points := make([]TrendPoint, 0, trendDays)
	for i := 0; i < trendDays; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		points = append(points, TrendPoint{Date: day, Count: byDay[day]})
	}
	return points, nil
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
