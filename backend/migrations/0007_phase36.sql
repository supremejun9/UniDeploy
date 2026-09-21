-- Phase 3.6: 系统设置 + 用户软删除

-- 系统设置（key-value，value 为 JSONB）
CREATE TABLE IF NOT EXISTS system_settings (
    key VARCHAR(100) PRIMARY KEY,
    value JSONB,
    updated_at TIMESTAMP DEFAULT NOW()
);

-- 用户软删除（删除用户后保留历史记录的操作人引用）
ALTER TABLE users ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMP;
CREATE INDEX IF NOT EXISTS idx_users_deleted_at ON users (deleted_at);
