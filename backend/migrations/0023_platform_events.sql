-- 0023: 平台事件总线（R27）
-- 业务写路径在自身事务内写入 platform_events，分发循环参照 notification_outbox
-- 的 SKIP LOCKED 模式领取并投递给订阅者（通知转写 / 出站 Webhook / SSE）；
-- 分发失败按退避重试，超过上限标记 failed。payload 不含任何密钥字段。

CREATE TABLE IF NOT EXISTS platform_events (
    id              UUID PRIMARY KEY,
    topic           VARCHAR(100) NOT NULL,
    aggregate_type  VARCHAR(50)  NOT NULL,
    aggregate_id    UUID         NOT NULL,
    payload         JSONB,
    status          VARCHAR(20)  NOT NULL DEFAULT 'pending',
    attempts        INTEGER      NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    dispatched_at   TIMESTAMPTZ,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_platform_events_status ON platform_events (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_platform_events_topic ON platform_events (topic);
CREATE INDEX IF NOT EXISTS idx_platform_events_aggregate ON platform_events (aggregate_type, aggregate_id);
