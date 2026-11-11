-- k6 压测造数（P2-11）：一次性灌入 K1~K7 所需的数据规模基准
--   用户 500 / 应用 1k / deployment 记录 10w / artifacts 5w / platform_events 50w
-- 全部行以 k6_ 前缀标记，reset-baseline.sql 可整体清除；可重复执行
-- （行级 DELETE 统一前置，顺序满足 FK：artifacts → artifact_repositories →
--  deployment_records → applications → environments，与 INSERT 顺序相反）
--
-- 设计要点：
--   - deployment 全部终态 success（活跃状态受 idx_deployments_active_app_env 唯一约束
--     且会被后台 poller 真实轮询，造数只服务列表/深分页压测）
--   - platform_events 全部 dispatched（pending 行会被分发循环真实消费，污染压测目标）
--   - password_hash 用 pgcrypto bcrypt（gen_salt bf/4），K1 限流场景可用 k6_u0001 实际登录
--
-- 用法（compose 形态）：
--   docker exec -i unideploy-postgres psql -U unideploy -d unideploy < seed-baseline.sql
-- 生产/远端测试库：psql -h <host> -U <user> -d <db> -f seed-baseline.sql（需 pgcrypto）

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- 防误触：拒绝在 release 库执行（表名前缀检查无意义，这里靠人工纪律；
-- reset/seed 均只触碰 k6_ 前缀数据，不触碰业务数据）

-- ===== 1. 用户 500（K1 登录限流：账号维度限流需要大量真实账号）=====
DELETE FROM users WHERE username LIKE 'k6_u%';
INSERT INTO users (id, username, email, role, password_hash, auth_source)
SELECT
    gen_random_uuid(),
    'k6_u' || lpad(g::text, 4, '0'),
    'k6_u' || lpad(g::text, 4, '0') || '@k6.local',
    'developer',
    crypt('K6Pass@123456', gen_salt('bf', 4)),
    'local'
FROM generate_series(1, 500) AS g;

-- ===== 2. 应用 1k（K2 列表/深分页）=====
-- 先清上一轮 deployment（引用 k6-env 与 k6 应用，必须先于环境/应用重建删除）
DELETE FROM artifacts WHERE uploaded_by = 'k6-seed';
DELETE FROM artifact_repositories WHERE name = 'k6-seed-repo';
DELETE FROM deployment_records
WHERE operator = 'k6-seed'
  AND application_id IN (SELECT id FROM applications WHERE created_by = 'k6-seed');
DELETE FROM applications WHERE name LIKE 'k6-app-%' AND created_by = 'k6-seed';

-- ===== 3. 环境 1（deployment 的 FK 需要；k8s 凭证为占位串，压测不触碰真实部署链路）=====
DELETE FROM environments WHERE name = 'k6-env';
INSERT INTO environments (id, name, k8s_cluster_url, k8s_kubeconfig, argocd_url, argocd_token, registry_url)
VALUES (gen_random_uuid(), 'k6-env', 'https://k6.invalid', 'k6-seed-placeholder', 'https://k6.invalid', 'k6-seed-placeholder', 'https://k6.invalid');

-- deployment_config_snapshot 必须非空：应用列表 loadDeploymentConfigs 对快照缺失的
-- 应用会同步拉取 Git（不可达域名即等到 10s 超时），空对象即可命中库内快照缓存路径。
-- containers 给真实形态（前端 LimitsCell 展示 CPU/内存），同时回归列表页对残缺快照的容错
INSERT INTO applications (id, name, git_repo, dockerfile_path, default_replicas, cpu_limit, memory_limit, created_by, deployment_config_snapshot)
SELECT
    gen_random_uuid(),
    'k6-app-' || lpad(g::text, 4, '0'),
    'https://k6.invalid/k6/app-' || g || '.git',
    '/Dockerfile',
    1, '500m', '1Gi',
    'k6-seed',
    '{"replicas":1,"containers":[{"name":"app","cpu_limit":"500m","memory_limit":"1Gi"}]}'::jsonb
FROM generate_series(1, 1000) AS g;

-- ===== 4. deployment 记录 10w（K2 深分页 + K3 轮询数据面；全终态）=====
INSERT INTO deployment_records (id, application_id, environment_id, image_tag, status, description, operator,
                                started_at, finished_at, duration_seconds, created_at, updated_at)
SELECT
    gen_random_uuid(),
    (SELECT id FROM applications WHERE created_by = 'k6-seed' ORDER BY created_at OFFSET (g % 1000) LIMIT 1),
    (SELECT id FROM environments WHERE name = 'k6-env'),
    'v1.' || (g % 100)::text || '.0',
    'success',
    'k6-seed 压测数据',
    'k6-seed',
    NOW() - (g % 30 || ' days')::interval - (g % 86400 || ' seconds')::interval,
    NOW() - (g % 30 || ' days')::interval - (g % 86400 || ' seconds')::interval + interval '90 seconds',
    90,
    NOW() - (g % 30 || ' days')::interval - (g % 86400 || ' seconds')::interval,
    NOW() - (g % 30 || ' days')::interval - (g % 86400 || ' seconds')::interval + interval '90 seconds'
FROM generate_series(1, 100000) AS g;

-- ===== 5. artifacts 5w（K2 制品列表大表；storage_key 为占位，不做物理文件）=====
-- 行级 DELETE 已统一前置（artifacts.application_id 无 CASCADE，必须先于 applications 删除）
INSERT INTO artifact_repositories (id, name, description, storage_path, created_by)
VALUES (gen_random_uuid(), 'k6-seed-repo', 'k6 压测造数仓库（reset 可整体清除）', 'k6-seed', 'k6-seed');

INSERT INTO artifacts (id, repository_id, application_id, file_name, version, size, sha256, content_type, storage_key, uploaded_by, created_at)
SELECT
    gen_random_uuid(),
    (SELECT id FROM artifact_repositories WHERE name = 'k6-seed-repo'),
    (SELECT id FROM applications WHERE created_by = 'k6-seed' ORDER BY created_at OFFSET (g % 1000) LIMIT 1),
    'app-' || g || '.tar.gz',
    'v1.0.0',
    1024 * (1024 + g % 4096),
    encode(digest(g::text, 'sha256'), 'hex'),
    'application/gzip',
    'k6-seed/app-' || g || '.tar.gz',
    'k6-seed',
    NOW() - (g % 60 || ' days')::interval
FROM generate_series(1, 50000) AS g;

-- ===== 6. platform_events 50w（K2 大表 + retention 路径观测；全 dispatched 不可被分发）=====
DELETE FROM platform_events WHERE topic = 'k6.seed';
INSERT INTO platform_events (id, topic, aggregate_type, aggregate_id, payload, status, attempts, next_attempt_at, dispatched_at, created_at, updated_at)
SELECT
    gen_random_uuid(),
    'k6.seed',
    'deployment',
    gen_random_uuid(),
    '{"seed": true}'::jsonb,
    'dispatched',
    1,
    NOW(),
    NOW(),
    NOW() - (g % 60 || ' days')::interval - (g % 86400 || ' seconds')::interval,
    NOW() - (g % 60 || ' days')::interval - (g % 86400 || ' seconds')::interval
FROM generate_series(1, 500000) AS g;

-- ===== 结果核对 =====
SELECT 'users' AS item, count(*) FROM users WHERE username LIKE 'k6_u%'
UNION ALL SELECT 'applications', count(*) FROM applications WHERE created_by = 'k6-seed'
UNION ALL SELECT 'deployments', count(*) FROM deployment_records WHERE operator = 'k6-seed'
UNION ALL SELECT 'artifacts', count(*) FROM artifacts WHERE uploaded_by = 'k6-seed'
UNION ALL SELECT 'platform_events', count(*) FROM platform_events WHERE topic = 'k6.seed';
