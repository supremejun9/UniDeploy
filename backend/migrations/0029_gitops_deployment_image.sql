-- GitOps image intent survives restart and prevents stale health events finishing a new release.
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS git_ops_image varchar(1024) DEFAULT '';
