-- 0016: 操作审计日志（P0-4）
-- 记录部署/审批/环境/用户/角色/设置六类写操作：谁在何时对什么资源做了什么、来源 IP 与请求 ID。
-- 应用日志中的审计记录不可检索、随日志轮转丢失，合规要求以数据库表为准

CREATE TABLE IF NOT EXISTS audit_logs (
    id             UUID PRIMARY KEY,
    actor_id       UUID,
    actor_username VARCHAR(255) NOT NULL,
    actor_role     VARCHAR(50),
    action         VARCHAR(100) NOT NULL,              -- deployment.create / approval.approve / environment.update ...
    resource_type  VARCHAR(50)  NOT NULL,              -- deployment / approval / environment / user / role / setting / application
    resource_id    VARCHAR(255),
    detail         JSONB,                               -- 请求摘要（敏感字段已打码）
    ip             VARCHAR(64),
    request_id     VARCHAR(64),
    status_code    INT,                                 -- 操作时 HTTP 状态（失败操作同样留痕）
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at ON audit_logs (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_logs_actor ON audit_logs (actor_username, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_logs_resource ON audit_logs (resource_type, resource_id);
