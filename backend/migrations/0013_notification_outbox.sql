-- 0013: 通知发件箱（审批类通知可靠投递：先落库，后台派发器带重试发送）

CREATE TABLE IF NOT EXISTS notification_outbox (
    id              UUID PRIMARY KEY,
    topic           VARCHAR(50)  NOT NULL,
    deployment_id   UUID         NOT NULL,
    payload         JSONB,
    status          VARCHAR(20)  NOT NULL DEFAULT 'pending',
    attempts        INTEGER      NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    sent_at         TIMESTAMPTZ,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    deleted_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_notification_outbox_status ON notification_outbox (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_notification_outbox_topic ON notification_outbox (topic);
