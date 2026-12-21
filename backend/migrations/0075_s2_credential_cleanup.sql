-- 0075: S2 凭证中心清理——移除零引用的历史死表 credentials，取消废弃字段 environments.registry_url 必填约束
-- （保留 environments.registry_url 列以兼容旧版本回滚与 API 响应；全仓业务代码已不再读取该字段）。幂等脚本。

DROP TABLE IF EXISTS credentials;

ALTER TABLE environments ALTER COLUMN registry_url SET DEFAULT '';
