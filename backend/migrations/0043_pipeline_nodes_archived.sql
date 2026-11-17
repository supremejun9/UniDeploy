-- Phase: DAG 编排 CRUD（第四阶段：画布保存）
-- 节点定义支持全量保存：被运行节点外键引用的定义行不可物理删除，
-- 置 archived 后对执行链路与视图不可见（历史运行的外键链保持完整）

ALTER TABLE pipeline_nodes ADD COLUMN IF NOT EXISTS archived BOOLEAN NOT NULL DEFAULT FALSE;
