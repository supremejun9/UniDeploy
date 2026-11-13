-- Phase: DAG 不可变运行快照（A5）
-- pipeline_run_nodes 此前仅快照 name/type/config，恢复重放仍读活定义的
-- depends_on / timeout_seconds：定义被编辑或删除后，断点续跑/重试会按新拓扑
-- 执行旧运行。补齐依赖与超时快照列，首次加载时随 config 一并冻结。
-- NULL = 迁移前历史行（无快照，重放回退定义行）；非 NULL（含 '[]'）= 触发时冻结值

ALTER TABLE pipeline_run_nodes ADD COLUMN IF NOT EXISTS depends_on JSONB;
ALTER TABLE pipeline_run_nodes ADD COLUMN IF NOT EXISTS timeout_seconds INT;

-- 并发首载防线：同 run 同节点只允许一行（init 事务复查窗口外的并发双写由本索引拦截）。
-- 历史脏数据（理论不应存在，防御性去重）保留 updated_at 最新的行
DELETE FROM pipeline_run_nodes a
USING pipeline_run_nodes b
WHERE a.run_id = b.run_id AND a.node_name = b.node_name
  AND (a.updated_at, a.id) < (b.updated_at, b.id);
CREATE UNIQUE INDEX IF NOT EXISTS uk_pipeline_run_nodes_run_node
    ON pipeline_run_nodes (run_id, node_name);

-- 对称回滚: DROP INDEX IF EXISTS uk_pipeline_run_nodes_run_node; ALTER TABLE pipeline_run_nodes DROP COLUMN IF EXISTS timeout_seconds, DROP COLUMN IF EXISTS depends_on;
