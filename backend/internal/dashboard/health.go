// health.go 交付健康度聚合（合并方案新增）：四维加权合成 0-100 健康分，
// 维度——构建稳定性 / 部署成功率 / 审批时效（4h SLA）/ GitOps 一致性（drift）。
// 权重读 system_settings key=platform 的健康分权重字段（全 0 归一化各 25）；
// 无样本的维度不计入合成（按剩余维度权重归一），全部无样本时 score 为 null。
package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
)

const (
	healthWindowDays    = 30
	approvalSLADuration = 4 * time.Hour
	// minHealthSample 单维度参与合成的最少样本数：窗口内样本过少时比率随机性
	// 极大（如上一窗口仅 1 次成功部署即得 100%），不计入健康分合成
	minHealthSample = 5
)

type HealthDimension struct {
	Key    string   `json:"key"`
	Label  string   `json:"label"`
	Value  *float64 `json:"value"`
	Weight int      `json:"weight"`
	// Sample 参与该维度比率的样本数；< minHealthSample 时该维度不合成（前端可据此展示）
	Sample int `json:"sample"`
	// Detail 口径说明（如 "4h SLA"、"1/3 漂移"），前端展示用
	Detail string `json:"detail,omitempty"`
}

type HealthResult struct {
	Score *float64 `json:"score"`
	// PrevScore 上一个 30 天窗口的健康分（无样本为 null），前端展示「较上一周期」
	PrevScore  *float64          `json:"prev_score"`
	Grade      string            `json:"grade"`
	WindowDays int               `json:"window_days"`
	Dimensions []HealthDimension `json:"dimensions"`
}

// loadHealthWeights 从 system_settings 读取健康分权重（库中无记录或字段缺省时
// 归一化为默认各 25）。读取失败回退默认值——健康分是展示性指标，不应因配置
// 读取故障而不可用
func (s *Service) loadHealthWeights(ctx context.Context) model.PlatformSettings {
	settings := model.PlatformSettings{}
	var row model.SystemSetting
	err := s.db.WithContext(ctx).
		Where("key = ?", model.SettingKeyPlatform).
		First(&row).Error
	if err == nil {
		if err := row.Decode(&settings); err == nil {
			settings.NormalizeHealthWeights()
			return settings
		}
	} else if err != gorm.ErrRecordNotFound {
		// 非「无记录」的查询故障同样回退默认，仅放弃个性化权重
	}
	settings = model.PlatformSettings{}
	settings.NormalizeHealthWeights()
	return settings
}

// rateStats 单表窗口内状态计数（成功率口径与 Overview 一致）
type rateStats struct {
	Success  int64 `json:"success"`
	Failed   int64 `json:"failed"`
	Rollback int64 `json:"rollback"`
	Aborted  int64 `json:"aborted"`
}

func (s *Service) rateStatsOf(ctx context.Context, table string, start, end time.Time) (rateStats, error) {
	var st rateStats
	err := s.db.WithContext(ctx).Raw(fmt.Sprintf(`
SELECT
	COUNT(*) FILTER (WHERE status = 'success')  AS success,
	COUNT(*) FILTER (WHERE status = 'failed')   AS failed,
	COUNT(*) FILTER (WHERE status = 'rollback') AS rollback,
	COUNT(*) FILTER (WHERE status = 'aborted')  AS aborted
FROM %s
WHERE created_at >= ? AND created_at < ?`, table), start, end).Scan(&st).Error
	return st, err
}

func (st rateStats) rate() (*float64, int) {
	denominator := st.Success + st.Failed + st.Rollback + st.Aborted
	if denominator == 0 {
		return nil, 0
	}
	v := round1(float64(st.Success) / float64(denominator) * 100)
	return &v, int(denominator)
}

// approvalSLA 窗口内已裁决审批单的 4h SLA 达成率：分母为 approved/rejected/expired
// （expired = 超期未裁决，计入分母且必不达标）；分子为 approved/rejected 中
// 裁决时长 ≤ 4h 的单数
func (s *Service) approvalSLA(ctx context.Context, start, end time.Time) (*float64, int64, error) {
	var row struct {
		Decided int64 `json:"decided"`
		Within  int64 `json:"within"`
	}
	err := s.db.WithContext(ctx).Raw(`
SELECT
	COUNT(*) FILTER (WHERE status IN ('approved','rejected','expired')) AS decided,
	COUNT(*) FILTER (WHERE status IN ('approved','rejected')
		AND updated_at - created_at <= ?) AS within
FROM deployment_approvals
WHERE deleted_at IS NULL AND created_at >= ? AND created_at < ?`,
		approvalSLADuration, start, end).Scan(&row).Error
	if err != nil {
		return nil, 0, err
	}
	if row.Decided == 0 {
		return nil, 0, nil
	}
	v := round1(float64(row.Within) / float64(row.Decided) * 100)
	return &v, row.Decided, nil
}

// gitopsConsistencyValue 一致性 = 100 × (1 - 漂移占比)
func gitopsConsistencyValue(total, drifted int) float64 {
	return round1((1 - float64(drifted)/float64(total)) * 100)
}

// gitopsConsistency GitOps 一致性：100% ×（1 - 漂移应用数/总应用数），
// 数据源为 drift 检测（60s 缓存）；无应用时为 null；任一环境 ArgoCD 列表
// 拉取失败时检测不完整，返回 nil 并以 unavailable 标注原因。
// 返回值（比率, 口径详情, 样本数=可比对应用总数, error）
func (s *Service) gitopsConsistency(ctx context.Context) (*float64, string, int, error) {
	summary, err := s.GetDriftSummary(ctx)
	if err != nil {
		return nil, "", 0, err
	}
	if len(summary.UnavailableEnvs) > 0 {
		return nil, fmt.Sprintf("检测不可用（%s ArgoCD 列表失败）", strings.Join(summary.UnavailableEnvs, "、")), 0, nil
	}
	if summary.TotalApps == 0 {
		return nil, "", 0, nil
	}
	// 一致性 = 100 × (1 - 漂移占比)；此前误写为 (1-漂移数)/总数×100，
	// 漂移数≥1 即得负分，被 total_apps 恒 0 掩盖
	v := gitopsConsistencyValue(summary.TotalApps, summary.DriftApps)
	detail := fmt.Sprintf("%d/%d 漂移", summary.DriftApps, summary.TotalApps)
	return &v, detail, summary.TotalApps, nil
}

func (s *Service) Health(ctx context.Context) (*HealthResult, error) {
	weights := s.loadHealthWeights(ctx)
	now := time.Now()
	start := now.AddDate(0, 0, -healthWindowDays)
	prevStart := start.AddDate(0, 0, -healthWindowDays)

	dims, err := s.healthDimensions(ctx, weights, start, now)
	if err != nil {
		return nil, err
	}
	prevDims, err := s.healthDimensions(ctx, weights, prevStart, start)
	if err != nil {
		return nil, err
	}

	score := healthScore(dims)
	result := &HealthResult{
		Score:      score,
		Grade:      healthGrade(score),
		WindowDays: healthWindowDays,
		Dimensions: dims,
	}
	result.PrevScore = healthScore(prevDims)
	return result, nil
}

// healthDimensions 四维指标装配：drift 维度只在窗口参数为本窗口时计算
// （drift 是当前快照，历史窗口无意义），上一窗口该维度恒为无样本
func (s *Service) healthDimensions(ctx context.Context, weights model.PlatformSettings, start, end time.Time) ([]HealthDimension, error) {
	buildStats, err := s.rateStatsOf(ctx, "pipeline_runs", start, end)
	if err != nil {
		return nil, fmt.Errorf("build stats: %w", err)
	}
	deployStats, err := s.rateStatsOf(ctx, "deployment_records", start, end)
	if err != nil {
		return nil, fmt.Errorf("deploy stats: %w", err)
	}
	buildRate, buildSample := buildStats.rate()
	deployRate, deploySample := deployStats.rate()

	dims := []HealthDimension{
		{Key: "build", Label: "构建稳定性", Value: buildRate, Weight: weights.HealthWeightBuild, Sample: buildSample},
		{Key: "deploy", Label: "部署成功率", Value: deployRate, Weight: weights.HealthWeightDeploy, Sample: deploySample},
	}
	// 审批时效按窗口历史可算（created_at/updated_at 均落库），本窗口与上一窗口
	// 都参与合成——漏算上一窗口会让 PrevScore 只剩 build/deploy 两维（权重归一
	// 后口径漂移），「较上一周期」失去可比性。drift/GitOps 一致性是当前快照，
	// 仅本窗口（start 为窗口起点、end 为 now）计算
	sla, decided, err := s.approvalSLA(ctx, start, end)
	if err != nil {
		return nil, fmt.Errorf("approval sla: %w", err)
	}
	dims = append(dims, HealthDimension{
		Key: "approval", Label: "审批时效", Value: sla,
		Weight: weights.HealthWeightApproval, Sample: int(decided),
		Detail: fmt.Sprintf("4h SLA · %d 单", decided),
	})
	if end.Sub(start) <= healthWindowDays*24*time.Hour && time.Now().Sub(end) < time.Minute {
		consistency, detail, sample, err := s.gitopsConsistency(ctx)
		if err != nil {
			return nil, fmt.Errorf("gitops consistency: %w", err)
		}
		dims = append(dims, HealthDimension{
			Key: "gitops", Label: "GitOps 一致性", Value: consistency,
			Weight: weights.HealthWeightGitops, Sample: sample, Detail: detail,
		})
	}
	return dims, nil
}

func healthScore(dims []HealthDimension) *float64 {
	weightedSum, weightSum := 0.0, 0
	for _, d := range dims {
		if d.Value == nil || d.Sample < minHealthSample {
			continue
		}
		weightedSum += *d.Value * float64(d.Weight)
		weightSum += d.Weight
	}
	if weightSum == 0 {
		return nil
	}
	v := round1(weightedSum / float64(weightSum))
	return &v
}

func healthGrade(score *float64) string {
	if score == nil {
		return ""
	}
	switch {
	case *score >= 90:
		return "优秀"
	case *score >= 75:
		return "良好"
	case *score >= 60:
		return "中等"
	default:
		return "需关注"
	}
}
