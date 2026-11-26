ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS argo_project varchar(255) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS argo_uid varchar(64) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS argo_url varchar(500) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS cleanup_target jsonb;
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS cleanup_claim_until timestamptz;
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS cleanup_argo_delete_state varchar(24) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_request_id varchar(64) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS sync_dispatched_at timestamptz;
ALTER TABLE takeover_tasks ADD COLUMN IF NOT EXISTS rollback_until timestamptz;

UPDATE takeover_items i
SET repo_url = COALESCE(NULLIF(i.repo_url, ''), a.takeover->>'repo_url', ''),
    revision = COALESCE(NULLIF(i.revision, ''), a.takeover->>'revision', ''),
    chart_path = COALESCE(NULLIF(i.chart_path, ''), a.takeover->>'chart_path', ''),
    values_path = COALESCE(NULLIF(i.values_path, ''), a.takeover->>'values_path', ''),
    environment_id = COALESCE(NULLIF(i.environment_id, ''), NULLIF(a.takeover->>'environment_id', '')),
    argo_project = COALESCE(a.takeover->>'project', '')
FROM applications a, takeover_tasks t
WHERE i.application_id = a.id::text AND i.task_id = t.id
  AND a.takeover->>'status' IN ('registered', 'rolled_back')
  AND i.status IN ('success', 'rolled_back') AND i.graduated_at IS NULL AND i.argo_project = ''
  AND t.env_id::text = a.takeover->>'environment_id'
  AND i.namespace = a.takeover->>'namespace' AND i.argocd_app_name = a.takeover->>'argocd_application'
  AND (i.repo_url = '' OR NULLIF(a.takeover->>'repo_url', '') IS NULL OR i.repo_url = a.takeover->>'repo_url')
  AND (i.revision = '' OR NULLIF(a.takeover->>'revision', '') IS NULL OR i.revision = a.takeover->>'revision')
  AND (i.chart_path = '' OR NULLIF(a.takeover->>'chart_path', '') IS NULL OR i.chart_path = a.takeover->>'chart_path')
  AND (i.values_path = '' OR NULLIF(a.takeover->>'values_path', '') IS NULL OR i.values_path = a.takeover->>'values_path')
  AND (NULLIF(i.environment_id, '') IS NULL OR NULLIF(a.takeover->>'environment_id', '') IS NULL OR i.environment_id = a.takeover->>'environment_id');
