-- Phase: ArgoCD 节点恢复与创建幂等（A6）
-- deployment_records.idempotency_key：DAG 部署节点创建幂等键（dag:<node_run_id>:<attempt>），
--   崩溃窗口（创建成功、ExternalRef 落库前进程死）后凭它查回原部署；NULL 不受唯一约束
-- pipeline_run_nodes.attempt：节点执行代次，失败重试（PrepareRunRetry）时 +1，
--   幂等键含代次——重试生成新键不复用失败部署；恢复重放不改代次

ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(120);
CREATE UNIQUE INDEX IF NOT EXISTS uk_deployment_records_idempotency_key ON deployment_records (idempotency_key);

ALTER TABLE pipeline_run_nodes ADD COLUMN IF NOT EXISTS attempt INT NOT NULL DEFAULT 0;

-- 对称回滚: DROP INDEX IF EXISTS uk_deployment_records_idempotency_key; ALTER TABLE deployment_records DROP COLUMN IF EXISTS idempotency_key; ALTER TABLE pipeline_run_nodes DROP COLUMN IF EXISTS attempt;
