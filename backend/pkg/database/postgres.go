package database

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/safego"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func getEnvInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	logger.L.Warn(fmt.Sprintf("环境变量 %s=%q 不是合法正整数，使用默认值 %d", key, v, def))
	return def
}

func Connect(cfg *config.Config) (*gorm.DB, error) {
	dsn := config.DSN(cfg)
	var db *gorm.DB
	var err error
	for attempt := 1; attempt <= 10; attempt++ {
		db, err = gorm.Open(postgres.Open(dsn), &gorm.Config{
			Logger: gormlogger.Default.LogMode(gormlogger.Warn),
		})
		if err == nil {
			break
		}
		logger.L.Warn(fmt.Sprintf("数据库连接失败（第 %d 次），3 秒后重试: %v", attempt, err))
		time.Sleep(3 * time.Second)
	}
	if err != nil {
		return nil, err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	// 连接池上限可通过环境变量调整：多副本部署时须保证 Σ(副本×MaxOpenConns) < PG max_connections
	sqlDB.SetMaxIdleConns(getEnvInt("DB_MAX_IDLE_CONNS", 5))
	sqlDB.SetMaxOpenConns(getEnvInt("DB_MAX_OPEN_CONNS", 25))
	sqlDB.SetConnMaxLifetime(time.Hour)

	// R13：连接池指标周期导出（in_use / wait_count / max_open），
	// safego 包裹防 panic 拖垮进程；独立 context 不随请求取消
	safego.Go("database.poolMetrics", func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			stats := sqlDB.Stats()
			metrics.SetDBPoolStats(stats.InUse, stats.WaitCount, stats.MaxOpenConnections)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		return nil, err
	}
	return db, nil
}

func AutoMigrate(db *gorm.DB) error {
	if err := db.AutoMigrate(
		&model.User{},
		&model.Role{},
		&model.UserRole{},
		&model.Application{},
		&model.Environment{},
		&model.DeploymentRecord{},
		&model.Pipeline{},
		&model.PipelineRun{},
		&model.PipelineNode{},
		&model.PipelineRunNode{},
		&model.BuildImageReservation{},
		&model.PipelineApproval{},
		&model.DeploymentApproval{},
		&model.ApprovalStep{},
		&model.SystemSetting{},
		&model.ArtifactRepository{},
		&model.Artifact{},
		&model.RegistryCredential{},
		&model.NotificationOutbox{},
		&model.AuditLog{},
		&model.AuditOutbox{},
		&model.ApplicationMember{},
		&model.PlatformEvent{},
		&model.APIToken{},
		&model.GitLabRepo{},
		&model.TakeoverTask{},
		&model.TakeoverItem{},
		&model.BuildCredential{},
		&model.BaseImage{},
		&model.BuildTemplate{},
		&model.BuildTemplateVersion{},
		&model.ApplicationBuildConfig{},
		&model.ApplicationGitOpsBinding{},
		&model.UserIdentity{},
		&model.DeployHost{},
		&model.PipelineTemplate{},
		&model.ProjectGroup{},
		&model.ProjectGroupMember{},
		&model.ApplicationSecret{},
		&model.ReleaseTrain{},
		&model.ReleaseTrainItem{},
	); err != nil {
		return err
	}
	// 构建模板 seed：内置四模板（按名 First-OrCreate，不覆盖既有内容）
	if err := SeedBuildTemplates(db); err != nil {
		return err
	}
	// AutoMigrate 无法表达部分唯一索引：补齐部署并发互斥约束（与 migrations/0012 等价）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_deployments_active_app_env
		    ON deployment_records (application_id, environment_id)
		    WHERE status IN ('pending_approval', 'approved', 'pending', 'running')
	`).Error; err != nil {
		return err
	}
	// 补齐构建并发互斥约束（与 migrations/0070 等价）：同流水线仅一条在途 run
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_runs_active_pipeline
		    ON pipeline_runs (pipeline_id)
		    WHERE status IN ('pending', 'running')
	`).Error; err != nil {
		return err
	}
	// 补齐制品同名同版本唯一约束（与 migrations/0018 等价）：
	// 上传查重与落库之间的并发窗口由此兜底，见 artifact_service.Upload
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_artifacts_repo_name_version
		    ON artifacts (repository_id, file_name, version)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐构建凭证同名唯一约束（与 migrations/0040 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_build_credentials_name
		    ON build_credentials (name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐基础镜像同名唯一约束（与 migrations/0041 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_base_images_name
		    ON base_images (name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐按环境构建配置的 (应用×环境) 唯一约束（与 migrations/0066 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_app_build_configs_app_env
		    ON application_build_configs (application_id, environment_id)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐按环境 GitOps 绑定的 (应用×环境) 唯一约束（与 migrations/0068 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_app_env
		    ON application_gitops_bindings (application_id, environment_id)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐 v2.0 0085 环境内集群负载与 ArgoCD 应用名部分唯一索引（排除软删除与未回填空串）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_env_workload
		    ON application_gitops_bindings (environment_id, namespace, workload_kind, workload_name)
		    WHERE deleted_at IS NULL AND workload_name <> ''
	`).Error; err != nil {
		return err
	}
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_app_gitops_bindings_env_argo
		    ON application_gitops_bindings (environment_id, argocd_application)
		    WHERE deleted_at IS NULL AND argocd_application <> ''
	`).Error; err != nil {
		return err
	}
	// 若历史库通过 AutoMigrate 升级，pipelines.application_id 上可能残留旧 UNIQUE INDEX
	// idx_pipelines_application_id（0077 之前创建），需检测 pg_index.indisunique 并重建为普通索引，
	// 避免阻断多环境流水线（幂等安全）
	if db.Dialector.Name() == "postgres" {
		var isUnique bool
		if err := db.Raw(`
			SELECT COALESCE(bool_or(i.indisunique), false)
			FROM pg_index i
			JOIN pg_class c ON c.oid = i.indexrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relname = 'idx_pipelines_application_id'
			  AND n.nspname = current_schema()
		`).Scan(&isUnique).Error; err != nil {
			return err
		}
		if isUnique {
			if err := db.Exec(`DROP INDEX IF EXISTS idx_pipelines_application_id`).Error; err != nil {
				return err
			}
			if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_pipelines_application_id ON pipelines (application_id)`).Error; err != nil {
				return err
			}
		}
	}
	// 补齐按环境流水线的 (应用×环境) 唯一约束（与 migrations/0077 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS uk_pipelines_app_env_active
		    ON pipelines (application_id, environment_id)
		    WHERE deleted_at IS NULL AND environment_id IS NOT NULL
	`).Error; err != nil {
		return err
	}
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS uk_pipelines_app_default_active
		    ON pipelines (application_id)
		    WHERE deleted_at IS NULL AND environment_id IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐构建记录按环境筛选的关联索引：pipeline run 列表按 environment_id 过滤时
	// 经 pipeline_run_nodes.external_ref 关联 deployment_records，该索引避免子查询全表扫描。
	// 开发/AutoMigrate 路径用普通建索引（SQLite 兼容）；生产迁移 0067 使用 CONCURRENTLY
	if err := db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_pipeline_run_nodes_type_external_ref
		    ON pipeline_run_nodes (node_type, external_ref)
		    WHERE external_ref <> ''
	`).Error; err != nil {
		return err
	}
	// 补齐部署主机同名唯一约束（与 migrations/0080 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_deploy_hosts_name
		    ON deploy_hosts (name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐 DAG 流水线模板同名唯一约束（与 migrations/0081 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_templates_name
		    ON pipeline_templates (name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐 v2.0 Batch 2 项目组与成员唯一约束（与 migrations/0086 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_project_groups_name_active
		    ON project_groups (name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_project_group_members_group_user
		    ON project_group_members (project_group_id, user_id)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐 v2.0 Batch 3 平台加密业务 Secret 唯一约束（与 migrations/0087 等价，仅约束未软删记录）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_app_secrets_app_env_name
		    ON application_secrets (application_id, environment_id, secret_name)
		    WHERE deleted_at IS NULL
	`).Error; err != nil {
		return err
	}
	// 补齐外部 Git 溯源并发去重部分唯一索引（与 migrations/0090 等价，仅约束 external_git 非空 commit）
	if err := db.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS uk_deployment_records_external_git_commit
		    ON deployment_records (application_id, environment_id, git_commit_sha)
		    WHERE trigger_source = 'external_git' AND git_commit_sha <> ''
	`).Error; err != nil {
		return err
	}
	// 清理历史版本 AutoMigrate 依据模型声明的冗余非唯一索引（覆盖列与上面的
	// 部分唯一索引完全相同，保留会造成写放大）
	return db.Exec(`DROP INDEX IF EXISTS idx_app_build_configs_lookup`).Error
}

// SeedSystemRoles 启动时写入/回填内置角色（admin/ops/developer，is_system=true）：
//   - 角色不存在时创建（首次启动）
//   - 已存在时按「只增不减」UPSERT 回填：平台升级新增权限节点（如 deployment:canary）后，
//     存量内置角色自动补齐缺失权限，防止升级后默认角色权限缺失；
//     用户手工追加到内置角色的自定义权限不会被回收
//
// 幂等：权限已齐全时不产生任何写入，可随每次启动重复执行
func SeedSystemRoles(db *gorm.DB) error {
	seed := []model.Role{
		{Name: model.RoleAdmin, Description: "管理员（全部权限）", Permissions: model.StringList(model.BuiltinPermissions(model.RoleAdmin)), IsSystem: true},
		{Name: model.RoleOps, Description: "运维（部署/审批/环境，无用户与设置管理）", Permissions: model.StringList(model.BuiltinPermissions(model.RoleOps)), IsSystem: true},
		{Name: model.RoleDeveloper, Description: "开发（只读 + 基础操作）", Permissions: model.StringList(model.BuiltinPermissions(model.RoleDeveloper)), IsSystem: true},
		{Name: model.RoleQA, Description: "测试（控版发版/回滚/构建触发/日志查看）", Permissions: model.StringList(model.BuiltinPermissions(model.RoleQA)), IsSystem: true},
	}
	for i := range seed {
		var existing model.Role
		err := db.Where("name = ?", seed[i].Name).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := db.Create(&seed[i]).Error; err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		merged, changed := mergePermissions(existing.Permissions, seed[i].Permissions)
		if !changed {
			continue
		}
		if err := db.Model(&model.Role{}).Where("id = ?", existing.ID).
			Update("permissions", merged).Error; err != nil {
			return err
		}
	}
	return nil
}

// mergePermissions 权限并集合并：保留既有权限（含自定义），补齐缺失的内置权限
func mergePermissions(current model.StringList, builtin model.StringList) (model.StringList, bool) {
	set := make(map[string]struct{}, len(current)+len(builtin))
	out := make(model.StringList, 0, len(current)+len(builtin))
	for _, p := range current {
		if _, dup := set[p]; dup {
			continue
		}
		set[p] = struct{}{}
		out = append(out, p)
	}
	changed := false
	for _, p := range builtin {
		if _, dup := set[p]; dup {
			continue
		}
		set[p] = struct{}{}
		out = append(out, p)
		changed = true
	}
	return out, changed
}
