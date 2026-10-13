-- 应用部署配置快照：列表/详情展示层数据源（leader 后台任务定期从 GitLab 刷新，
-- GitLab 抖动时回退快照）；编辑入口 template-values 仍实时读 GitLab，快照不作为提交基线
ALTER TABLE applications ADD COLUMN IF NOT EXISTS deployment_config_snapshot JSONB;
ALTER TABLE applications ADD COLUMN IF NOT EXISTS deployment_config_synced_at TIMESTAMPTZ;
