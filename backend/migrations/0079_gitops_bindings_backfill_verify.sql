-- 0079: application_gitops_bindings 回填校验（scopeAppToTargetEnv 退场配套）。
--
-- 背景：部署链的 GitOps 绑定解析已从「scopeAppToTargetEnv 就地变异 app.GitOps」
-- 改为「按目标环境显式解析绑定（gitopsBindingForEnv）后作为独立参数传递」。
-- 解析器仍保留 applications.gitops 主绑定回退（环境命中或存量全局绑定），因此：
--   1. 本迁移幂等复跑 0068 的守卫式回填，确保任意时点落库的主绑定（含 0068 之后
--      经旧路径写入的行）都已在绑定表有对应行——回填校验先于代码收口；
--   2. applications.gitops 列「灰度删列窗口」：本版本不下线该列。列仍是
--      创建应用时的主绑定落点与无绑定行时的回退读源；待后续版本确认
--      gitopsBindingForEnv 回退分支清零、所有读写点收口到绑定表后，再由
--      专门迁移删除该列（届时须先全量核验绑定表覆盖度并备份）。
-- 全程幂等：回填带 NOT EXISTS 守卫，可安全重放。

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
  -- 历史脏数据兜底：environment_id 非 UUID 时跳过而非中断整个迁移
  -- （PG15 无 pg_input_is_valid，正则兼容带/不带连字符与花括号的合法写法）
  AND (a.gitops->>'environment_id') ~* '^\{?[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}\}?$'
  AND NOT EXISTS (
      SELECT 1 FROM application_gitops_bindings b
      WHERE b.application_id = a.id
        AND b.environment_id = (a.gitops->>'environment_id')::uuid
        AND b.deleted_at IS NULL
  );

-- 对称回滚: 回填行为幂等无破坏；如需撤销代码收口，revert 对应代码提交即可，
-- 绑定表多余行由解析器按 application_id+environment_id 自然去重，无需删数。
