package service

import (
	"context"
	"fmt"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

const defaultCredentialExpiryAlertDays = 7

// CredentialExpiryScanner 基础设施凭证到期预警定时巡检器（§2 P1-13）：
// 查询未来 7 天内即将到期或已过期的镜像仓凭证、GitLab Token、构建凭证与环境 Kubeconfig，
// 按每日幂等键 cred_expiry:<kind>:<id>:<YYYY-MM-DD> 写入通知发件箱，避免每天重复刷屏告警。
type CredentialExpiryScanner struct {
	db         *gorm.DB
	settingSvc *SettingService
	alertDays  int
	nowFn      func() time.Time
}

func NewCredentialExpiryScanner(db *gorm.DB, settingSvc *SettingService) *CredentialExpiryScanner {
	return &CredentialExpiryScanner{
		db:         db,
		settingSvc: settingSvc,
		alertDays:  defaultCredentialExpiryAlertDays,
		nowFn:      time.Now,
	}
}

// SetNowFn 覆盖当前时间来源（供单测验证跨自然日幂等键）。
func (s *CredentialExpiryScanner) SetNowFn(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

// ScanOnce 执行一轮到期凭证扫描并入队发件箱，返回本轮新入队的预警通知条数。
func (s *CredentialExpiryScanner) ScanOnce(ctx context.Context) (int, error) {
	if s == nil || s.db == nil || s.settingSvc == nil {
		return 0, nil
	}
	res, err := s.settingSvc.ListExpiringCredentials(ctx, s.alertDays)
	if err != nil {
		return 0, err
	}
	if res == nil || len(res.Items) == 0 {
		return 0, nil
	}

	now := s.nowFn()
	dayKey := now.Format("2006-01-02")
	enqueued := 0

	for i := range res.Items {
		item := &res.Items[i]
		if item.ID == "" || item.Category == "" {
			continue
		}
		idemKey := fmt.Sprintf("cred_expiry:%s:%s:%s", item.Category, item.ID, dayKey)

		var count int64
		if err := s.db.WithContext(ctx).
			Model(&model.NotificationOutbox{}).
			Where("topic = ? AND deployment_id = ?", model.OutboxTopicCredentialExpiry, idemKey).
			Count(&count).Error; err != nil {
			return enqueued, err
		}
		if count > 0 {
			continue
		}

		expLoc, locErr := time.LoadLocation("Asia/Shanghai")
		if locErr != nil {
			expLoc = time.FixedZone("UTC+8", 8*3600)
		}
		payload := model.JSONValue{
			"resource_type":   credentialCategoryLabel(item.Category),
			"kind":            item.Category,
			"credential_id":   item.ID,
			"sub_type":        item.SubType,
			"name":            item.Name,
			"expires_at":      item.ExpiresAt.In(expLoc).Format("2006-01-02 15:04") + " (UTC+8)",
			"days_remaining":  item.DaysRemaining,
			"expired":         item.Expired,
			"idempotency_key": idemKey,
		}
		outboxRow := &model.NotificationOutbox{
			Topic:        model.OutboxTopicCredentialExpiry,
			DeploymentID: idemKey,
			Payload:      payload,
		}
		if err := s.db.WithContext(ctx).Create(outboxRow).Error; err != nil {
			return enqueued, err
		}
		enqueued++
	}
	return enqueued, nil
}

func credentialCategoryLabel(category string) string {
	switch category {
	case "registry_credential":
		return "镜像仓库凭证"
	case "gitlab_repo":
		return "GitLab 仓库凭证"
	case "build_credential":
		return "构建凭证"
	case "environment_kubeconfig":
		return "环境 Kubeconfig"
	default:
		return category
	}
}
