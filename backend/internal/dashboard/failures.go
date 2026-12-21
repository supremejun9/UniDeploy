// failures.go 失败原因聚合（合并方案新增）：近 N 小时构建与部署失败原因
// 归一化合并计数。原始 reason（部署 error_message / 构建 failure_detail.summary）
// 在应用侧做空白折叠与截断后分组，避免同一原因因空白差异被拆成多行；
// 明细行上限 500，超出部分不计入分布（窗口内失败量异常时前端以 top 8 展示）。
package dashboard

import (
	"context"
	"regexp"
	"strings"
	"time"
)

const (
	failureReasonWindowHours = 24
	failureReasonScanLimit   = 500
	failureReasonTopN        = 8
	failureReasonMaxRunes    = 120
)

type FailureReason struct {
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

type FailureReasonsResult struct {
	WindowHours int             `json:"window_hours"`
	Total       int64           `json:"total"`
	Items       []FailureReason `json:"items"`
}

var wsRe = regexp.MustCompile(`\s+`)

// normalizeFailureReason 归一化失败原因：折叠连续空白、去首尾空白、截断超长
// 文本（错误堆栈类描述），使「同一原因」可合并计数
func normalizeFailureReason(raw string) string {
	v := strings.TrimSpace(wsRe.ReplaceAllString(raw, " "))
	runes := []rune(v)
	if len(runes) > failureReasonMaxRunes {
		v = string(runes[:failureReasonMaxRunes]) + "…"
	}
	return v
}

func (s *Service) FailureReasons(ctx context.Context, hours int) (*FailureReasonsResult, error) {
	if hours <= 0 {
		hours = failureReasonWindowHours
	}
	if hours > 24*30 {
		hours = 24 * 30
	}
	cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)

	// 各分支先按 created_at 倒序取扫描上限（LIMIT 下推），与 Activity 同思路
	var reasons []struct {
		Reason *string `json:"reason"`
	}
	err := s.db.WithContext(ctx).Raw(`
SELECT reason FROM (
	SELECT NULLIF(TRIM(d.error_message), '') AS reason
	FROM deployment_records d
	WHERE d.status IN ('failed','aborted') AND d.created_at >= ?
	ORDER BY d.created_at DESC
	LIMIT ?
) dep
UNION ALL
SELECT reason FROM (
	SELECT NULLIF(r.failure_detail->>'summary', '') AS reason
	FROM pipeline_runs r
	WHERE r.status = 'failed' AND r.created_at >= ?
	ORDER BY r.created_at DESC
	LIMIT ?
) builds`, cutoff, failureReasonScanLimit, cutoff, failureReasonScanLimit).
		Scan(&reasons).Error
	if err != nil {
		return nil, err
	}

	counts := make(map[string]int64)
	for _, r := range reasons {
		if r.Reason == nil {
			continue
		}
		reason := normalizeFailureReason(*r.Reason)
		if reason == "" {
			continue
		}
		counts[reason]++
	}
	total := int64(0)
	for _, c := range counts {
		total += c
	}
	items := make([]FailureReason, 0, failureReasonTopN)
	for reason, count := range counts {
		items = append(items, FailureReason{Reason: reason, Count: count})
	}
	// 计数降序、同数按文本稳定排序，保证刷新间顺序不抖动
	for i := 1; i < len(items); i++ {
		for j := i; j > 0; j-- {
			prev, cur := items[j-1], items[j]
			if prev.Count > cur.Count ||
				(prev.Count == cur.Count && prev.Reason <= cur.Reason) {
				break
			}
			items[j-1], items[j] = cur, prev
		}
	}
	if len(items) > failureReasonTopN {
		items = items[:failureReasonTopN]
	}
	return &FailureReasonsResult{WindowHours: hours, Total: total, Items: items}, nil
}
