-- 0086_v2_batch2_governance.sql
-- UniDeploy v2.0 Batch 2 治理底座迁移：
-- 1. project_groups & project_group_members: 项目/业务组筛选与按组批量成员继承授权（max(应用直属角色, 项目组继承角色)）
-- 2. applications.project_id: 可空外键 ON DELETE SET NULL（删除项目组绝不级联删除应用）
-- 3. application_gitops_bindings.last_synced_commit_sha: 外部直改 GitLab 变更溯源游标（trigger_source=external_git）

CREATE TABLE IF NOT EXISTS project_groups (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        VARCHAR(120) NOT NULL,
    code        VARCHAR(100) NOT NULL DEFAULT '',
    description VARCHAR(500) NOT NULL DEFAULT '',
    created_by  VARCHAR(255) NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ,
    updated_at  TIMESTAMPTZ,
    deleted_at  TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_groups_name_active
    ON project_groups (name)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_project_groups_deleted_at
    ON project_groups (deleted_at);

CREATE TABLE IF NOT EXISTS project_group_members (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_group_id UUID NOT NULL,
    user_id          UUID NOT NULL,
    role             VARCHAR(20) NOT NULL DEFAULT 'member',
    created_at       TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ,
    deleted_at       TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_group_members_group_user
    ON project_group_members (project_group_id, user_id)
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_project_group_members_user
    ON project_group_members (user_id);

CREATE INDEX IF NOT EXISTS idx_project_group_members_deleted_at
    ON project_group_members (deleted_at);

ALTER TABLE applications
    ADD COLUMN IF NOT EXISTS project_id UUID REFERENCES project_groups(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_applications_project_id
    ON applications (project_id)
    WHERE deleted_at IS NULL AND project_id IS NOT NULL;

ALTER TABLE application_gitops_bindings
    ADD COLUMN IF NOT EXISTS last_synced_commit_sha VARCHAR(64) NOT NULL DEFAULT '';
