ALTER TABLE applications ADD COLUMN IF NOT EXISTS deletion_plan jsonb;
ALTER TABLE applications ADD COLUMN IF NOT EXISTS deletion_claim_until timestamptz;
ALTER TABLE applications ADD COLUMN IF NOT EXISTS external_write_until timestamptz;
