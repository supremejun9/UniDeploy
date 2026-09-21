-- Phase 3.2: 仪表盘 - 环境连通性结果持久化

ALTER TABLE environments ADD COLUMN IF NOT EXISTS last_connection_status VARCHAR(20) DEFAULT 'unknown';
ALTER TABLE environments ADD COLUMN IF NOT EXISTS last_connection_at TIMESTAMP;
