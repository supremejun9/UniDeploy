-- k6 压测造数清除（与 seed-baseline.sql 配对，只触碰 k6_ 前缀数据）
-- 用法：docker exec -i unideploy-postgres psql -U unideploy -d unideploy < reset-baseline.sql
DELETE FROM platform_events WHERE topic = 'k6.seed';
DELETE FROM artifacts WHERE uploaded_by = 'k6-seed';
DELETE FROM artifact_repositories WHERE name = 'k6-seed-repo';
DELETE FROM deployment_records
WHERE operator = 'k6-seed'
  AND application_id IN (SELECT id FROM applications WHERE created_by = 'k6-seed');
DELETE FROM applications WHERE name LIKE 'k6-app-%' AND created_by = 'k6-seed';
DELETE FROM environments WHERE name = 'k6-env';
DELETE FROM users WHERE username LIKE 'k6_u%';

SELECT 'users' AS item, count(*) FROM users WHERE username LIKE 'k6_u%'
UNION ALL SELECT 'applications', count(*) FROM applications WHERE created_by = 'k6-seed'
UNION ALL SELECT 'deployments', count(*) FROM deployment_records WHERE operator = 'k6-seed'
UNION ALL SELECT 'artifacts', count(*) FROM artifacts WHERE uploaded_by = 'k6-seed'
UNION ALL SELECT 'platform_events', count(*) FROM platform_events WHERE topic = 'k6.seed';
