// Package dashboard 提供仪表盘聚合查询：全局概览、最近活动、环境健康、趋势。
// 聚合查询全部使用 COUNT/GROUP BY 一次取回；K8s / ArgoCD 外部调用带 60s 内存缓存。
package dashboard

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"golang.org/x/sync/singleflight"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

const (
	externalCacheTTL    = 60 * time.Second
	externalCallTimeout = 3 * time.Second
	defaultTrendDays    = 7
	maxTrendDays        = 30
)

// 外部调用（K8s / ArgoCD）缓存为进程级：仪表盘高频刷新不会穿透到集群
var (
	externalMu sync.Mutex
	podCache   = make(map[string]cachedValue[int])
	argoCache  = make(map[string]cachedValue[argoHealth])
	// singleflight 合并 TTL 过期瞬间的并发刷新，防缓存击穿；
	// 失败不传播——与「失败缓存 0」的现有语义一致
	podGroup  singleflight.Group
	argoGroup singleflight.Group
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
	names    []string
}

func NewService(db *gorm.DB, envs *repository.EnvironmentRepository) *Service {
	return &Service{
		db:   db,
		envs: envs,
	}
}

type OverviewResult struct {
	TotalApplications     int64 `json:"total_applications"`
	TotalDeploymentsToday int64 `json:"total_deployments_today"`
	DeploymentsYesterday  int64 `json:"deployments_yesterday"`
	// 成功率无样本（无终态记录）时为 null，前端显示「—」而非误导性 0%
	DeploymentSuccessRate *float64 `json:"deployment_success_rate"`
	TotalBuildsToday      int64    `json:"total_builds_today"`
	BuildsYesterday       int64    `json:"builds_yesterday"`
	BuildSuccessRate      *float64 `json:"build_success_rate"`
	AvgDeploymentDuration *int     `json:"avg_deployment_duration"`
	AvgBuildDuration      *int     `json:"avg_build_duration"`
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
	// ErrorSummary 失败简报：部署取 description、构建取 failure_detail.summary，
	// 仅终态失败/中止时非空，供仪表盘活动流失败项展开展示
	ErrorSummary *string `json:"error_summary,omitempty"`
	// PipelineName 来源流水线运行短号（DAG 触发的部署为 #xxxxxxxx，人工/普通构建为空）；
	// 管道无名称字段（pipeline 按应用一一对应），以运行短号标识来源
	PipelineName *string `json:"pipeline_name,omitempty"`
}

type EnvironmentHealth struct {
	Environment           string  `json:"environment"`
	IsActive              bool    `json:"is_active"`
	ClusterStatus         string  `json:"cluster_status"`
	TotalPods          int      `json:"total_pods"`
	DeploymentsLast24h int64    `json:"deployments_last_24h"`
	// 24h 无部署时为 null，前端显示「—」
	DeploymentSuccessRate *float64 `json:"deployment_success_rate"`
	DegradedApps          int     `json:"degraded_apps"`
	// DegradedAppNames Degraded 应用的平台名（ArgoCD 应用名剥去 -{env} 后缀映射）
	DegradedAppNames []string `json:"degraded_app_names,omitempty"`
}

type TrendPoint struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

type TrendsResult struct {
	Deployments []TrendPoint `json:"deployments"`
	Builds      []TrendPoint `json:"builds"`
}

// overviewTableStats 单表聚合结果：一次扫描取回原本 4-5 条独立查询的全部指标。
// 语义与拆分版一致——today/yesterday 按 created_at 窗口、status 计数无时间界（成功率口径）、
// avg 按 30 天窗口且排除 NULL 时长
type overviewTableStats struct {
	Today     int64    `json:"today"`
	Yesterday int64    `json:"yesterday"`
	Success   int64    `json:"success"`
	Failed    int64    `json:"failed"`
	Rollback  int64    `json:"rollback"`
	Aborted   int64    `json:"aborted"`
	Avg       *float64 `json:"avg"`
}

// 扫描 overviewTableStats 的公共 SELECT 段：? 依次为 startOfDay、startOfYesterday、startOfDay、thirtyDaysAgo
const overviewStatsSelect = `SELECT
	COUNT(*) FILTER (WHERE created_at >= ?) AS today,
	COUNT(*) FILTER (WHERE created_at >= ? AND created_at < ?) AS yesterday,
	COUNT(*) FILTER (WHERE status = 'success') AS success,
	COUNT(*) FILTER (WHERE status = 'failed') AS failed,
	COUNT(*) FILTER (WHERE status = 'rollback') AS rollback,
	COUNT(*) FILTER (WHERE status = 'aborted') AS aborted,
	AVG(duration_seconds) FILTER (WHERE duration_seconds IS NOT NULL AND created_at >= ?) AS avg
FROM %s`

func (s *Service) Overview(ctx context.Context) (*OverviewResult, error) {
	result := &OverviewResult{}
	startOfDay := time.Now().Truncate(24 * time.Hour)
	startOfYesterday := startOfDay.Add(-24 * time.Hour)
	thirtyDaysAgo := time.Now().Add(-30 * 24 * time.Hour)

	var deployStats, buildStats overviewTableStats
	// 每表一条聚合 SQL：单请求连接占用峰值 3（原 9 路并行会打满 25 连接池），
	// 整体耗时 ≈ 最慢一路；GORM 连接池并发安全，错误汇总到首个失败项
	tasks := []struct {
		name string
		run  func() error
	}{
		{"total_applications", func() error {
			return s.db.WithContext(ctx).Model(&model.Application{}).Count(&result.TotalApplications).Error
		}},
		{"deployment_stats", func() error {
			return s.db.WithContext(ctx).Raw(
				fmt.Sprintf(overviewStatsSelect, "deployment_records"),
				startOfDay, startOfYesterday, startOfDay, thirtyDaysAgo,
			).Scan(&deployStats).Error
		}},
		{"build_stats", func() error {
			return s.db.WithContext(ctx).Raw(
				fmt.Sprintf(overviewStatsSelect, "pipeline_runs"),
				startOfDay, startOfYesterday, startOfDay, thirtyDaysAgo,
			).Scan(&buildStats).Error
		}},
	}
	var wg sync.WaitGroup
	errMu := sync.Mutex{}
	var firstErr error
	for _, task := range tasks {
		wg.Add(1)
		go func(name string, run func() error) {
			defer wg.Done()
			if err := run(); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", name, err)
				}
				errMu.Unlock()
			}
		}(task.name, task.run)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	result.TotalDeploymentsToday = deployStats.Today
	result.DeploymentsYesterday = deployStats.Yesterday
	result.TotalBuildsToday = buildStats.Today
	result.BuildsYesterday = buildStats.Yesterday

	// 成功率 = success / (success + failed + rollback + aborted)，口径与拆分版一致
	result.DeploymentSuccessRate = successRateCounts(deployStats.Success, deployStats.Failed, deployStats.Rollback, deployStats.Aborted)
	result.BuildSuccessRate = successRateCounts(buildStats.Success, buildStats.Failed, buildStats.Rollback, buildStats.Aborted)
	result.AvgDeploymentDuration = avgDurationSeconds(deployStats.Avg)
	result.AvgBuildDuration = avgDurationSeconds(buildStats.Avg)
	return result, nil
}

// successRateCounts 成功率 = success / (success + failed + rollback + aborted)；
// 无样本返回 nil（前端显示「—」），避免空窗口显示误导性 0%
func successRateCounts(success, failed, rollback, aborted int64) *float64 {
	denominator := success + failed + rollback + aborted
	if denominator == 0 {
		return nil
	}
	rate := round1(float64(success) / float64(denominator) * 100)
	return &rate
}

// avgDurationSeconds AVG 秒数四舍五入为整数；NULL（窗口内无时长数据）返回 nil
func avgDurationSeconds(avg *float64) *int {
	if avg == nil {
		return nil
	}
	v := int(*avg + 0.5)
	return &v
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
	       d.image_tag, d.status, d.operator, d.duration_seconds, NULL::int AS build_number, d.created_at,
	       CASE WHEN d.status IN ('failed','aborted') THEN NULLIF(TRIM(d.description), '') END AS error_summary,
	       CASE WHEN d.idempotency_key LIKE 'dag:%' THEN '#' || substr(split_part(d.idempotency_key, ':', 2), 1, 8) END AS pipeline_name
	FROM deployment_records d
	JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL
	LEFT JOIN environments e ON e.id = d.environment_id
	ORDER BY d.created_at DESC
	LIMIT 20
) dep
UNION ALL
SELECT * FROM (
	SELECT r.id, 'build', a.name, NULL::varchar, NULL::varchar, r.status, r.triggered_by,
	       r.duration_seconds, r.jenkins_build_id, r.created_at,
	       CASE WHEN r.status = 'failed' THEN r.failure_detail->>'summary' END AS error_summary,
	       NULL::varchar AS pipeline_name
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

	// 外部调用并行装配：环境不可达时单侧调用最长等满超时，串行时延迟随环境数叠加；
	// 并发上限 4 与快照同步/运行时读取侧一致；healths 按 index 回填，输出顺序与串行版一致。
	// 循环体的外部调用自带 3s 超时；ctx 取消时不再排队新任务并尽快返回空结果
	result := make([]EnvironmentHealth, len(envs))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for i := range envs {
		wg.Add(1)
		go func(i int, env model.Environment) {
			defer wg.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				return
			}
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
					rate := round1(float64(st.Success) / float64(st.Total) * 100)
					health.DeploymentSuccessRate = &rate
				}
			}
			health.TotalPods = s.podCount(ctx, &env)
			health.DegradedApps, health.DegradedAppNames = s.degradedApps(ctx, &env)
			result[i] = health
		}(i, envs[i])
	}
	wg.Wait()
	return result, nil
}

func (s *Service) podCount(ctx context.Context, env *model.Environment) int {
	// 缓存查询+外部调用+缓存写回经 singleflight 合并：TTL 过期瞬间同环境的
	// 并发请求只回源一次（失败也写缓存 0，现状语义保留）
	v, _, _ := podGroup.Do("pod|"+env.ID, func() (any, error) {
		cacheKey := env.ID
		externalMu.Lock()
		if cached, ok := podCache[cacheKey]; ok && time.Now().Before(cached.expires) {
			externalMu.Unlock()
			return cached.value, nil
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
		return count, nil
	})
	if count, ok := v.(int); ok {
		return count
	}
	return 0
}

func (s *Service) degradedApps(ctx context.Context, env *model.Environment) (int, []string) {
	v, _, _ := argoGroup.Do("argo|"+env.ID, func() (any, error) {
		cacheKey := env.ID
		externalMu.Lock()
		if cached, ok := argoCache[cacheKey]; ok && time.Now().Before(cached.expires) {
			externalMu.Unlock()
			return cached.value, nil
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
					// ArgoCD 应用名约定为 {appName}-{envName}（deployment_service.ArgoCDApplicationName），
					// 剥后缀映射回平台应用名；后缀不匹配的（手工/接管应用）保留原名
					health.names = append(health.names, strings.TrimSuffix(app.Name, "-"+env.Name))
				}
			}
		}
		externalMu.Lock()
		argoCache[cacheKey] = cachedValue[argoHealth]{value: health, expires: time.Now().Add(externalCacheTTL)}
		externalMu.Unlock()
		return health, nil
	})
	if health, ok := v.(argoHealth); ok {
		return health.degraded, health.names
	}
	return 0, nil
}

func (s *Service) Trends(ctx context.Context, days int) (*TrendsResult, error) {
	// days 由 handler 校验为正整数后传入，这里只做上限收敛（1-30 天）
	if days <= 0 {
		days = 7
	}
	if days > 30 {
		days = 30
	}
	start := time.Now().AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)
	deployments, err := s.trendCounts(ctx, "deployment_records", start, days)
	if err != nil {
		return nil, err
	}
	builds, err := s.trendCounts(ctx, "pipeline_runs", start, days)
	if err != nil {
		return nil, err
	}
	return &TrendsResult{Deployments: deployments, Builds: builds}, nil
}

func (s *Service) trendCounts(ctx context.Context, table string, start time.Time, days int) ([]TrendPoint, error) {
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
	points := make([]TrendPoint, 0, days)
	for i := 0; i < days; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		points = append(points, TrendPoint{Date: day, Count: byDay[day]})
	}
	return points, nil
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
