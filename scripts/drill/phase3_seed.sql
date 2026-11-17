-- E1/E2 演练阶段三：仿真数据灌注（docs/E1_E2_DRILL_PLAN.md §5）
-- 目标：users 50 / applications 300 / environments 30 / deployment_records 50k +
--       deployment_approvals 5k / pipeline_runs 20k + pipeline_run_nodes 80k /
--       audit_logs 2M / artifacts 5k / platform_events 200k
-- 约束：全部生成数据为终态（success/failed/cancelled），避开部署与流水线的
--       在途状态，防止后端派发器/租约恢复任务拾取；不产出物理 artifact 文件。
-- 执行：kubectl exec -i unideploy-postgres-0 -n unideploy-drill -- \
--       psql -U unideploy -d unideploy -v ON_ERROR_STOP=1 < scripts/drill/phase3_seed.sql
-- 幂等性：检测到 drill-user-* 即中止，防止重复灌注。
\set ON_ERROR_STOP on
\timing on

DO $$
BEGIN
  IF (SELECT count(*) FROM users WHERE username LIKE 'drill-user-%') > 0 THEN
    RAISE EXCEPTION '阶段三仿真数据已存在（drill-user-*），如需重灌请先清理';
  END IF;
END
$$;

\echo '=== 1/9 角色 + 用户 + 用户角色绑定（users 共 50） ==='
INSERT INTO roles (name, description, permissions, is_system) VALUES
  ('drill-qa',        '演练：测试角色',   '["application:read","deployment:read"]'::jsonb,        false),
  ('drill-sre',       '演练：SRE 角色',   '["application:read","deployment:read","deployment:create"]'::jsonb, false),
  ('drill-release-manager', '演练：发布经理', '["application:read","deployment:create","approval:grant"]'::jsonb, false);

INSERT INTO users (username, email, role, password_hash, auth_source)
SELECT
  'drill-user-' || lpad(g::text, 3, '0'),
  'drill-user-' || lpad(g::text, 3, '0') || '@drill.invalid',
  CASE g % 10 WHEN 0 THEN 'ops' WHEN 1 THEN 'viewer' ELSE 'developer' END,
  '$2a$10$drillseedplaceholderhashvalue0000000000000000000000000000',
  'local'
FROM generate_series(1, 49) g;

INSERT INTO user_roles (user_id, role_id)
SELECT u.id, r.id
FROM users u
JOIN roles r ON r.name = 'drill-sre'
WHERE u.username ~ '^drill-user-\d{3}$' AND right(u.username, 1) = '0';

INSERT INTO user_roles (user_id, role_id)
SELECT u.id, r.id FROM users u JOIN roles r ON r.name = 'drill-qa'
WHERE u.username ~ '^drill-user-\d{3}$' AND right(u.username, 2) IN ('03','17','29','41');

INSERT INTO user_roles (user_id, role_id)
SELECT u.id, r.id FROM users u JOIN roles r ON r.name = 'drill-release-manager'
WHERE u.username ~ '^drill-user-\d{3}$' AND right(u.username, 2) IN ('07','19','31');

\echo '=== 2/9 环境（共 30，含既有 e2-drill） ==='
INSERT INTO environments (name, k8s_cluster_url, k8s_kubeconfig, argocd_url, argocd_token, registry_url, is_active, is_production)
SELECT
  'drill-env-' || lpad(g::text, 2, '0'),
  'https://kubernetes.drill.invalid:6443',
  'drill-placeholder-kubeconfig',
  'https://argocd.drill.invalid',
  'drill-placeholder-token',
  'https://registry.drill.invalid',
  true,
  g <= 5
FROM generate_series(1, 29) g;

\echo '=== 3/9 制品仓库 + 应用（共 300，含既有 demo-app） ==='
INSERT INTO artifact_repositories (name, description, storage_path, created_by)
VALUES ('drill-artifacts', '阶段三演练合成制品库', 'drill/', 'admin');

INSERT INTO applications (name, git_repo, created_by)
SELECT
  'drill-app-' || lpad(g::text, 3, '0'),
  'https://git.drill.invalid/' || 'drill-app-' || lpad(g::text, 3, '0') || '.git',
  'admin'
FROM generate_series(1, 299) g;

\echo '=== 4/9 流水线 + 节点（每应用 1 条流水线 4 节点） ==='
INSERT INTO pipelines (application_id, jenkins_job_name, provider)
SELECT id, name || '-job', 'jenkins' FROM applications WHERE deleted_at IS NULL;

INSERT INTO pipeline_nodes (pipeline_id, node_name, node_type, config, depends_on, position_x, position_y)
SELECT p.id, n.node_name, n.node_type, '{}'::jsonb, n.depends_on::jsonb, n.x, n.y
FROM pipelines p
CROSS JOIN (VALUES
  ('checkout', 'checkout', '[]',        60,  120),
  ('build',    'build',    '["checkout"]', 320, 120),
  ('test',     'test',     '["build"]',   580, 120),
  ('deploy',   'deploy',   '["test"]',    840, 120)
) AS n(node_name, node_type, depends_on, x, y);

\echo '=== 5/9 部署记录 50k（全终态：success 70% / failed 20% / cancelled 10%） ==='
INSERT INTO deployment_records (
  application_id, environment_id, image_tag, status, description, operator,
  started_at, finished_at, duration_seconds, argocd_application_name,
  target_revision, namespace, created_at, updated_at
)
SELECT
  a.id, e.id,
  'v1.' || ((g / 100) % 100)::text || '.' || (g % 100)::text,
  CASE WHEN g % 10 < 7 THEN 'success' WHEN g % 10 < 9 THEN 'failed' ELSE 'cancelled' END,
  CASE WHEN g % 10 = 0 THEN 'drill-seed:needs-approval' ELSE 'drill-seed' END,
  'drill-user-' || lpad(((g % 49) + 1)::text, 3, '0'),
  ts + make_interval(secs => dur),
  ts + make_interval(secs => dur) + make_interval(secs => dur),
  dur,
  a.name || '-' || e.name,
  'main',
  'drill',
  ts,
  ts + make_interval(secs => dur)
FROM generate_series(1, 50000) g
CROSS JOIN LATERAL (
  SELECT id, name FROM applications WHERE deleted_at IS NULL
  ORDER BY created_at, name OFFSET (g % 300) LIMIT 1
) a
CROSS JOIN LATERAL (
  SELECT id, name FROM environments WHERE deleted_at IS NULL
  ORDER BY created_at, name OFFSET (g % 30) LIMIT 1
) e
CROSS JOIN LATERAL (
  SELECT now() - make_interval(secs => g * 631.0) AS ts,
         (30 + (g * 37) % 900)::int AS dur
) t;

\echo '=== 6/9 部署审批 5k（approved 70% / rejected 20% / 已过期 pending 10%） ==='
WITH picked AS (
  SELECT id, operator, started_at, row_number() OVER (ORDER BY id) rn
  FROM deployment_records WHERE description = 'drill-seed:needs-approval'
)
INSERT INTO deployment_approvals (
  deployment_id, status, approvers, approved_by, rejected_by, comment, expires_at, created_at, updated_at
)
SELECT
  p.id,
  CASE WHEN p.rn % 10 < 7 THEN 'approved' WHEN p.rn % 10 < 9 THEN 'rejected' ELSE 'pending' END,
  to_jsonb(ARRAY[p.operator, 'drill-user-' || lpad((((p.rn * 7) % 49) + 1)::text, 3, '0')]),
  CASE WHEN p.rn % 10 < 7 THEN p.operator END,
  CASE WHEN p.rn % 10 >= 7 AND p.rn % 10 < 9 THEN 'drill-user-' || lpad((((p.rn * 7) % 49) + 1)::text, 3, '0') END,
  'drill 合成审批记录',
  p.started_at - interval '5 minutes' + interval '48 hours',
  p.started_at - interval '5 minutes',
  p.started_at - interval '5 minutes'
FROM picked p;

\echo '=== 7/9 流水线运行 20k（success 80% / failed 10% / cancelled 10%） ==='
INSERT INTO pipeline_runs (
  pipeline_id, jenkins_build_id, status, triggered_by, started_at, finished_at,
  duration_seconds, external_ref
)
SELECT
  p.id,
  g,
  CASE WHEN g % 20 < 16 THEN 'success' WHEN g % 20 < 18 THEN 'failed' ELSE 'cancelled' END,
  'drill-user-' || lpad(((g % 49) + 1)::text, 3, '0'),
  ts,
  ts + make_interval(secs => dur),
  dur,
  'drill-build-' || g
FROM generate_series(1, 20000) g
CROSS JOIN LATERAL (
  SELECT id FROM pipelines ORDER BY created_at, id OFFSET (g % 300) LIMIT 1
) p
CROSS JOIN LATERAL (
  SELECT now() - make_interval(secs => g * 1577.0) AS ts,
         (60 + (g * 53) % 1500)::int AS dur
) t;

\echo '=== 8/9 流水线运行节点 80k（随运行状态分布） ==='
INSERT INTO pipeline_run_nodes (
  run_id, node_id, node_name, node_type, status, config_snapshot, external_ref,
  started_at, finished_at, duration_seconds, failure_detail, attempt
)
SELECT
  r.id, n.id, n.node_name, n.node_type,
  CASE
    WHEN r.status = 'success' THEN 'success'
    WHEN r.status = 'cancelled' AND n.node_name = 'deploy' THEN 'cancelled'
    WHEN r.status = 'cancelled' THEN 'skipped'
    WHEN r.status = 'failed' AND n.node_name = 'deploy' THEN 'failed'
    ELSE 'success'
  END,
  n.config,
  'drill-node-' || r.external_ref,
  r.started_at,
  r.started_at + make_interval(secs => (r.duration_seconds / 4)),
  r.duration_seconds / 4,
  CASE WHEN r.status = 'failed' AND n.node_name = 'deploy'
       THEN '{"message":"drill synthetic failure"}'::jsonb END,
  1
FROM pipeline_runs r
JOIN pipelines p ON p.id = r.pipeline_id
JOIN pipeline_nodes n ON n.pipeline_id = p.id;

\echo '=== 9a/9 制品元数据 5k（不产出物理文件） ==='
INSERT INTO artifacts (
  repository_id, application_id, file_name, version, size, sha256,
  content_type, storage_key, uploaded_by
)
SELECT
  (SELECT id FROM artifact_repositories WHERE name = 'drill-artifacts'),
  a.id,
  'drill-app-' || lpad((((g - 1) % 299) + 1)::text, 3, '0') || '-build.tgz',
  '1.' || (g % 50)::text || '.' || ((g / 50) % 10)::text,
  (1048576 + (g * 997) % 51445760)::bigint,
  md5(g::text) || md5((g * 31)::text),
  'application/gzip',
  'drill/' || g || '/build.tgz',
  'drill-user-' || lpad(((g % 49) + 1)::text, 3, '0')
FROM generate_series(1, 5000) g
CROSS JOIN LATERAL (
  SELECT id FROM applications WHERE deleted_at IS NULL ORDER BY created_at, name OFFSET ((g - 1) % 300) LIMIT 1
) a;

\echo '=== 9b/9 审计日志 2M（20 批 × 100k，分批防大事务） ==='
SELECT format(
  'INSERT INTO audit_logs (id, actor_id, actor_username, actor_role, action, resource_type, resource_id, detail, ip, request_id, status_code, created_at)
   SELECT gen_random_uuid(), NULL,
     ''drill-user-'' || lpad(((g %% 49) + 1)::text, 3, ''0''),
     CASE g %% 10 WHEN 0 THEN ''ops'' WHEN 1 THEN ''viewer'' ELSE ''developer'' END,
     (ARRAY[''deployment.create'',''deployment.rollback'',''application.update'',''user.login'',''environment.test'',''approval.grant''])[1 + (g %% 6)],
     (ARRAY[''deployment'',''application'',''user'',''environment'',''pipeline''])[1 + (g %% 5)],
     gen_random_uuid()::text,
     ''{"source":"drill-seed"}''::jsonb,
     ''10.'' || (g %% 250) || ''.'' || ((g / 250) %% 250) || ''.1'',
     md5(g::text),
     CASE WHEN g %% 20 < 18 THEN 200 WHEN g %% 20 = 18 THEN 403 ELSE 500 END,
     now() - make_interval(secs => g * 7.8)
   FROM generate_series(%s, %s) g;',
  (i - 1) * 100000 + 1, i * 100000)
FROM generate_series(1, 20) i
\gexec

\echo '=== 9c/9 平台事件 200k（done 95% / failed 5%，failed 重试时间推远防派发器拾取） ==='
INSERT INTO platform_events (
  id, topic, aggregate_type, aggregate_id, payload, status, attempts,
  next_attempt_at, dispatched_at, created_at, updated_at
)
SELECT
  gen_random_uuid(),
  (ARRAY['deployment.status.changed','pipeline.run.finished','artifact.uploaded','approval.granted'])[1 + (g % 4)],
  (ARRAY['deployment','pipeline_run','artifact','approval'])[1 + (g % 4)],
  a.id,
  '{"source":"drill-seed"}'::jsonb,
  CASE WHEN g % 20 < 19 THEN 'done' ELSE 'failed' END,
  CASE WHEN g % 20 < 19 THEN 1 ELSE 3 END,
  CASE WHEN g % 20 < 19 THEN now() ELSE now() + interval '365 days' END,
  CASE WHEN g % 20 < 19 THEN now() - make_interval(secs => g * 78.0) END,
  now() - make_interval(secs => g * 78.0),
  now() - make_interval(secs => g * 78.0)
FROM generate_series(1, 200000) g
CROSS JOIN LATERAL (
  SELECT id FROM applications WHERE deleted_at IS NULL ORDER BY created_at, name OFFSET (g % 300) LIMIT 1
) a;

\echo '=== 统计：VACUUM ANALYZE ==='
-- 容器 /dev/shm 默认 64MB，audit_logs 并行 vacuum 需 64MB 动态共享内存会溢出，禁用并行
SET max_parallel_maintenance_workers = 0;
VACUUM ANALYZE users, roles, user_roles, environments, applications, pipelines, pipeline_nodes;
VACUUM ANALYZE deployment_records, deployment_approvals, pipeline_runs, pipeline_run_nodes;
VACUUM ANALYZE audit_logs, artifacts, artifact_repositories, platform_events;

\echo '=== 灌注结果核验 ==='
SELECT 'users' t, count(*) FROM users
UNION ALL SELECT 'roles', count(*) FROM roles
UNION ALL SELECT 'user_roles', count(*) FROM user_roles
UNION ALL SELECT 'environments', count(*) FROM environments
UNION ALL SELECT 'applications', count(*) FROM applications
UNION ALL SELECT 'pipelines', count(*) FROM pipelines
UNION ALL SELECT 'pipeline_nodes', count(*) FROM pipeline_nodes
UNION ALL SELECT 'deployment_records', count(*) FROM deployment_records
UNION ALL SELECT '  └ success', count(*) FROM deployment_records WHERE status = 'success'
UNION ALL SELECT '  └ failed', count(*) FROM deployment_records WHERE status = 'failed'
UNION ALL SELECT '  └ cancelled', count(*) FROM deployment_records WHERE status = 'cancelled'
UNION ALL SELECT 'deployment_approvals', count(*) FROM deployment_approvals
UNION ALL SELECT 'pipeline_runs', count(*) FROM pipeline_runs
UNION ALL SELECT 'pipeline_run_nodes', count(*) FROM pipeline_run_nodes
UNION ALL SELECT 'audit_logs', count(*) FROM audit_logs
UNION ALL SELECT 'artifacts', count(*) FROM artifacts
UNION ALL SELECT 'platform_events', count(*) FROM platform_events;

\echo '=== 库体积 ==='
SELECT pg_size_pretty(pg_database_size('unideploy')) AS database_size;
SELECT relname AS table,
       pg_size_pretty(pg_total_relation_size('public.' || relname)) AS total_size,
       n_live_tup AS rows
FROM pg_stat_user_tables
WHERE relname IN ('audit_logs','platform_events','pipeline_run_nodes','deployment_records','pipeline_runs','artifacts','deployment_approvals','users','applications','environments')
ORDER BY pg_total_relation_size('public.' || relname) DESC;
