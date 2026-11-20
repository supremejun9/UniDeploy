package repository

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"gorm.io/gorm"
)

type ApplicationListFilter struct {
	Query        string
	Page         int
	PageSize     int
	CredentialID string
	// EnvironmentID / Namespace 按部署位置筛选：环境命中部署记录或接管 binding；
	// 命名空间对普通应用即应用名（须有部署记录），接管应用取 binding.namespace
	EnvironmentID string
	Namespace     string
	// MemberUserID 非 admin 用户的归属过滤：仅返回该用户参与（application_members 有记录）的应用；
	// 为空表示不过滤（admin 全量）
	MemberUserID string
}

type ApplicationListResult struct {
	Items    []model.Application `json:"items"`
	Total    int64               `json:"total"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
	// StatusCounts with_runtime 路径回填的全量健康计数（unknown 仅计入 Total）
	StatusCounts *ApplicationStatusCounts `json:"status_counts,omitempty"`
}

// ApplicationStatusCounts 列表页状态 Tab 计数：基于 q/环境/命名空间过滤后的全量应用
type ApplicationStatusCounts struct {
	Total     int64 `json:"total"`
	Healthy   int64 `json:"healthy"`
	Unhealthy int64 `json:"unhealthy"`
}

type ApplicationRepository struct {
	db *gorm.DB
}

func NewApplicationRepository(db *gorm.DB) *ApplicationRepository {
	return &ApplicationRepository{db: db}
}

func (r *ApplicationRepository) List(ctx context.Context, f ApplicationListFilter) (*ApplicationListResult, error) {
	f.Page = ClampPage(f.Page)
	f.PageSize = ClampPageSize(f.PageSize, 10, 100)
	query := r.db.WithContext(ctx).Model(&model.Application{})
	if f.Query != "" {
		like := "%" + f.Query + "%"
		query = query.Where("name ILIKE ? OR git_repo ILIKE ?", like, like)
	}
	if f.CredentialID != "" {
		query = query.Where("registry_credential_id = ?", f.CredentialID)
	}
	if f.EnvironmentID != "" {
		// 按部署环境筛选：普通应用看部署记录，接管应用看 binding
		query = query.Where(
			"EXISTS (SELECT 1 FROM deployment_records dr WHERE dr.application_id = applications.id AND dr.environment_id = ?) "+
				"OR (applications.takeover IS NOT NULL AND applications.takeover->>'status' = 'registered' AND applications.takeover->>'environment_id' = ?)",
			f.EnvironmentID, f.EnvironmentID,
		)
	}
	if f.Namespace != "" {
		// 按命名空间筛选：接管应用取 binding.namespace；普通应用命名空间取部署记录或 GitOps 绑定，且须实际部署过
		query = query.Where(
			"((applications.takeover IS NOT NULL AND applications.takeover->>'status' = 'registered' AND applications.takeover->>'namespace' = ?) "+
				"OR (applications.takeover IS NULL AND EXISTS (SELECT 1 FROM deployment_records dr WHERE dr.application_id = applications.id AND COALESCE(NULLIF(dr.namespace, ''), NULLIF(applications.gitops->>'namespace', ''), applications.name) = ?)))",
			f.Namespace, f.Namespace,
		)
	}
	if f.MemberUserID != "" {
		// 归属过滤：JOIN 成员表圈定用户参与的应用（成员表软删记录被排除）
		query = query.Joins(
			"JOIN application_members ON application_members.application_id = applications.id "+
				"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
			f.MemberUserID,
		)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.Application
	if err := query.
		Order("created_at DESC").
		Offset((f.Page - 1) * f.PageSize).
		Limit(f.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	if err := r.attachDeploymentLocations(ctx, items); err != nil {
		return nil, err
	}
	return &ApplicationListResult{Items: items, Total: total, Page: f.Page, PageSize: f.PageSize}, nil
}

// attachDeploymentLocations 为本页应用装配部署位置（环境+命名空间，多值）：
// 普通应用取部署记录去重环境（命名空间优先取部署记录，兼容旧应用名默认值），接管应用仅取 registered 状态的 binding
func (r *ApplicationRepository) attachDeploymentLocations(ctx context.Context, items []model.Application) error {
	if len(items) == 0 {
		return nil
	}
	envIDs := make([]string, 0)
	envSet := map[string]struct{}{}
	addEnv := func(id string) {
		if id == "" {
			return
		}
		if _, ok := envSet[id]; !ok {
			envSet[id] = struct{}{}
			envIDs = append(envIDs, id)
		}
	}
	type appEnv struct {
		ApplicationID string
		EnvironmentID string
		Namespace     string
	}
	deployed := make(map[string][]appEnv, len(items))
	nonTakeover := make([]string, 0, len(items))
	for i := range items {
		app := &items[i]
		if app.Takeover != nil {
			// 接管应用部署位置由 binding 决定，部署记录（GitOps 通道）不重复展开
			if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
				addEnv(app.Takeover.EnvironmentID)
			}
			continue
		}
		nonTakeover = append(nonTakeover, app.ID)
	}
	if len(nonTakeover) > 0 {
		var pairs []appEnv
		if err := r.db.WithContext(ctx).Table("deployment_records").
			Select("DISTINCT application_id, environment_id, namespace").
			Where("application_id IN ?", nonTakeover).
			Scan(&pairs).Error; err != nil {
			return err
		}
		for _, p := range pairs {
			deployed[p.ApplicationID] = append(deployed[p.ApplicationID], p)
			addEnv(p.EnvironmentID)
		}
		// 无部署记录的 GitOps 应用位置回退绑定环境（毕业转移应用详情页名称展示）
		for i := range items {
			app := &items[i]
			if app.Takeover == nil && len(deployed[app.ID]) == 0 && app.GitOps != nil {
				addEnv(app.GitOps.EnvironmentID)
			}
		}
	}
	envNames := map[string]string{}
	if len(envIDs) > 0 {
		// Unscoped：环境被软删后历史部署位置仍保留名称展示
		var envs []model.Environment
		if err := r.db.WithContext(ctx).Unscoped().Select("id", "name").Where("id IN ?", envIDs).Find(&envs).Error; err != nil {
			return err
		}
		for _, e := range envs {
			envNames[e.ID] = e.Name
		}
	}
	for i := range items {
		app := &items[i]
		var locs []model.DeploymentLocation
		if app.Takeover != nil {
			if app.Takeover.Status == model.TakeoverBindingStatusRegistered {
				locs = append(locs, model.DeploymentLocation{
					EnvironmentID:   app.Takeover.EnvironmentID,
					EnvironmentName: envNames[app.Takeover.EnvironmentID],
					Namespace:       app.Takeover.Namespace,
				})
			}
		} else {
			for _, location := range deployed[app.ID] {
				envID := location.EnvironmentID
				namespace := location.Namespace
				if namespace == "" {
					namespace = app.DeploymentNamespace()
				}
				locs = append(locs, model.DeploymentLocation{
					EnvironmentID:   envID,
					EnvironmentName: envNames[envID],
					Namespace:       namespace,
				})
			}
			// 无部署记录的 GitOps 应用（如接管毕业转移）：位置由绑定决定，
			// 否则详情页环境/命名空间回退显示裸 ID
			if len(locs) == 0 && app.GitOps != nil {
				locs = append(locs, model.DeploymentLocation{
					EnvironmentID:   app.GitOps.EnvironmentID,
					EnvironmentName: envNames[app.GitOps.EnvironmentID],
					Namespace:       app.GitOps.Namespace,
				})
			}
		}
		if len(locs) > 0 {
			app.DeploymentLocations = locs
		}
	}
	return nil
}

// AttachDeploymentLocationsByID 单应用装配部署位置（详情接口用），复用批量装配逻辑
func (r *ApplicationRepository) AttachDeploymentLocationsByID(ctx context.Context, app *model.Application) error {
	if app == nil {
		return nil
	}
	tmp := []model.Application{*app}
	if err := r.attachDeploymentLocations(ctx, tmp); err != nil {
		return err
	}
	*app = tmp[0]
	return nil
}

// DeploymentLocationOptions 应用部署位置筛选选项：环境下拉与命名空间下拉的数据源
type DeploymentLocationOptions struct {
	Environments []EnvironmentOption `json:"environments"`
	Namespaces   []string            `json:"namespaces"`
}

// EnvironmentOption 环境下拉选项
type EnvironmentOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ListDeploymentLocationOptions 返回去重后的部署位置筛选选项：
// 普通应用来自部署记录，接管应用来自 registered binding；已软删的环境/应用不参与。
// 归属过滤口径：非 admin 且 memberUserID 非空时，仅返回其成员应用的位置（空集可能，与 DeploymentListFilter.MemberUserID 对齐）；
// 接管 binding 分支同样按成员过滤——非成员应用的接管环境/命名空间不可见
func (r *ApplicationRepository) ListDeploymentLocationOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) (*DeploymentLocationOptions, error) {
	memberScoped := memberUserID != "" && !memberIsAdmin

	type envRow struct {
		ID   string
		Name string
	}
	var envRows []envRow
	// 环境选项 EXISTS 半连接：environments 小表驱动，避免 deployment_records 全量 DISTINCT 扫描
	envExists := "EXISTS (SELECT 1 FROM deployment_records d JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL WHERE d.environment_id = e.id"
	if memberScoped {
		envExists += " AND EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = d.application_id AND m.user_id = ? AND m.deleted_at IS NULL)"
	}
	envExists += ")"
	var envArgs []interface{}
	if memberScoped {
		envArgs = append(envArgs, memberUserID)
	}
	envQuery := r.db.WithContext(ctx).Table("environments e").
		Select("e.id, e.name").
		Where("e.deleted_at IS NULL AND ?", gorm.Expr(envExists, envArgs...)).
		Order("e.name").
		Scan(&envRows)
	if err := envQuery.Error; err != nil {
		return nil, err
	}
	var nsRows []struct{ Namespace string }
	nsQuery := r.db.WithContext(ctx).Table("applications a").
		Select("DISTINCT COALESCE(NULLIF(d.namespace, ''), NULLIF(a.gitops->>'namespace', ''), a.name) AS namespace").
		Joins("JOIN deployment_records d ON d.application_id = a.id").
		Where("a.deleted_at IS NULL AND a.takeover IS NULL")
	if memberScoped {
		nsQuery = nsQuery.Where("EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = a.id AND m.user_id = ? AND m.deleted_at IS NULL)", memberUserID)
	}
	if err := nsQuery.
		Order("namespace").
		Scan(&nsRows).Error; err != nil {
		return nil, err
	}
	// 接管应用的部署位置来自 binding（registered 状态）；member 视角下非成员应用的接管位置一并排除
	var boundApps []model.Application
	boundQuery := r.db.WithContext(ctx).Select("id", "name", "takeover").
		Where("takeover IS NOT NULL AND deleted_at IS NULL")
	if memberScoped {
		boundQuery = boundQuery.Where(
			"EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = applications.id AND m.user_id = ? AND m.deleted_at IS NULL)",
			memberUserID,
		)
	}
	if err := boundQuery.Find(&boundApps).Error; err != nil {
		return nil, err
	}
	envSeen := map[string]struct{}{}
	nsSeen := map[string]struct{}{}
	out := &DeploymentLocationOptions{
		Environments: make([]EnvironmentOption, 0, len(envRows)),
		Namespaces:   make([]string, 0, len(nsRows)),
	}
	for _, e := range envRows {
		envSeen[e.ID] = struct{}{}
		out.Environments = append(out.Environments, EnvironmentOption{ID: e.ID, Name: e.Name})
	}
	for _, ns := range nsRows {
		if ns.Namespace == "" {
			continue
		}
		nsSeen[ns.Namespace] = struct{}{}
		out.Namespaces = append(out.Namespaces, ns.Namespace)
	}
	boundEnvIDs := make([]string, 0)
	for _, app := range boundApps {
		b := app.Takeover
		if b == nil || b.Status != model.TakeoverBindingStatusRegistered {
			continue
		}
		boundEnvIDs = append(boundEnvIDs, b.EnvironmentID)
		if b.Namespace != "" {
			nsSeen[b.Namespace] = struct{}{}
			out.Namespaces = append(out.Namespaces, b.Namespace)
		}
	}
	// 接管环境可能没有任何部署记录，需单独补齐（过滤软删环境）
	boundEnvIDs = dedupeNew(boundEnvIDs, envSeen)
	if len(boundEnvIDs) > 0 {
		var envs []model.Environment
		if err := r.db.WithContext(ctx).Select("id", "name").
			Where("id IN ? AND deleted_at IS NULL", boundEnvIDs).Find(&envs).Error; err != nil {
			return nil, err
		}
		for _, e := range envs {
			out.Environments = append(out.Environments, EnvironmentOption{ID: e.ID, Name: e.Name})
		}
	}
	sort.Slice(out.Environments, func(i, j int) bool { return out.Environments[i].Name < out.Environments[j].Name })
	sort.Strings(out.Namespaces)
	return out, nil
}

// dedupeNew 返回 ids 中未出现在 seen 里的去重子集，并把它们标记进 seen
func dedupeNew(ids []string, seen map[string]struct{}) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// FindRegisteredTakeoverByEnvironment 列出接管绑定落在该环境的未软删应用（环境删除前置校验）
func (r *ApplicationRepository) FindRegisteredTakeoverByEnvironment(ctx context.Context, environmentID string) ([]model.Application, error) {
	var apps []model.Application
	err := r.db.WithContext(ctx).
		Where("takeover IS NOT NULL AND takeover->>'status' = 'registered' AND takeover->>'environment_id' = ?", environmentID).
		Find(&apps).Error
	return apps, err
}

// CountRegisteredTakeoverByEnvironmentIDs 批量统计环境上 registered 接管绑定数
// （环境列表装配 counts 用，按 binding 的 environment_id 分组聚合）
func (r *ApplicationRepository) CountRegisteredTakeoverByEnvironmentIDs(ctx context.Context, environmentIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(environmentIDs))
	if len(environmentIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		EnvironmentID string
		N             int64
	}
	if err := r.db.WithContext(ctx).Model(&model.Application{}).
		Select("takeover->>'environment_id' AS environment_id, COUNT(*) AS n").
		Where("takeover->>'status' = 'registered' AND takeover->>'environment_id' IN ?", environmentIDs).
		Group("takeover->>'environment_id'").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.EnvironmentID] = row.N
	}
	return out, nil
}

func (r *ApplicationRepository) FindByID(ctx context.Context, id string) (*model.Application, error) {
	var app model.Application
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&app).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApplicationNotFound
		}
		return nil, err
	}
	return &app, nil
}

// ApplicationOption 应用下拉选项（批次 3.8）：仅 id+name，避免详情页下拉
// 拉全量 Application（gitops/takeover JSONB 大字段）
type ApplicationOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ListOptions 应用选项列表（批次 3.8）：单请求返回，应用数超 1000 时仅返回前
// 1000 条，前端对已返回条目做本地过滤，超出部分不可达（既定取舍），
// 归属过滤与 List 同口径（R01）
func (r *ApplicationRepository) ListOptions(ctx context.Context, memberUserID string, memberIsAdmin bool) ([]ApplicationOption, error) {
	query := r.db.WithContext(ctx).Model(&model.Application{}).
		// 列带表前缀：JOIN application_members（同样有 id 列）时避免 PostgreSQL 歧义列报错
		Select("applications.id", "applications.name")
	if !memberIsAdmin {
		query = query.Joins(
			"JOIN application_members ON application_members.application_id = applications.id "+
				"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
			memberUserID,
		)
	}
	var out []ApplicationOption
	err := query.Order("applications.name ASC").Limit(1000).Scan(&out).Error
	return out, err
}

// FindByName 按应用名定位（DAG 部署节点按 config.app_name 解析目标应用；
// name 有软删感知唯一索引 idx_applications_name 兜底不重名）
func (r *ApplicationRepository) FindByName(ctx context.Context, name string) (*model.Application, error) {
	var app model.Application
	if err := r.db.WithContext(ctx).Where("name = ?", name).First(&app).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, model.ErrApplicationNotFound
		}
		return nil, err
	}
	return &app, nil
}

func (r *ApplicationRepository) Create(ctx context.Context, app *model.Application) error {
	return r.db.WithContext(ctx).Create(app).Error
}

func (r *ApplicationRepository) Update(ctx context.Context, app *model.Application) error {
	return r.db.WithContext(ctx).Model(app).
		Select("name", "git_repo", "dockerfile_path", "dockerfile_source", "build_template_id", "build_template_params", "dockerfile_inline", "default_replicas", "cpu_limit", "memory_limit", "registry_type", "registry_url", "registry_project", "registry_credential_id", "updated_at").
		Updates(app).Error
}

// UpdateDeploymentConfigSnapshot 持久化部署配置快照并同步派生三列
// (default_replicas/cpu_limit/memory_limit 保持与快照一致,作展示回退与部署默认值)。
// 通过 Select 指定列走 schema 序列化(jsonb),零值列也会写入。
// 不更新 updated_at:后台周期全量刷新不应失真应用最近更新时间。
func (r *ApplicationRepository) UpdateDeploymentConfigSnapshot(ctx context.Context, id string, cfg *model.ApplicationDeploymentConfig) error {
	cols := []string{"deployment_config_snapshot", "deployment_config_synced_at", "default_replicas", "cpu_limit", "memory_limit"}
	app := &model.Application{
		ID:                       id,
		DeploymentConfigSnapshot: cfg,
	}
	if cfg != nil {
		now := time.Now()
		app.DeploymentConfigSyncedAt = &now
		app.DefaultReplicas = cfg.Replicas
		// 空 Containers 时保留旧 limits(当前调用链 readDeploymentConfig 保证非空,防御分支)
		if len(cfg.Containers) > 0 {
			app.CPULimit = cfg.Containers[0].CPULimit
			app.MemoryLimit = cfg.Containers[0].MemoryLimit
		}
	} else {
		// cfg==nil 表示清空快照:两列写 NULL,派生三列不动
		cols = cols[:2]
		app.DeploymentConfigSyncedAt = nil
	}
	return r.db.WithContext(ctx).Model(app).
		Select(cols).
		Updates(app).Error
}

// CountByCredential 统计关联了指定凭证的应用数量
func (r *ApplicationRepository) CountByCredential(ctx context.Context, credentialID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.Application{}).
		Where("registry_credential_id = ?", credentialID).
		Count(&n).Error
	return n, err
}

func (r *ApplicationRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&model.Application{}, "id = ?", id).Error
}

func (r *ApplicationRepository) ExistsByName(ctx context.Context, name string, excludeID string) (bool, error) {
	var n int64
	query := r.db.WithContext(ctx).Model(&model.Application{}).Where("name = ?", name)
	if excludeID != "" {
		query = query.Where("id <> ?", excludeID)
	}
	err := query.Count(&n).Error
	return n > 0, err
}

// FindActiveByNames 按名称批量取未软删应用（接管扫描的平台占用校验用）
func (r *ApplicationRepository) FindActiveByNames(ctx context.Context, names []string) ([]model.Application, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var apps []model.Application
	if err := r.db.WithContext(ctx).Where("name IN ?", names).Find(&apps).Error; err != nil {
		return nil, err
	}
	return apps, nil
}

// ListAllApplications 返回全部应用（Git Webhook 按仓库 URL 匹配用，数量有限）
func (r *ApplicationRepository) ListAllApplications(ctx context.Context) ([]model.Application, error) {
	var apps []model.Application
	if err := r.db.WithContext(ctx).Find(&apps).Error; err != nil {
		return nil, err
	}
	return apps, nil
}

// CreateWithOwner reserves the unique application name before external initialization.
// Git failures roll back both application and membership; retries reuse valid existing values.
func (r *ApplicationRepository) CreateWithOwner(ctx context.Context, app *model.Application, ownerID string, initialize func() error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(app).Error; err != nil {
			return err
		}
		if err := tx.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: ownerID, Role: model.AppMemberRoleOwner}).Error; err != nil {
			return err
		}
		if initialize != nil {
			if err := initialize(); err != nil {
				return err
			}
			return tx.Save(app).Error
		}
		return nil
	})
}
