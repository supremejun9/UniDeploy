ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS reconcile_checked_at timestamptz;
ALTER TABLE applications ADD COLUMN IF NOT EXISTS graduation_attempted_at timestamptz;
