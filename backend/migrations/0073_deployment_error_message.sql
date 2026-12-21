-- 0073: 部署失败原因独立列（error_message）
-- description 是用户填写发布备注；失败原因由系统执行失败/终态收敛路径写入 error_message。
-- 仪表盘失败原因分布与活动流失败简报只读取 error_message，避免把发布备注当失败原因。

ALTER TABLE deployment_records ADD COLUMN IF NOT EXISTS error_message TEXT;
