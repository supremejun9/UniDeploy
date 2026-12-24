-- 0084_deployment_terminal_snapshot.sql
-- 部署终态现场快照（ArgoCD 资源树、Pod/容器状态、K8s Events 与容器末尾日志）：
-- 部署收敛为 success/failed 瞬间自动抓取一次并不可变落库，解决历史部署详情只能看到当前集群实时状态的问题。
ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS terminal_snapshot JSONB;

-- 对称回滚:
-- ALTER TABLE deployment_records DROP COLUMN IF EXISTS terminal_snapshot;
