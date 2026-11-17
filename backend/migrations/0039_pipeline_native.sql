-- 0039: Native 构建引擎（BuildKit Rootless）支持
-- pipelines.provider 引擎选型（jenkins=外部 Jenkins，native=平台内建 K8s Job 构建）；
-- pipelines.native_config 引擎私有配置（context_dir、build_args 等），空对象即全默认；
-- pipeline_runs.provider 触发时快照当次引擎，引擎切换后历史记录不漂移；
-- pipeline_runs.external_ref 引擎侧外部引用（native 存 namespace/job-name，jenkins 为空串）。
-- 幂等脚本。

ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS provider VARCHAR(20) NOT NULL DEFAULT 'jenkins';
ALTER TABLE pipelines ADD COLUMN IF NOT EXISTS native_config JSONB DEFAULT '{}'::jsonb;
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS provider VARCHAR(20) NOT NULL DEFAULT 'jenkins';
ALTER TABLE pipeline_runs ADD COLUMN IF NOT EXISTS external_ref VARCHAR(255) NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_external_ref ON pipeline_runs (external_ref);
