-- 应用表单镜像项目选择：记录所选 Harbor 项目 / SWR 组织，registry_url 由「凭证地址 + 项目」派生
ALTER TABLE applications ADD COLUMN IF NOT EXISTS registry_project VARCHAR(255) NOT NULL DEFAULT '';
