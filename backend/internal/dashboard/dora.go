// dora.go DORA 四指标聚合（R28）：部署频率、变更前置时长（lead time）、
// 平均恢复时长（MTTR）、变更失败率。全部 SQL 聚合（COUNT/PERCENTILE_CONT/GROUP BY），
// 禁止应用层循环查询。复用 dashboard 包的 gorm 原生聚合模式。
package dashboard

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// doraLeadTimeWindowDays lead time 近似窗口：部署与其同应用在该窗口内最近一次
// 成功构建视为同一次变更（应用与镜像制品的精确关联未建立，见 Methodology）
const doraLeadTimeWindowDays = 3

const doraMethodology = "部署频率 = success 部署数 / 统计天数；" +
	"部署频率与逐日趋势含接管落地：接管任务内 ArgoCD 首次同步成功的 item 按（任务、应用、命名空间）" +
	"去重计入（排除回滚、未到 ArgoCD 阶段与 MR 模式任务——MR 首次 sync 在合并后，平台无感知；" +
	"批量接管落地可能造成单日频率尖峰）；" +
	"变更前置时长（lead time）为近似口径：取同应用在部署 started_at 前 " +
	fmtBeforeWindow + " 小时窗口内最近一次 success 构建的 finished_at 与部署 started_at 之差的中位数" +
	"（应用与镜像制品关联未建立，暂以「应用 + 时间窗口」近似，制品关联建立后会改为精确口径）；" +
	"MTTR = 同应用同环境 failed 部署到其下一次 success 部署的时长中位数；" +
	"变更失败率 = failed / (success + failed)；" +
	"所有指标自动排除外部 Git 直改溯源（trigger_source=external_git）与停机休眠扩缩容（change_type=scale）记录；" +
	"lead time / MTTR / 变更失败率不含接管（接管无构建流水线与平台部署记录）。"

const fmtBeforeWindow = "72"

// reportTimeZone 逐日趋势的翻日时区：DSN 固定 TimeZone=UTC，直接 TO_CHAR 按 UTC
// 截断——东八区的部署在早上 8 点前全被算进前一天。看板受众固定国内时区
const reportTimeZone = "Asia/Shanghai"

type DORAResult struct {
	Days                int            `json:"days"`
	DeploymentFrequency float64        `json:"deployment_frequency"` // success 次数 / 天
	LeadTimeSeconds     *float64       `json:"lead_time_seconds"`    // 中位数；无样本为 null
	MTTRSeconds         *float64       `json:"mttr_seconds"`         // 中位数；无样本为 null
	ChangeFailureRate   float64        `json:"change_failure_rate"`  // 0~1
	Methodology         string         `json:"methodology"`          // 口径说明（含 lead time 近似声明）
	Daily               []DORADayPoint `json:"daily"`                // 逐日趋势（前端迷你图）
}

type DORADayPoint struct {
	Date        string `json:"date"`
	Deployments int64  `json:"deployments"` // 当日 success 部署数
	Failures    int64  `json:"failures"`    // 当日 failed 部署数
}

// DORA 统计指定天数窗口内的四个指标；days 会被收敛到 [1, 90]。
// 结果按天数走实例级短缓存 + singleflight，并发刷新只回源一次聚合 SQL
func (s *Service) DORA(ctx context.Context, days int) (*DORAResult, error) {
	if days <= 0 {
		days = 30
	}
	if days > 90 {
		days = 90
	}
	if cached := s.cachedDORA(days); cached != nil {
		return cached, nil
	}
	v, err, _ := s.doraGroup.Do(strconv.Itoa(days), func() (any, error) {
		if cached := s.cachedDORA(days); cached != nil {
			return cached, nil
		}
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		res, err := s.dora(callCtx, days)
		if err != nil {
			return nil, err
		}
		s.doraMu.Lock()
		if s.doraCache == nil {
			s.doraCache = make(map[int]cachedValue[*DORAResult])
		}
		s.doraCache[days] = cachedValue[*DORAResult]{value: res, expires: time.Now().Add(aggregateCacheTTL)}
		s.doraMu.Unlock()
		return res, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*DORAResult), nil
}

func (s *Service) cachedDORA(days int) *DORAResult {
	s.doraMu.Lock()
	defer s.doraMu.Unlock()
	if cached, ok := s.doraCache[days]; ok && time.Now().Before(cached.expires) {
		return cached.value
	}
	return nil
}

func (s *Service) dora(ctx context.Context, days int) (*DORAResult, error) {
	if days <= 0 {
		days = 30
	}
	if days > 90 {
		days = 90
	}
	now := time.Now()
	start := now.AddDate(0, 0, -days)
	result := &DORAResult{Days: days, Methodology: doraMethodology, Daily: []DORADayPoint{}}

	// 1) 部署频率 + 变更失败率：单次条件聚合
	var totals struct {
		Success int64 `json:"success"`
		Failed  int64 `json:"failed"`
	}
	if err := s.db.WithContext(ctx).
		Table("deployment_records").
		Select(`COUNT(*) FILTER (WHERE status = 'success') AS success,
			COUNT(*) FILTER (WHERE status = 'failed') AS failed`).
		Where("created_at >= ? AND created_at < ? AND COALESCE(trigger_source, '') <> 'external_git' AND COALESCE(change_type, '') <> 'scale'", start, now).
		Scan(&totals).Error; err != nil {
		return nil, err
	}
	// 1b) 接管落地并入部署频率：接管任务内 ArgoCD 首次 sync 成功的 item
	// 按 (task_id, app_name, namespace) 去重取 MIN(finished_at)；排除 MR 模式任务
	// （首次 sync 在合并后，平台无感知）。仅计入部署频率与逐日趋势，
	// lead time / MTTR / 变更失败率不含接管（无构建流水线与平台部署记录）。
	var takeoverTotals struct {
		Success int64 `json:"success"`
	}
	if err := s.db.WithContext(ctx).Raw(`
SELECT COUNT(*) AS success FROM (
	SELECT MIN(ti.finished_at) AS ts FROM takeover_items ti
	JOIN takeover_tasks tt ON tt.id = ti.task_id
	WHERE ti.status = 'success' AND ti.argocd_app_name <> ''
		AND ti.finished_at IS NOT NULL
		AND ti.finished_at >= ? AND ti.finished_at < ?
		AND (tt.options->>'create_mr') IS DISTINCT FROM 'true'
	GROUP BY ti.task_id, ti.app_name, ti.namespace
) t`, start, now).Scan(&takeoverTotals).Error; err != nil {
		return nil, err
	}
	result.DeploymentFrequency = round2(float64(totals.Success+takeoverTotals.Success) / float64(days))
	if totals.Success+totals.Failed > 0 {
		result.ChangeFailureRate = round2(float64(totals.Failed) / float64(totals.Success+totals.Failed))
	}

	// 2) 逐日趋势（迷你图数据源）：按 UTC 天分组补 0
	var dailyRows []struct {
		Day         string `json:"day"`
		Deployments int64  `json:"deployments"`
		Failures    int64  `json:"failures"`
	}
	if err := s.db.WithContext(ctx).
		Table("deployment_records").
		Select(fmt.Sprintf(`TO_CHAR(created_at AT TIME ZONE '%s', 'YYYY-MM-DD') AS day,
			COUNT(*) FILTER (WHERE status = 'success') AS deployments,
			COUNT(*) FILTER (WHERE status = 'failed') AS failures`, reportTimeZone)).
		Where("created_at >= ? AND created_at < ? AND COALESCE(trigger_source, '') <> 'external_git' AND COALESCE(change_type, '') <> 'scale'", start, now).
		Group("day").
		Scan(&dailyRows).Error; err != nil {
		return nil, err
	}
	byDay := make(map[string]DORADayPoint, len(dailyRows))
	for _, row := range dailyRows {
		byDay[row.Day] = DORADayPoint{Date: row.Day, Deployments: row.Deployments, Failures: row.Failures}
	}
	// 2b) 接管落地并入逐日趋势：与部署频率同口径，按去重后的 MIN(finished_at) 落日聚合
	var takeoverDailyRows []struct {
		Day         string `json:"day"`
		Deployments int64  `json:"deployments"`
	}
	if err := s.db.WithContext(ctx).Raw(fmt.Sprintf(`
SELECT TO_CHAR(g.ts AT TIME ZONE '%s', 'YYYY-MM-DD') AS day, COUNT(*) AS deployments FROM (
	SELECT MIN(ti.finished_at) AS ts FROM takeover_items ti
	JOIN takeover_tasks tt ON tt.id = ti.task_id
	WHERE ti.status = 'success' AND ti.argocd_app_name <> ''
		AND ti.finished_at IS NOT NULL
		AND ti.finished_at >= ? AND ti.finished_at < ?
		AND (tt.options->>'create_mr') IS DISTINCT FROM 'true'
	GROUP BY ti.task_id, ti.app_name, ti.namespace
) g
GROUP BY day`, reportTimeZone), start, now).Scan(&takeoverDailyRows).Error; err != nil {
		return nil, err
	}
	for _, row := range takeoverDailyRows {
		p := byDay[row.Day]
		p.Date = row.Day
		p.Deployments += row.Deployments
		byDay[row.Day] = p
	}
	// 逐日点按翻日时区生成，覆盖窗口内全部自然日（含首尾两个部分日——
	// 原实现从 start+1 天开始补点，丢掉了首日部分数据）
	loc, locErr := time.LoadLocation(reportTimeZone)
	if locErr != nil {
		loc = time.UTC
	}
	for d := start; !d.After(now); d = d.AddDate(0, 0, 1) {
		day := d.In(loc).Format("2006-01-02")
		if n := len(result.Daily); n > 0 && result.Daily[n-1].Date == day {
			continue
		}
		if p, ok := byDay[day]; ok {
			result.Daily = append(result.Daily, p)
			continue
		}
		result.Daily = append(result.Daily, DORADayPoint{Date: day})
	}

	// 3) lead time 中位数（近似口径，见 Methodology）：
	// DISTINCT ON (d.id) 取每个部署窗口内最近一次成功构建，PERCENTILE_CONT 单语句取中位
	var lead struct {
		Median *float64 `json:"median"`
	}
	if err := s.db.WithContext(ctx).Raw(`
SELECT PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY lead_seconds) AS median FROM (
	SELECT DISTINCT ON (d.id)
		EXTRACT(EPOCH FROM (d.started_at - r.finished_at))::double precision AS lead_seconds
	FROM deployment_records d
	JOIN pipelines p ON p.application_id = d.application_id
		AND (p.environment_id = d.environment_id OR p.environment_id IS NULL)
		AND p.deleted_at IS NULL
	JOIN pipeline_runs r ON r.pipeline_id = p.id
		AND r.status = 'success' AND r.finished_at IS NOT NULL
	WHERE d.status = 'success' AND d.started_at IS NOT NULL
		AND COALESCE(d.trigger_source, '') <> 'external_git'
		AND COALESCE(d.change_type, '') <> 'scale'
		AND d.created_at >= ?
		AND r.finished_at <= d.started_at
		AND r.finished_at > d.started_at - ?::interval
	ORDER BY d.id, r.finished_at DESC
) t`, start, fmt.Sprintf("%d days", doraLeadTimeWindowDays)).Scan(&lead).Error; err != nil {
		return nil, err
	}
	result.LeadTimeSeconds = lead.Median

	// 4) MTTR 中位数：failed → 同应用同环境下一次 success（LATERAL 单语句索引定位，
	// 非应用层循环）。按 (application_id, environment_id) 分组：跨环境的下一次
	// success 是另一条交付线的事实，不能算作本环境的恢复
	var mttr struct {
		Median *float64 `json:"median"`
	}
	if err := s.db.WithContext(ctx).Raw(`
SELECT PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY mttr_seconds) AS median FROM (
	SELECT EXTRACT(EPOCH FROM (n.started_at - f.finished_at))::double precision AS mttr_seconds
	FROM deployment_records f
	JOIN LATERAL (
		SELECT s2.started_at FROM deployment_records s2
		WHERE s2.application_id = f.application_id
			AND s2.environment_id = f.environment_id
			AND s2.status = 'success' AND s2.started_at IS NOT NULL
			AND COALESCE(s2.trigger_source, '') <> 'external_git'
			AND COALESCE(s2.change_type, '') <> 'scale'
			AND s2.started_at > f.finished_at
		ORDER BY s2.started_at
		LIMIT 1
	) n ON true
	WHERE f.status = 'failed' AND f.finished_at IS NOT NULL
		AND COALESCE(f.trigger_source, '') <> 'external_git'
		AND COALESCE(f.change_type, '') <> 'scale'
		AND f.created_at >= ?
) t`, start).Scan(&mttr).Error; err != nil {
		return nil, err
	}
	result.MTTRSeconds = mttr.Median

	return result, nil
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
