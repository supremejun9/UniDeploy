-- 0022: 数据保留策略（R07）配套清理索引
-- notification_outbox 终态清理按（status + updated_at）扫描；audit_logs 清理
-- 已由 0016 的 idx_audit_logs_created_at 覆盖，无需重复建索引。
-- 普通二级索引不参与 AutoMigrate（GORM 模型无对应 tag），仅 SQL 迁移侧持有

CREATE INDEX IF NOT EXISTS idx_notification_outbox_status_updated_at
    ON notification_outbox (status, updated_at);
