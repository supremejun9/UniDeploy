-- 0028 合并：部署记录 namespace（原 0028_deployment_namespace）
ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS namespace VARCHAR(255) NOT NULL DEFAULT '';

-- === 接管项手动同步状态（原 0028_takeover_manual_sync）===
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_status varchar(24) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_error text NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS synced_at timestamptz;
UPDATE takeover_items SET sync_status = 'synced'
WHERE status = 'success' AND sync_status = '';
