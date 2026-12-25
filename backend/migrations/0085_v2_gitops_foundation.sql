-- 0085_v2_gitops_foundation.sql
-- UniDeploy v2.0 GitOps 去 Helm 化与多环境治理底座迁移：
-- 1. applications: 移除冗余双 JSONB (takeover/gitops) 与毕业重试列，补齐成对资源 request 默认列
-- 2. application_gitops_bindings: 升级为唯一绑定事实源（Kustomize 路径、异名 workload_name、主容器锚定、HPA 免管、selfHeal 开关与部分唯一索引）
-- 3. environments: 解耦 ArgoCD 目标集群地址与 AppProject，补齐排序、晋升流向、建 NS 开关、Pod Exec 开关、变更封网、控版角色与证书过期时间
-- 4. deployment_records: 支持生产配置变更审批单（change_type / pending_files / rendered_diff）、乐观锁基线与外部 Git 溯源
-- 5. notification_outbox: 修复 deployment_id 强类型 UUID 导致 drift/post_watch 聚合键落库报错问题
-- 6. takeover_items & 凭证表: 补齐存量导入 Kustomize 元数据与基础设施凭证 expires_at 到期预警列

ALTER TABLE applications
    DROP COLUMN IF EXISTS takeover,
    DROP COLUMN IF EXISTS gitops,
    DROP COLUMN IF EXISTS graduation_attempted_at,
    ADD COLUMN IF NOT EXISTS cpu_request VARCHAR(50) NOT NULL DEFAULT '100m',
    ADD COLUMN IF NOT EXISTS memory_request VARCHAR(50) NOT NULL DEFAULT '256Mi';

ALTER TABLE application_gitops_bindings
    ADD COLUMN IF NOT EXISTS kustomize_path VARCHAR(500) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS workload_kind VARCHAR(50) NOT NULL DEFAULT 'Deployment',
    ADD COLUMN IF NOT EXISTS workload_name VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS target_container VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS origin VARCHAR(32) NOT NULL DEFAULT 'created',
    ADD COLUMN IF NOT EXISTS auto_sync BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS self_heal BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS hpa_managed BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS ignore_fields JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS last_nonzero_replicas INTEGER NOT NULL DEFAULT 1;

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_env_workload
    ON application_gitops_bindings (environment_id, namespace, workload_kind, workload_name)
    WHERE deleted_at IS NULL AND workload_name <> '';

CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_env_argo
    ON application_gitops_bindings (environment_id, argocd_application)
    WHERE deleted_at IS NULL AND argocd_application <> '';

ALTER TABLE environments
    ADD COLUMN IF NOT EXISTS argocd_destination_server VARCHAR(255) NOT NULL DEFAULT 'https://kubernetes.default.svc',
    ADD COLUMN IF NOT EXISTS argocd_project VARCHAR(255) NOT NULL DEFAULT 'default',
    ADD COLUMN IF NOT EXISTS gitops_repo_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS gitops_branch VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS sort_order INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS promote_from_env_id UUID,
    ADD COLUMN IF NOT EXISTS allow_create_namespace BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS allow_pod_exec BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS is_frozen BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS freeze_reason VARCHAR(500) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS allowed_deploy_roles JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS require_promoted_artifact BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS kubeconfig_expires_at TIMESTAMPTZ;

ALTER TABLE deployment_records
    ADD COLUMN IF NOT EXISTS change_type VARCHAR(32) NOT NULL DEFAULT 'image',
    ADD COLUMN IF NOT EXISTS trigger_source VARCHAR(32) NOT NULL DEFAULT 'manual',
    ADD COLUMN IF NOT EXISTS base_commit_sha VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS pending_files JSONB,
    ADD COLUMN IF NOT EXISTS rendered_diff TEXT NOT NULL DEFAULT '';

ALTER TABLE notification_outbox
    ALTER COLUMN deployment_id TYPE VARCHAR(255) USING deployment_id::text;

ALTER TABLE takeover_items
    ADD COLUMN IF NOT EXISTS kustomize_path VARCHAR(500) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS workload_kind VARCHAR(50) NOT NULL DEFAULT 'Deployment',
    ADD COLUMN IF NOT EXISTS workload_name VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS target_container VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS hpa_managed BOOLEAN NOT NULL DEFAULT false;

ALTER TABLE registry_credentials
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;

ALTER TABLE gitlab_repos
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;

ALTER TABLE build_credentials
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
