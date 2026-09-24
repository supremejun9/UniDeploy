-- Historical successful items were synchronized by the old takeover flow.
-- New items explicitly start at pending until a confirmed manual sync.
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_status varchar(24) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_error text NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS synced_at timestamptz;
UPDATE takeover_items SET sync_status = 'synced'
WHERE status = 'success' AND sync_status = '';
