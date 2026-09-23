-- 0026: 存量应用自动接管（takeover）
-- gitlab_repos：GitLab 仓库配置（purpose=template 为应用模板仓）；
-- takeover_tasks：接管任务头表（一次批量接管一条）；
-- takeover_items：接管任务明细（一个 Deployment 一条）。

CREATE TABLE IF NOT EXISTS gitlab_repos (
    id          UUID PRIMARY KEY,
    name        VARCHAR(255) NOT NULL,
    -- 部分唯一索引对齐迁移双轨制：仅约束未软删记录
    -- （idx_gitlab_repos_name_active 由 GORM uniqueIndex tag 生成，此处补 SQL 轨）
    url         VARCHAR(500) NOT NULL,
    token       VARCHAR(1000),
    default_branch VARCHAR(100) NOT NULL DEFAULT 'main',
    purpose     VARCHAR(50)  NOT NULL DEFAULT 'template',
    created_by  VARCHAR(255),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at  TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_gitlab_repos_name_active
    ON gitlab_repos (name) WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_gitlab_repos_purpose ON gitlab_repos (purpose) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS takeover_tasks (
    id          UUID PRIMARY KEY,
    env_id      UUID NOT NULL REFERENCES environments(id),
    status      VARCHAR(50) NOT NULL DEFAULT 'pending',
    total       INTEGER NOT NULL DEFAULT 0,
    completed   INTEGER NOT NULL DEFAULT 0,
    failed      INTEGER NOT NULL DEFAULT 0,
    options     JSONB,
    created_by  VARCHAR(255),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS takeover_items (
    id               UUID PRIMARY KEY,
    task_id          UUID NOT NULL REFERENCES takeover_tasks(id),
    app_name         VARCHAR(255) NOT NULL,
    namespace        VARCHAR(255) NOT NULL,
    template         VARCHAR(100),
    confidence       DOUBLE PRECISION,
    status           VARCHAR(50) NOT NULL DEFAULT 'pending',
    render_consistent BOOLEAN,
    severity         VARCHAR(50),
    diff             TEXT,
    error            TEXT,
    argocd_app_name  VARCHAR(255),
    git_commit_sha   VARCHAR(100),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_takeover_items_task ON takeover_items (task_id);
