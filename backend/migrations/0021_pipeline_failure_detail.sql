-- 0021: 流水线构建记录失败诊断（failure_detail JSONB）
-- 保存触发失败、轮询超时、启动收敛等场景的结构化失败原因，
-- 与状态收敛在同一次更新中落库；刷新页面、平台重启或 Jenkins 离线后仍可回看。
-- 幂等脚本。

ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS failure_detail JSONB;
