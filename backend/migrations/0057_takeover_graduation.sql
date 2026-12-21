-- 0057: 接管应用毕业（归属转移）——takeover_items 自持绑定快照
-- 应用毕业后 app.takeover 清空，审计回溯与批次展示依赖 item 快照列；
-- graduated_at 标记归属转移时间。幂等脚本。

ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS repo_url VARCHAR(500) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS revision VARCHAR(100) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS chart_path VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS values_path VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS environment_id VARCHAR(64);
ALTER TABLE takeover_items ADD COLUMN IF NOT EXISTS graduated_at TIMESTAMPTZ;

-- 存量回填：登记成功的 item 从应用绑定快照反填（rolled_back 绑定仍在，一并留痕）
-- environment_id 按列形态分支赋值：存量 varchar 列接受 text；接管 AutoMigrate 库时
-- 模型已声明 type:uuid，原生 uuid 列无 text 隐式/赋值 cast，须显式 ::uuid
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_name = 'takeover_items' AND column_name = 'environment_id'
      AND table_schema = current_schema() AND data_type = 'uuid'
  ) THEN
    UPDATE takeover_items i
    SET repo_url = a.takeover->>'repo_url',
        revision = a.takeover->>'revision',
        chart_path = a.takeover->>'chart_path',
        values_path = a.takeover->>'values_path',
        environment_id = NULLIF(a.takeover->>'environment_id', '')::uuid
    FROM applications a
    WHERE i.application_id::text = a.id::text
      AND a.takeover IS NOT NULL
      AND i.repo_url = '';
  ELSE
    UPDATE takeover_items i
    SET repo_url = a.takeover->>'repo_url',
        revision = a.takeover->>'revision',
        chart_path = a.takeover->>'chart_path',
        values_path = a.takeover->>'values_path',
        environment_id = NULLIF(a.takeover->>'environment_id', '')
    FROM applications a
    WHERE i.application_id::text = a.id::text
      AND a.takeover IS NOT NULL
      AND i.repo_url = '';
  END IF;
END $$;
