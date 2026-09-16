-- 0015: 生产环境显式标记（P0-3）
-- 此前生产判定依赖环境名字符串 name == 'prod'，命名为 PROD/production/prod-eu 的
-- 环境会绕过角色限制与 Pod 生产操作开关；改为显式 is_production 布尔列

ALTER TABLE environments ADD COLUMN IF NOT EXISTS is_production BOOLEAN NOT NULL DEFAULT false;

-- 回填：名称含 prod（不限大小写，production / prod-eu / eu-prod 均命中）的环境置为生产
UPDATE environments SET is_production = true WHERE lower(name) LIKE '%prod%';

-- 既有代码按名称判断，对新环境保持向后兼容：名为 prod 的环境后续更新时
-- 若未显式指定 is_production，服务端将以名称推断兜底（见 environment_service）
