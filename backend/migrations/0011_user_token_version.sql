-- 0011: JWT 吊销支持
-- users.token_version 随改密/吊销递增；JWT 携带签发时的版本号，
-- 鉴权中间件回查用户当前版本与状态，低于当前版本或用户已删除即拒绝。

ALTER TABLE users ADD COLUMN IF NOT EXISTS token_version INT NOT NULL DEFAULT 0;
