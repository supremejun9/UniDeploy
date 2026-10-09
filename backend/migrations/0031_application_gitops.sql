-- Pin newly bootstrapped applications to their deployment configuration source.
ALTER TABLE applications ADD COLUMN IF NOT EXISTS gitops jsonb;
