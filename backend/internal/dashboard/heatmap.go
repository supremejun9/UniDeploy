// heatmap.go 发布时段热力图（合并方案新增）：部署记录按 4 小时 × 星期分桶计数，
// 前端直接渲染；窗口默认 14 天（1-30）。DOW 与 PostgreSQL EXTRACT(DOW) 一致
// （0=周日）。
package dashboard

import (
	"context"
	"time"
)

const defaultHeatmapDays = 14

type HeatCell struct {
	// Dow 0=周日（PostgreSQL DOW 口径，UTC），前端转周一为首列
	Dow int `json:"dow"`
	// Bucket 0..5，对应 00-04 / 04-08 / 08-12 / 12-16 / 16-20 / 20-24（4h 桶，UTC）
	Bucket int   `json:"bucket"`
	Count  int64 `json:"count"`
}

type HeatmapResult struct {
	Days  int        `json:"days"`
	Cells []HeatCell `json:"cells"`
}

func (s *Service) Heatmap(ctx context.Context, days int) (*HeatmapResult, error) {
	if days <= 0 {
		days = defaultHeatmapDays
	}
	if days > maxTrendDays {
		days = maxTrendDays
	}
	start := time.Now().AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)

	var cells []HeatCell
	// EXTRACT(HOUR) 按会话时区计算，DSN 固定 TimeZone=UTC，与趋势图按天分组
	// （TO_CHAR）同口径；EXTRACT 返回 numeric，须 FLOOR 后再转 int（pg 的
	// numeric→int 是四舍五入，14:30 会被进位到下一桶）
	err := s.db.WithContext(ctx).Raw(`
SELECT EXTRACT(DOW FROM created_at)::int AS dow,
       FLOOR(EXTRACT(HOUR FROM created_at) / 4)::int AS bucket,
       COUNT(*) AS count
FROM deployment_records
WHERE created_at >= ?
GROUP BY 1, 2`, start).Scan(&cells).Error
	if err != nil {
		return nil, err
	}
	if cells == nil {
		cells = []HeatCell{}
	}
	return &HeatmapResult{Days: days, Cells: cells}, nil
}
