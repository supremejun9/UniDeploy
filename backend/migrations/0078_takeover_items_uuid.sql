-- 0078: takeover_items.application_id / environment_id VARCHAR(64) → UUID
-- 历史形态：0027/0057 建列时用 VARCHAR(64) 存 UUID 字符串，空值以 '' 表示；
-- 与 0068 application_gitops_bindings（原生 UUID 列）不一致，字符比较无法走
-- UUID 相等索引，且 '' 哨兵值依赖调用方约定。本迁移统一为原生 UUID：
--   1. 清洗脏数据：空串置 NULL；非法值（历史残留/手工数据）置 NULL（可空列，
--      NULL 语义 = 未登记/未绑定，与读取方 HasApplicationID 判断一致）
--   2. 类型切换：DROP NOT NULL（application_id 原为 NOT NULL DEFAULT ''）后
--      USING NULLIF(col,'')::uuid
-- 幂等：DO 块按 information_schema.data_type 判断，已升级的库直接跳过
-- 对称回滚: ALTER TABLE takeover_items ALTER COLUMN application_id TYPE varchar(64) USING COALESCE(application_id::text,''), ALTER COLUMN application_id SET NOT NULL, ALTER COLUMN application_id SET DEFAULT '', ALTER COLUMN environment_id TYPE varchar(64) USING COALESCE(environment_id::text,'');
DO $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_name = 'takeover_items' AND column_name = 'application_id'
      AND data_type <> 'uuid'
  ) THEN
    -- 清洗：非法 UUID 字符串先置 NULL，避免 USING 转换在脏行上失败
    UPDATE takeover_items
       SET application_id = NULL
     WHERE application_id <> ''
       AND application_id !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
    ALTER TABLE takeover_items ALTER COLUMN application_id DROP DEFAULT;
    ALTER TABLE takeover_items ALTER COLUMN application_id DROP NOT NULL;
    ALTER TABLE takeover_items
        ALTER COLUMN application_id TYPE uuid USING NULLIF(application_id, '')::uuid;
  END IF;

  IF EXISTS (
    SELECT 1 FROM information_schema.columns
    WHERE table_name = 'takeover_items' AND column_name = 'environment_id'
      AND data_type <> 'uuid'
  ) THEN
    UPDATE takeover_items
       SET environment_id = NULL
     WHERE environment_id IS NOT NULL
       AND environment_id <> ''
       AND environment_id !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
    ALTER TABLE takeover_items
        ALTER COLUMN environment_id TYPE uuid USING NULLIF(environment_id, '')::uuid;
  END IF;
END $$;
