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
	// aggregateCacheTTL 概览/DORA 聚合查询的短缓存：仪表盘自动刷新与多用户并发
	// 共享同一次 DB 聚合，避免每次刷新重复扫表
	aggregateCacheTTL = 5 * time.Second
	defaultTrendDays  = 7
	maxTrendDays      = 30
)

type Service struct {
	db   *gorm.DB
	envs *repository.EnvironmentRepository

	// Overview 短缓存 + singleflight（实例级，避免跨测试/跨进程共享旧数据）；
	// 仅缓存成功结果，失败不写缓存以便下次立即重试
	overviewMu    sync.Mutex
	overviewCache *cachedValue[*OverviewResult]
	overviewGroup singleflight.Group

	// DORA 短缓存按天数分桶 + singleflight
	doraMu    sync.Mutex
	doraCache map[int]cachedValue[*DORAResult]
	doraGroup singleflight.Group

	// 外部调用（K8s / ArgoCD）60s 缓存与 singleflight：仪表盘高频刷新不穿透到集群；
	// singleflight 合并 TTL 过期瞬间的并发刷新防缓存击穿，失败不传播
	// （与「失败缓存 0」语义一致）。实例级持有：生产为单 Service 常驻进程，
	// 测试多实例间互不污染
	externalMu sync.Mutex
	podCache   map[string]cachedValue[int]
	argoCache  map[string]cachedValue[argoAppsSnapshot]
	podGroup   singleflight.Group
	argoGroup  singleflight.Group

	// 漂移检测外部调用缓存与 singleflight（见 drift.go）
	driftCache map[string]cachedValue[driftSnapshot]
	driftGroup singleflight.Group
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

// argoAppsSnapshot 单环境 ArgoCD 应用列表的缓存载荷（原始应用列表，
// 归属过滤按每次请求的共享组上下文实时计算）
type argoAppsSnapshot struct {
	apps []argocd.ApplicationSummary
	ok   bool
}

func NewService(db *gorm.DB, envs *repository.EnvironmentRepository) *Service {
	return &Service{
		db:         db,
		envs:       envs,
		podCache:   make(map[string]cachedValue[int]),
		argoCache:  make(map[string]cachedValue[argoAppsSnapshot]),
		driftCache: make(map[string]cachedValue[driftSnapshot]),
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
	// ErrorSummary 失败简报：部署取 error_message、构建取 failure_detail.summary，
	// 仅终态失败/中止时非空，供仪表盘活动流失败项展开展示
	ErrorSummary *string `json:"error_summary,omitempty"`
	// PipelineName 来源流水线运行短号（DAG 触发的部署为 #xxxxxxxx，人工/普通构建为空）；
	// 管道无名称字段（pipeline 按应用一一对应），以运行短号标识来源
	PipelineName *string `json:"pipeline_name,omitempty"`
}

type EnvironmentHealth struct {
	Environment        string `json:"environment"`
	IsActive           bool   `json:"is_active"`
	ClusterStatus      string `json:"cluster_status"`
	TotalPods          int    `json:"total_pods"`
	DeploymentsLast24h int64  `json:"deployments_last_24h"`
	// 24h 无部署时为 null，前端显示「—」
	DeploymentSuccessRate *float64 `json:"deployment_success_rate"`
	DegradedApps          int      `json:"degraded_apps"`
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
	if cached := s.cachedOverview(); cached != nil {
		return cached, nil
	}
	v, err, _ := s.overviewGroup.Do("overview", func() (any, error) {
		if cached := s.cachedOverview(); cached != nil {
			return cached, nil
		}
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		res, err := s.overview(callCtx)
		if err != nil {
			return nil, err
		}
		s.overviewMu.Lock()
		s.overviewCache = &cachedValue[*OverviewResult]{value: res, expires: time.Now().Add(aggregateCacheTTL)}
		s.overviewMu.Unlock()
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*OverviewResult), nil
}

func (s *Service) cachedOverview() *OverviewResult {
	s.overviewMu.Lock()
	defer s.overviewMu.Unlock()
	if s.overviewCache != nil && time.Now().Before(s.overviewCache.expires) {
		return s.overviewCache.value
	}
	return nil
}

func dashboardReportLocation() *time.Location {
	loc, err := time.LoadLocation(reportTimeZone)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func (s *Service) overview(ctx context.Context) (*OverviewResult, error) {
	result := &OverviewResult{}
	loc := dashboardReportLocation()
	nowLocal := time.Now().In(loc)
	startOfDay := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	startOfYesterday := startOfDay.AddDate(0, 0, -1)
	thirtyDaysAgo := nowLocal.Add(-30 * 24 * time.Hour)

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
	return s.ActivityForUser(ctx, "", true)
}

func (s *Service) hasProjectGroupTables(ctx context.Context) bool {
	if s.db == nil {
		return false
	}
	m := s.db.WithContext(ctx).Migrator()
	return m.HasTable(&model.ProjectGroup{}) && m.HasTable(&model.ProjectGroupMember{})
}

// ActivityForUser 返回最近活动：admin 视角全量，非 admin 仅返回用户为有效成员（直属或活跃项目组继承）的应用活动（R01 隔离）
func (s *Service) ActivityForUser(ctx context.Context, userID string, isAdmin bool) ([]ActivityItem, error) {
	var items []ActivityItem
	// 分支内先按 created_at DESC 取各自前 20 再合并（LIMIT 下推）：
	// 全局前 20 必然落在各分支前 20 的并集内，语义与全量归并排序等价；
	// 配合 idx_deployments_created_at / idx_pipeline_runs_created_at（migrations/0019），
	// 每个分支沿索引倒序扫描 20 行即止，避免大表全量 JOIN + 归并排序
	var err error
	if isAdmin || strings.TrimSpace(userID) == "" {
		err = s.db.WithContext(ctx).Raw(`
SELECT * FROM (
	SELECT d.id, 'deployment' AS type, a.name AS application_name, e.name AS environment,
	       d.image_tag, d.status, d.operator, d.duration_seconds, NULL::int AS build_number, d.created_at,
	       CASE WHEN d.status IN ('failed','aborted') THEN NULLIF(TRIM(d.error_message), '') END AS error_summary,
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
	} else if s.hasProjectGroupTables(ctx) {
		err = s.db.WithContext(ctx).Raw(`
SELECT * FROM (
	SELECT d.id, 'deployment' AS type, a.name AS application_name, e.name AS environment,
	       d.image_tag, d.status, d.operator, d.duration_seconds, NULL::int AS build_number, d.created_at,
	       CASE WHEN d.status IN ('failed','aborted') THEN NULLIF(TRIM(d.error_message), '') END AS error_summary,
	       CASE WHEN d.idempotency_key LIKE 'dag:%' THEN '#' || substr(split_part(d.idempotency_key, ':', 2), 1, 8) END AS pipeline_name
	FROM deployment_records d
	JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL
	LEFT JOIN environments e ON e.id = d.environment_id
	WHERE (
		EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL)
		OR (a.project_id IS NOT NULL AND EXISTS (
			SELECT 1 FROM project_group_members pgm
			JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL
			WHERE pgm.project_group_id = a.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL
		))
	)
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
	WHERE (
		EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL)
		OR (a.project_id IS NOT NULL AND EXISTS (
			SELECT 1 FROM project_group_members pgm
			JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL
			WHERE pgm.project_group_id = a.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL
		))
	)
	ORDER BY r.created_at DESC
	LIMIT 20
) builds
ORDER BY created_at DESC
LIMIT 20`, userID, userID, userID, userID).Scan(&items).Error
	} else {
		err = s.db.WithContext(ctx).Raw(`
SELECT * FROM (
	SELECT d.id, 'deployment' AS type, a.name AS application_name, e.name AS environment,
	       d.image_tag, d.status, d.operator, d.duration_seconds, NULL::int AS build_number, d.created_at,
	       CASE WHEN d.status IN ('failed','aborted') THEN NULLIF(TRIM(d.error_message), '') END AS error_summary,
	       CASE WHEN d.idempotency_key LIKE 'dag:%' THEN '#' || substr(split_part(d.idempotency_key, ':', 2), 1, 8) END AS pipeline_name
	FROM deployment_records d
	JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL
	JOIN application_members m ON m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL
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
	JOIN application_members m ON m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL
	ORDER BY r.created_at DESC
	LIMIT 20
) builds
ORDER BY created_at DESC
LIMIT 20`, userID, userID).Scan(&items).Error
	}
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []ActivityItem{}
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

// visibleAppNameSet 加载非 admin 用户可见的应用名与关联 ArgoCD 应用名集合（R01 隔离用，含直属活跃成员与活跃项目组继承）
func (s *Service) visibleAppNameSet(ctx context.Context, userID string) (map[string]struct{}, error) {
	if s.db == nil || strings.TrimSpace(userID) == "" {
		return map[string]struct{}{}, nil
	}
	var apps []struct {
		Name    string
		ArgoApp string
	}
	var err error
	if s.hasProjectGroupTables(ctx) {
		err = s.db.WithContext(ctx).Raw(`
SELECT DISTINCT a.name, COALESCE(b.argocd_application, '') AS argo_app
FROM applications a
LEFT JOIN application_gitops_bindings b ON b.application_id = a.id AND b.deleted_at IS NULL
WHERE a.deleted_at IS NULL
  AND (
	EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL)
	OR (a.project_id IS NOT NULL AND EXISTS (
		SELECT 1 FROM project_group_members pgm
		JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL
		WHERE pgm.project_group_id = a.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL
	))
  )`, userID, userID).Scan(&apps).Error
	} else {
		err = s.db.WithContext(ctx).Raw(`
SELECT DISTINCT a.name, COALESCE(b.argocd_application, '') AS argo_app
FROM applications a
JOIN application_members m ON m.application_id = a.id AND m.deleted_at IS NULL
LEFT JOIN application_gitops_bindings b ON b.application_id = a.id AND b.deleted_at IS NULL
WHERE m.user_id = ? AND a.deleted_at IS NULL`, userID).Scan(&apps).Error
	}
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(apps)*2)
	for _, a := range apps {
		if a.Name != "" {
			allowed[a.Name] = struct{}{}
		}
		if a.ArgoApp != "" {
			allowed[a.ArgoApp] = struct{}{}
		}
	}
	return allowed, nil
}

func (s *Service) Environments(ctx context.Context) ([]EnvironmentHealth, error) {
	return s.EnvironmentsForUser(ctx, "", true)
}

// EnvironmentsForUser 返回环境健康摘要：环境级聚合统计保持全局口径，
// 非 admin 视角按 R01 成员隔离过滤 DegradedAppNames（防止暴露他人私有应用名）。
func (s *Service) EnvironmentsForUser(ctx context.Context, userID string, isAdmin bool) ([]EnvironmentHealth, error) {
	var allowedApps map[string]struct{}
	if !isAdmin && strings.TrimSpace(userID) != "" {
		var err error
		allowedApps, err = s.visibleAppNameSet(ctx, userID)
		if err != nil {
			return nil, err
		}
	}
	envs, err := s.envs.List(ctx, repository.EnvironmentListFilter{})
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	type envStat struct {
		EnvironmentID string `json:"environment_id"`
		Total         int64  `json:"total"`
		Success       int64  `json:"success"`
		Failed        int64  `json:"failed"`
		Rollback      int64  `json:"rollback"`
		Aborted       int64  `json:"aborted"`
	}
	var stats []envStat
	if err := s.db.WithContext(ctx).
		Table("deployment_records").
		Select(`environment_id, COUNT(*) AS total,
			COUNT(*) FILTER (WHERE status = 'success') AS success,
			COUNT(*) FILTER (WHERE status = 'failed') AS failed,
			COUNT(*) FILTER (WHERE status = 'rollback') AS rollback,
			COUNT(*) FILTER (WHERE status = 'aborted') AS aborted`).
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
	groups := buildArgoEnvGroups(envs)
	bindingOwners := s.loadBindingArgoOwners(ctx)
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
				// 成功率口径与 Overview/Health 统一：success / (success+failed+rollback+aborted)，
				// 在途（pending/running/pending_approval）不计入分母
				health.DeploymentSuccessRate = successRateCounts(st.Success, st.Failed, st.Rollback, st.Aborted)
			}
			health.TotalPods = s.podCount(ctx, &env)
			degradedCount, degradedNames := s.degradedApps(ctx, &env, groups[env.ID], bindingOwners)
			if allowedApps != nil {
				filtered := make([]string, 0, len(degradedNames))
				for _, name := range degradedNames {
					if _, ok := allowedApps[name]; ok {
						filtered = append(filtered, name)
					}
				}
				degradedNames = filtered
				degradedCount = len(filtered)
			}
			health.DegradedApps = degradedCount
			health.DegradedAppNames = degradedNames
			result[i] = health
		}(i, envs[i])
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) podCount(ctx context.Context, env *model.Environment) int {
	// 缓存查询+外部调用+缓存写回经 singleflight 合并：TTL 过期瞬间同环境的
	// 并发请求只回源一次（失败也写缓存 0，现状语义保留）
	v, _, _ := s.podGroup.Do("pod|"+env.ID, func() (any, error) {
		cacheKey := env.ID
		s.externalMu.Lock()
		if cached, ok := s.podCache[cacheKey]; ok && time.Now().Before(cached.expires) {
			s.externalMu.Unlock()
			return cached.value, nil
		}
		s.externalMu.Unlock()

		count := 0
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalCallTimeout)
		defer cancel()
		if n, err := k8s.CountPods(callCtx, []byte(env.K8sKubeconfig)); err == nil && n >= 0 {
			count = n
		}
		s.externalMu.Lock()
		s.podCache[cacheKey] = cachedValue[int]{value: count, expires: time.Now().Add(externalCacheTTL)}
		s.externalMu.Unlock()
		return count, nil
	})
	if count, ok := v.(int); ok {
		return count
	}
	return 0
}

func (s *Service) degradedApps(ctx context.Context, env *model.Environment, group *argoEnvGroup, bindingOwners map[string]bindingArgoOwner) (int, []string) {
	if env.IsHost() && strings.TrimSpace(env.ArgoCDURL) == "" {
		return 0, nil
	}
	// 按 normalize(argocd_url) 合并缓存与 singleflight：多环境共享 ArgoCD 时仅拉取单次
	cacheKey := argoInstanceCacheKey(env)
	v, _, _ := s.argoGroup.Do("argo|"+cacheKey, func() (any, error) {
		s.externalMu.Lock()
		if cached, ok := s.argoCache[cacheKey]; ok && time.Now().Before(cached.expires) {
			snap := cached.value
			s.externalMu.Unlock()
			return snap, nil
		}
		s.externalMu.Unlock()

		snap := argoAppsSnapshot{}
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalCallTimeout)
		defer cancel()
		client := argocd.NewClient(env.ArgoCDURL, env.ArgoCDToken)
		if apps, err := client.ListApplications(callCtx); err == nil {
			snap.ok = true
			snap.apps = apps
		}
		s.externalMu.Lock()
		s.argoCache[cacheKey] = cachedValue[argoAppsSnapshot]{value: snap, expires: time.Now().Add(externalCacheTTL)}
		s.externalMu.Unlock()
		return snap, nil
	})
	snap, _ := v.(argoAppsSnapshot)
	if !snap.ok {
		return 0, nil
	}
	health := argoHealth{}
	for i := range snap.apps {
		app := &snap.apps[i]
		if !argoAppManagedByPlatform(app, env, group, bindingOwners) {
			continue
		}
		health.total++
		if app.Health == "Degraded" {
			health.degraded++
			health.names = append(health.names, resolvePlatformAppName(app.Name, env, bindingOwners))
		}
	}
	return health.degraded, health.names
}

func (s *Service) Trends(ctx context.Context, days int) (*TrendsResult, error) {
	// days 由 handler 校验为正整数后传入，这里只做上限收敛（1-30 天）
	if days <= 0 {
		days = 7
	}
	if days > 30 {
		days = 30
	}
	loc := dashboardReportLocation()
	nowLocal := time.Now().In(loc)
	todayLocal := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	start := todayLocal.AddDate(0, 0, -(days - 1))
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
		Select("TO_CHAR(created_at AT TIME ZONE '"+reportTimeZone+"', 'YYYY-MM-DD') AS day, COUNT(*) AS count").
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
