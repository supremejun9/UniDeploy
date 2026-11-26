ALTER TABLE pipeline_approvals ADD COLUMN IF NOT EXISTS attempt integer NOT NULL DEFAULT -1;

-- For legacy retries, external_ref does not prove which attempt was approved.
UPDATE pipeline_approvals pa
SET attempt = 0
FROM pipeline_run_nodes n
WHERE n.id = pa.node_run_id AND n.run_id = pa.run_id AND n.attempt = 0 AND pa.attempt = -1;

ALTER TABLE pipeline_approvals ALTER COLUMN attempt SET DEFAULT 0;
