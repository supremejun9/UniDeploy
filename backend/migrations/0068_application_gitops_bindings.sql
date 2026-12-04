-- 0068: GitOps 绑定按环境隔离（应用×环境多行），根治跨环境毕业「无格子转正、毕业即消失」。
-- applications.gitops 保留为「主绑定」兼容旧读路径；本表为按 environmentId 解析的权威来源。
-- 幂等脚本：建表 IF NOT EXISTS、回填带 NOT EXISTS 守卫、索引 IF NOT EXISTS。

CREATE TABLE IF NOT EXISTS application_gitops_bindings (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id      UUID NOT NULL,
    environment_id      UUID NOT NULL,
    namespace           VARCHAR(255) NOT NULL DEFAULT '',
    repo_url            VARCHAR(500) NOT NULL DEFAULT '',
    revision            VARCHAR(255) NOT NULL DEFAULT '',
    chart_path          VARCHAR(500) NOT NULL DEFAULT '',
    values_path         VARCHAR(500) NOT NULL DEFAULT '',
    argocd_application  VARCHAR(255) NOT NULL DEFAULT '',
    project             VARCHAR(255) NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ,
    updated_at          TIMESTAMPTZ,
    deleted_at          TIMESTAMPTZ
);

-- 从 applications.gitops 回填首行（主绑定）：仅 environment_id 非空的绑定；
-- 存量全局绑定（environment_id 为空）保持在 applications.gitops，由解析器回退兼容。
INSERT INTO application_gitops_bindings
    (application_id, environment_id, namespace, repo_url, revision, chart_path,
     values_path, argocd_application, project, created_at, updated_at)
SELECT a.id,
       (a.gitops->>'environment_id')::uuid,
       COALESCE(a.gitops->>'namespace', ''),
       COALESCE(a.gitops->>'repo_url', ''),
       COALESCE(a.gitops->>'revision', ''),
       COALESCE(a.gitops->>'chart_path', ''),
       COALESCE(a.gitops->>'values_path', ''),
       COALESCE(a.gitops->>'argocd_application', ''),
       COALESCE(a.gitops->>'project', ''),
       a.created_at,
       a.updated_at
FROM applications a
WHERE a.gitops IS NOT NULL
  AND a.deleted_at IS NULL
  AND COALESCE(a.gitops->>'environment_id', '') <> ''
  -- 历史脏数据兜底：environment_id 非 UUID 时跳过而非中断整个迁移。
  -- PG15 无 pg_input_is_valid，正则兼容带/不带连字符与花括号的合法写法，其余脏值跳过。
  AND (a.gitops->>'environment_id') ~* '^\{?[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}\}?$'
  AND NOT EXISTS (
      SELECT 1 FROM application_gitops_bindings b
      WHERE b.application_id = a.id
        AND b.environment_id = (a.gitops->>'environment_id')::uuid
        AND b.deleted_at IS NULL
  );

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_app_env
    ON application_gitops_bindings (application_id, environment_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_application_gitops_bindings_deleted_at
    ON application_gitops_bindings (deleted_at);
CREATE INDEX IF NOT EXISTS idx_application_gitops_bindings_env
    ON application_gitops_bindings (environment_id) WHERE deleted_at IS NULL;
