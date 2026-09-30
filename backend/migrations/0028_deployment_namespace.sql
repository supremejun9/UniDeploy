-- 部署记录落 namespace（M1）：新记录写入，旧记录空串回退应用名
ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS namespace VARCHAR(255) NOT NULL DEFAULT '';
