-- 0071: 流水线 run 目标环境快照（构建/部署执行前即可归属环境）
-- 触发时按编排定义 argocd_deploy 节点的 env_name 解析环境 ID 落快照；
-- 流水线 tab 环境过滤由「部署记录推导」扩为「快照命中 OR 部署记录推导」，
-- 构建中的 run 不再因部署记录尚未产生而从环境视图消失。

ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS environment_ids JSONB;

-- 回填存量：按既有部署节点关联的部署记录推导（与旧过滤推导路径一致）
UPDATE pipeline_runs pr
SET environment_ids = backfill.ids
FROM (
    SELECT prn.run_id, JSONB_AGG(DISTINCT d.environment_id) AS ids
    FROM pipeline_run_nodes prn
    JOIN deployment_records d ON d.id::text = prn.external_ref
    WHERE prn.node_type = 'argocd_deploy'
      AND prn.external_ref <> ''
    GROUP BY prn.run_id
) AS backfill
WHERE pr.id = backfill.run_id
  AND pr.environment_ids IS NULL;
