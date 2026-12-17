ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS registration_review_required boolean NOT NULL DEFAULT false;

-- 0057 did not verify identity; preserve its snapshots for audit, not as ownership evidence.
UPDATE takeover_items
SET registration_review_required = true
WHERE NULLIF(application_id::text, '') IS NOT NULL AND graduated_at IS NULL
  AND (argo_uid = '' OR argo_url = '' OR argo_project = '');
