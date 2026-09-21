-- Phase 3.1: Jenkins 流水线集成

CREATE TABLE IF NOT EXISTS pipelines (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id UUID NOT NULL REFERENCES applications(id),
    jenkins_job_name VARCHAR(255) NOT NULL,
    jenkins_params JSONB DEFAULT '{}',
    auto_trigger BOOLEAN DEFAULT FALSE,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_pipelines_application_id ON pipelines (application_id);

CREATE TABLE IF NOT EXISTS pipeline_runs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pipeline_id UUID NOT NULL REFERENCES pipelines(id),
    jenkins_build_id INT DEFAULT 0,
    status VARCHAR(50) DEFAULT 'pending',        -- pending / running / success / failed / aborted
    triggered_by VARCHAR(255),                   -- 触发人或 'webhook'
    parameters JSONB,
    started_at TIMESTAMP DEFAULT NOW(),
    finished_at TIMESTAMP,
    duration_seconds INT,
    log_snapshot TEXT,
    created_at TIMESTAMP DEFAULT NOW(),
    updated_at TIMESTAMP DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_pipeline_runs_pipeline_id ON pipeline_runs (pipeline_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_status ON pipeline_runs (status);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_build ON pipeline_runs (pipeline_id, jenkins_build_id);
