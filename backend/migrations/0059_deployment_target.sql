ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS target jsonb,
    ADD COLUMN IF NOT EXISTS applied_at timestamptz,
    ADD COLUMN IF NOT EXISTS rollback_sync_sent_at timestamptz;
