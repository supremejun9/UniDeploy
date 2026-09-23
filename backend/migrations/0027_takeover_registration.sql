-- Register taken-over apps without restoring deleted application records.
ALTER TABLE applications ADD COLUMN IF NOT EXISTS takeover jsonb;
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS application_id varchar(64) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS registration_error text NOT NULL DEFAULT '';
