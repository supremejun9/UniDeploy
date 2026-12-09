-- 0070: 构建并发互斥（同流水线同时只允许一条在途 run）
-- 应用层预检存在竞态窗口，此部分唯一索引为硬约束：并发创建时后者违反约束报错。

-- 收敛存量：互斥生效前同流水线可能已有多条在途 run（并发触发 bug 的产物），
-- 每条流水线保留最新一条，其余置为 aborted，否则唯一索引构建失败
UPDATE pipeline_runs SET status = 'aborted',
                          finished_at = COALESCE(finished_at, NOW()),
                          updated_at = NOW()
WHERE status IN ('pending', 'running')
  AND id NOT IN (
    SELECT DISTINCT ON (pipeline_id) id
    FROM pipeline_runs
    WHERE status IN ('pending', 'running')
    ORDER BY pipeline_id, created_at DESC
  );

CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_runs_active_pipeline
    ON pipeline_runs (pipeline_id)
    WHERE status IN ('pending', 'running');
