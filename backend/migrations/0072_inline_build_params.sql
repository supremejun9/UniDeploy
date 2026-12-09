-- 0072: inline Dockerfile 参数注入（inline_params）
-- 应用自定义 Dockerfile 的 ARG 参数值按环境存储（与构建配置同环境隔离）；
-- ARG 声明直接解析自 Dockerfile 正文，平台只存非空覆盖值（空值=用 ARG 默认值）。
-- 构建引擎经 build-arg 注入，与模板参数同机制（ARG 注入式，不做文本替换）。

ALTER TABLE application_build_configs ADD COLUMN IF NOT EXISTS inline_params JSONB;
