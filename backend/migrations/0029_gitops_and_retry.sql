-- 0029 合并：GitOps 镜像意图（原 0029_gitops_deployment_image）
ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS git_ops_image varchar(1024) DEFAULT '';

-- === 接管任务重试计数上限（原 0029_takeover_task_retry_count）===
ALTER TABLE takeover_tasks
    ADD COLUMN IF NOT EXISTS retry_count INTEGER NOT NULL DEFAULT 0;
