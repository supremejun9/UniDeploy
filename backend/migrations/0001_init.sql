-- UniDeploy 初始 schema（PostgreSQL 15+）
-- 说明：开发环境可由 GORM AutoMigrate 自动建表；生产环境建议使用本脚本（Flyway/Liquibase/goose 管理）。

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    username VARCHAR(255) UNIQUE NOT NULL,
    email VARCHAR(255),
    role VARCHAR(50) NOT NULL DEFAULT 'developer',  -- admin / developer / ops
    password_hash VARCHAR(255),
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMP NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS applications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(255) NOT NULL,
    git_repo VARCHAR(500) NOT NULL,
    dockerfile_path VARCHAR(255) DEFAULT '/Dockerfile',
    default_replicas INT DEFAULT 1,
    cpu_limit VARCHAR(50) DEFAULT '500m',
    memory_limit VARCHAR(50) DEFAULT '1Gi',
    created_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW(),
    deleted_at TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_applications_name
    ON applications (name) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_applications_deleted_at ON applications (deleted_at);

CREATE TABLE IF NOT EXISTS environments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name VARCHAR(100) UNIQUE NOT NULL,              -- dev / test / staging / prod
    k8s_cluster_url VARCHAR(255) NOT NULL,
    k8s_kubeconfig TEXT NOT NULL,                   -- AES-GCM 加密存储
    argocd_url VARCHAR(255) NOT NULL,
    argocd_token VARCHAR(500) NOT NULL,             -- AES-GCM 加密存储
    registry_url VARCHAR(255) NOT NULL,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS deployment_records (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id UUID REFERENCES applications(id),
    environment_id UUID REFERENCES environments(id),
    image_tag VARCHAR(255) NOT NULL,
    status VARCHAR(50) DEFAULT 'pending',           -- pending / running / success / failed / rollback
    description TEXT,
    operator VARCHAR(255) NOT NULL,
    started_at TIMESTAMP DEFAULT NOW(),
    finished_at TIMESTAMP,
    argocd_application_name VARCHAR(255),
    rollback_from UUID,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_deployment_records_application_id ON deployment_records (application_id);
CREATE INDEX IF NOT EXISTS idx_deployment_records_environment_id ON deployment_records (environment_id);
CREATE INDEX IF NOT EXISTS idx_deployment_records_status ON deployment_records (status);
