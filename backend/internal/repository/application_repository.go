package repository

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

type ApplicationListFilter struct {
	Query         string
	Page          int
	PageSize      int
	CredentialID  string
	EnvironmentID string
	Namespace     string
	// ProjectID 按项目/业务组筛选：空=不限；"unassigned"=未分组(project_id IS NULL)；UUID=指定项目组
	ProjectID string
	// MemberUserID 非 admin 用户的归属过滤：仅返回该用户直属或项目组继承参与的应用；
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
	db         *gorm.DB
	tableCache sync.Map
}

func NewApplicationRepository(db *gorm.DB) *ApplicationRepository {
	return &ApplicationRepository{db: db}
}

// DB 返回底层数据库连接，供同包外组合查询复用。
func (r *ApplicationRepository) DB() *gorm.DB { return r.db }

func (r *ApplicationRepository) hasTable(db *gorm.DB, modelPtr any, name string) bool {
	if v, ok := r.tableCache.Load(name); ok {
		return v.(bool)
	}
	exists := db.Migrator().HasTable(modelPtr)
	r.tableCache.Store(name, exists)
	return exists
}

// v2.0 唯一事实源：application_gitops_bindings 为权威部署环境绑定；
// 尚未登记绑定但留有历史部署记录的环境作为只读历史位置补充展示（排除已有活跃绑定的环境避免重复）。
const applicationLocationsSQL = `
	SELECT b.environment_id::text AS environment_id,
	       COALESCE(NULLIF(b.namespace, ''), applications.name) AS namespace
	FROM application_gitops_bindings b
	WHERE b.application_id = applications.id AND b.deleted_at IS NULL
	UNION ALL
	SELECT DISTINCT dr.environment_id::text,
	       COALESCE(NULLIF(dr.namespace, ''), applications.name)
	FROM deployment_records dr
	WHERE dr.application_id = applications.id
	  AND NOT EXISTS (
	      SELECT 1 FROM application_gitops_bindings b
	      WHERE b.application_id = applications.id
	        AND b.environment_id::text = dr.environment_id::text
	        AND b.deleted_at IS NULL
	  )
`

const applicationLocationsJoin = "CROSS JOIN LATERAL (" + applicationLocationsSQL + ") AS loc"

func (r *ApplicationRepository) List(ctx context.Context, f ApplicationListFilter) (*ApplicationListResult, error) {
	f.Page = ClampPage(f.Page)
	f.PageSize = ClampPageSize(f.PageSize, 10, 100)
	query := r.db.WithContext(ctx).Model(&model.Application{})
	if f.Query != "" {
		like := "%" + f.Query + "%"
		query = query.Where("applications.name ILIKE ? OR applications.git_repo ILIKE ?", like, like)
	}
	if f.CredentialID != "" {
		query = query.Where("registry_credential_id = ?", f.CredentialID)
	}
	if f.ProjectID == "unassigned" {
		query = query.Where("applications.project_id IS NULL")
	} else if f.ProjectID != "" {
		query = query.Where("applications.project_id = ?", f.ProjectID)
	}
	if f.EnvironmentID != "" || f.Namespace != "" {
		locations := r.db.Table("(" + applicationLocationsSQL + ") AS loc").Select("1").Where("loc.environment_id <> ''")
		if f.EnvironmentID != "" {
			locations = locations.Where("loc.environment_id = ?", f.EnvironmentID)
		}
		if f.Namespace != "" {
			locations = locations.Where("loc.namespace = ?", f.Namespace)
		}
		query = query.Where("EXISTS (?)", locations)
	}
	if f.MemberUserID != "" {
		// 归属过滤：合并应用直属成员与所属活跃项目组成员
		if r.hasProjectGroupTables(r.db.WithContext(ctx)) {
			query = query.Where(
				"(EXISTS (SELECT 1 FROM application_members am WHERE am.application_id = applications.id AND am.user_id = ? AND am.deleted_at IS NULL) "+
					"OR (applications.project_id IS NOT NULL AND EXISTS ("+
					"SELECT 1 FROM project_group_members pgm "+
					"JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL "+
					"WHERE pgm.project_group_id = applications.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL)))",
				f.MemberUserID, f.MemberUserID,
			)
		} else {
			query = query.Joins(
				"JOIN application_members ON application_members.application_id = applications.id "+
					"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
				f.MemberUserID,
			)
		}
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, err
	}
	var items []model.Application
	if err := query.
		Order("applications.created_at DESC, applications.id DESC").
		Offset((f.Page - 1) * f.PageSize).
		Limit(f.PageSize).
		Find(&items).Error; err != nil {
		return nil, err
	}
	if err := r.attachDeploymentLocations(ctx, items); err != nil {
		return nil, err
	}
	if err := r.AttachProjectNames(ctx, items); err != nil {
		return nil, err
	}
	return &ApplicationListResult{Items: items, Total: total, Page: f.Page, PageSize: f.PageSize}, nil
}

func (r *ApplicationRepository) hasProjectGroupTables(db *gorm.DB) bool {
	return r.hasTable(db, &model.ProjectGroup{}, "project_groups") &&
		r.hasTable(db, &model.ProjectGroupMember{}, "project_group_members")
}

// AttachProjectNames 批量为应用列表装配所属项目组名称（单次 IN 查询，零 N+1）。
func (r *ApplicationRepository) AttachProjectNames(ctx context.Context, items []model.Application) error {
	if len(items) == 0 || !r.hasProjectGroupTables(r.db.WithContext(ctx)) {
		return nil
	}
	idSet := make(map[string]struct{}, len(items))
	ids := make([]string, 0, len(items))
	for i := range items {
		items[i].ProjectName = ""
		if items[i].ProjectID != nil && *items[i].ProjectID != "" {
			pid := *items[i].ProjectID
			if _, ok := idSet[pid]; !ok {
				idSet[pid] = struct{}{}
				ids = append(ids, pid)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var groups []struct {
		ID   string `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := r.db.WithContext(ctx).Model(&model.ProjectGroup{}).
		Select("id::text AS id, name").
		Where("id IN ?", ids).
		Scan(&groups).Error; err != nil {
		return err
	}
	nameByID := make(map[string]string, len(groups))
	for _, g := range groups {
		nameByID[g.ID] = g.Name
	}
	for i := range items {
		if items[i].ProjectID != nil {
			items[i].ProjectName = nameByID[*items[i].ProjectID]
		}
	}
	return nil
}

// AttachProjectNameByID 单应用装配所属项目组名称。
func (r *ApplicationRepository) AttachProjectNameByID(ctx context.Context, app *model.Application) error {
	if app == nil {
		return nil
	}
	tmp := []model.Application{*app}
	if err := r.AttachProjectNames(ctx, tmp); err != nil {
		return err
	}
	app.ProjectName = tmp[0].ProjectName
	return nil
}

// AppEnvLatestDeployment 应用在单个环境的最近部署记录摘要（供多环境版本矩阵批量装配用）。
type AppEnvLatestDeployment struct {
	ApplicationID    string
	EnvironmentID    string
	DeploymentID     string
	ImageTag         string
	ImageDigest      string
	DeploymentStatus string
	DeployedAt       time.Time
}

// LatestDeploymentsByAppAndEnv 批量查询一批应用在每个环境的最新部署摘要（单次 DISTINCT ON，零 N+1）。
func (r *ApplicationRepository) LatestDeploymentsByAppAndEnv(ctx context.Context, appIDs []string) (map[string]AppEnvLatestDeployment, error) {
	out := make(map[string]AppEnvLatestDeployment)
	if len(appIDs) == 0 {
		return out, nil
	}
	db := r.db.WithContext(ctx)
	if !r.hasTable(db, &model.DeploymentRecord{}, "deployment_records") {
		return out, nil
	}
	var rows []struct {
		ApplicationID    string    `gorm:"column:application_id"`
		EnvironmentID    string    `gorm:"column:environment_id"`
		DeploymentID     string    `gorm:"column:deployment_id"`
		ImageTag         string    `gorm:"column:image_tag"`
		ImageDigest      string    `gorm:"column:image_digest"`
		DeploymentStatus string    `gorm:"column:deployment_status"`
		DeployedAt       time.Time `gorm:"column:deployed_at"`
	}
	err := db.Raw(`
		SELECT DISTINCT ON (d.application_id, d.environment_id)
			d.application_id::text AS application_id,
			d.environment_id::text AS environment_id,
			d.id::text AS deployment_id,
			COALESCE(d.image_tag, '') AS image_tag,
			COALESCE(d.image_digest, '') AS image_digest,
			d.status AS deployment_status,
			COALESCE(d.finished_at, d.created_at) AS deployed_at
		FROM deployment_records d
		WHERE d.application_id IN ?
		  AND COALESCE(d.trigger_source, '') <> 'external_git'
		  AND COALESCE(d.change_type, '') <> 'scale'
		ORDER BY d.application_id, d.environment_id, COALESCE(d.finished_at, d.created_at) DESC, d.id DESC
	`, appIDs).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ApplicationID+"|"+row.EnvironmentID] = AppEnvLatestDeployment{
			ApplicationID:    row.ApplicationID,
			EnvironmentID:    row.EnvironmentID,
			DeploymentID:     row.DeploymentID,
			ImageTag:         row.ImageTag,
			ImageDigest:      row.ImageDigest,
			DeploymentStatus: row.DeploymentStatus,
			DeployedAt:       row.DeployedAt,
		}
	}
	return out, nil
}

func (r *ApplicationRepository) attachDeploymentLocations(ctx context.Context, items []model.Application) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	byID := make(map[string]*model.Application, len(items))
	for i := range items {
		app := &items[i]
		ids = append(ids, app.ID)
		byID[app.ID] = app
		app.DeploymentLocations = nil
	}
	var rows []struct {
		ApplicationID string
		model.DeploymentLocation
	}
	// 历史展示保留已软删环境的名称，只有下拉选项排除它们；仅 host 型环境显式返回 env_type='host'，保持默认 gitops 兼容
	if err := r.db.WithContext(ctx).Model(&model.Application{}).
		Select("applications.id AS application_id, loc.environment_id, COALESCE(e.name, '') AS environment_name, COALESCE(e.is_production, false) AS is_production, CASE WHEN e.env_type = 'host' THEN 'host' ELSE '' END AS env_type, loc.namespace").
		Joins(applicationLocationsJoin).
		Joins("LEFT JOIN environments e ON e.id::text = loc.environment_id").
		Where("applications.id IN ? AND loc.environment_id <> ''", ids).
		Order("COALESCE(e.sort_order, 0) ASC, environment_name ASC, loc.environment_id ASC, loc.namespace ASC").
		Scan(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		app := byID[row.ApplicationID]
		app.DeploymentLocations = append(app.DeploymentLocations, row.DeploymentLocation)
	}
	return nil
}

// extractTagFromImageRef 从完整镜像引用（如 harbor.local/team/app:v1.2.0 或 nginx:1.27-alpine）提取展示用版本标签
func extractTagFromImageRef(ref string) string {
	s := strings.TrimSpace(ref)
	if s == "" {
		return ""
	}
	// 剥离 @sha256:... 摘要后再找最后一个冒号（仅当冒号位于最后一个 '/' 之后才是 tag，避免误切 registry 端口）
	if at := strings.Index(s, "@"); at > 0 {
		s = s[:at]
	}
	if colon := strings.LastIndex(s, ":"); colon > strings.LastIndex(s, "/") && colon+1 < len(s) {
		return s[colon+1:]
	}
	return s
}

// AttachLatestDeployments 批量为当前页应用装配最近一次成功发布摘要（单次 DISTINCT ON，零 N+1）：
// 同时兼顾 K8s ArgoCD 部署记录（deployment_records）与 Docker 主机 SSH 流水线部署（pipeline_run_nodes），
// 两者并存时取发布时间更新的一条。
func (r *ApplicationRepository) AttachLatestDeployments(ctx context.Context, items []model.Application) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	byID := make(map[string]*model.Application, len(items))
	for i := range items {
		app := &items[i]
		ids = append(ids, app.ID)
		byID[app.ID] = app
		app.LatestDeployment = nil
	}

	db := r.db.WithContext(ctx)
	if r.hasTable(db, &model.DeploymentRecord{}, "deployment_records") {
		var rows []struct {
			ApplicationID   string    `gorm:"column:application_id"`
			ID              string    `gorm:"column:id"`
			ImageTag        string    `gorm:"column:image_tag"`
			EnvironmentID   string    `gorm:"column:environment_id"`
			EnvironmentName string    `gorm:"column:environment_name"`
			DeployedBy      string    `gorm:"column:deployed_by"`
			DeployedAt      time.Time `gorm:"column:deployed_at"`
		}
		err := db.Raw(`
			SELECT DISTINCT ON (d.application_id)
				d.application_id::text AS application_id,
				d.id::text AS id,
				d.image_tag,
				d.environment_id::text AS environment_id,
				COALESCE(e.name, '') AS environment_name,
				COALESCE(d.operator, '') AS deployed_by,
				COALESCE(d.finished_at, d.created_at) AS deployed_at
			FROM deployment_records d
			LEFT JOIN environments e ON e.id = d.environment_id
			WHERE d.application_id IN ? AND d.status = 'success' AND d.image_tag <> ''
			ORDER BY d.application_id, COALESCE(d.finished_at, d.created_at) DESC, d.id DESC
		`, ids).Scan(&rows).Error
		if err != nil {
			return err
		}
		for _, row := range rows {
			if app, ok := byID[row.ApplicationID]; ok {
				app.LatestDeployment = &model.ApplicationLatestDeployment{
					ID:              row.ID,
					ImageTag:        row.ImageTag,
					EnvironmentID:   row.EnvironmentID,
					EnvironmentName: row.EnvironmentName,
					DeployedBy:      row.DeployedBy,
					DeployedAt:      row.DeployedAt,
					Source:          "deployment",
				}
			}
		}
	}

	// Docker 主机应用通过 DAG ssh_deploy 节点完成发布（不写 deployment_records），
	// 补充查最近一次成功的 ssh_deploy 节点产出，保证非 K8s 应用同样展示当前版本与发布时间。
	if r.hasTable(db, &model.Pipeline{}, "pipelines") &&
		r.hasTable(db, &model.PipelineRun{}, "pipeline_runs") &&
		r.hasTable(db, &model.PipelineRunNode{}, "pipeline_run_nodes") {
		var sshRows []struct {
			ApplicationID   string    `gorm:"column:application_id"`
			RunID           string    `gorm:"column:run_id"`
			DeployImage     string    `gorm:"column:deploy_image"`
			ConfigImage     string    `gorm:"column:config_image"`
			ParamTag        string    `gorm:"column:param_tag"`
			EnvironmentID   string    `gorm:"column:environment_id"`
			EnvironmentName string    `gorm:"column:environment_name"`
			TriggeredBy     string    `gorm:"column:triggered_by"`
			DeployedAt      time.Time `gorm:"column:deployed_at"`
		}
		err := db.Raw(`
			SELECT DISTINCT ON (p.application_id)
				p.application_id::text AS application_id,
				pr.id::text AS run_id,
				COALESCE(rn.outputs->>'DEPLOY_IMAGE', '') AS deploy_image,
				COALESCE(rn.config_snapshot->>'image', '') AS config_image,
				COALESCE(pr.parameters->>'TAG', '') AS param_tag,
				COALESCE(p.environment_id::text, '') AS environment_id,
				COALESCE(e.name, '') AS environment_name,
				COALESCE(pr.triggered_by, '') AS triggered_by,
				COALESCE(rn.finished_at, pr.finished_at, pr.created_at) AS deployed_at
			FROM pipeline_run_nodes rn
			JOIN pipeline_runs pr ON pr.id = rn.run_id
			JOIN pipelines p ON p.id = pr.pipeline_id AND p.deleted_at IS NULL
			LEFT JOIN environments e ON e.id = p.environment_id
			WHERE p.application_id IN ? AND rn.node_type = 'ssh_deploy' AND rn.status = 'success'
			ORDER BY p.application_id, COALESCE(rn.finished_at, pr.finished_at, pr.created_at) DESC, rn.id DESC
		`, ids).Scan(&sshRows).Error
		if err != nil {
			return err
		}
		for _, row := range sshRows {
			app, ok := byID[row.ApplicationID]
			if !ok {
				continue
			}
			tag := extractTagFromImageRef(row.DeployImage)
			if tag == "" && !strings.Contains(row.ConfigImage, "${") {
				tag = extractTagFromImageRef(row.ConfigImage)
			}
			if tag == "" {
				tag = strings.TrimSpace(row.ParamTag)
			}
			if tag == "" {
				continue
			}
			if app.LatestDeployment == nil || row.DeployedAt.After(app.LatestDeployment.DeployedAt) {
				app.LatestDeployment = &model.ApplicationLatestDeployment{
					ID:              row.RunID,
					ImageTag:        tag,
					EnvironmentID:   row.EnvironmentID,
					EnvironmentName: row.EnvironmentName,
					DeployedBy:      row.TriggeredBy,
					DeployedAt:      row.DeployedAt,
					Source:          "pipeline",
				}
			}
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
	// IsProduction 生产标记：筛选下拉据此给生产环境加红色语义
	IsProduction bool `json:"is_production"`
}

func (r *ApplicationRepository) ListDeploymentLocationOptions(ctx context.Context, memberUserID string, memberIsAdmin bool, environmentID string) (*DeploymentLocationOptions, error) {
	query := r.db.WithContext(ctx).Model(&model.Application{}).
		Select("DISTINCT e.id, e.name, e.is_production, COALESCE(e.sort_order, 0) AS sort_order, loc.namespace").
		Joins(applicationLocationsJoin).
		Joins("JOIN environments e ON e.id::text = loc.environment_id AND e.deleted_at IS NULL")
	if memberUserID != "" && !memberIsAdmin {
		if r.hasProjectGroupTables(r.db.WithContext(ctx)) {
			query = query.Where(
				"(EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = applications.id AND m.user_id = ? AND m.deleted_at IS NULL) "+
					"OR (applications.project_id IS NOT NULL AND EXISTS ("+
					"SELECT 1 FROM project_group_members pgm "+
					"JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL "+
					"WHERE pgm.project_group_id = applications.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL)))",
				memberUserID, memberUserID,
			)
		} else {
			query = query.Where("EXISTS (SELECT 1 FROM application_members m WHERE m.application_id = applications.id AND m.user_id = ? AND m.deleted_at IS NULL)", memberUserID)
		}
	}
	var rows []struct {
		EnvironmentOption
		SortOrder int
		Namespace string
	}
	if err := query.Order("sort_order ASC, e.name ASC, e.id ASC, loc.namespace ASC").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := &DeploymentLocationOptions{Environments: []EnvironmentOption{}, Namespaces: []string{}}
	envSeen, nsSeen := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		if !envSeen[row.ID] {
			envSeen[row.ID] = true
			out.Environments = append(out.Environments, row.EnvironmentOption)
		}
		// 环境下拉始终返回全量，保证选中某环境后仍可直接切到其他环境；
		// 仅命名空间按 environment_id 级联过滤
		if environmentID != "" && row.ID != environmentID {
			continue
		}
		if row.Namespace != "" && !nsSeen[row.Namespace] {
			nsSeen[row.Namespace] = true
			out.Namespaces = append(out.Namespaces, row.Namespace)
		}
	}
	sort.Strings(out.Namespaces)
	return out, nil
}

// FindRegisteredTakeoverByEnvironment 列出存量导入（origin='imported'）落在该环境的未软删应用（环境删除前置校验）
func (r *ApplicationRepository) FindRegisteredTakeoverByEnvironment(ctx context.Context, environmentID string) ([]model.Application, error) {
	var apps []model.Application
	err := r.db.WithContext(ctx).
		Where("id IN (SELECT application_id FROM application_gitops_bindings WHERE environment_id = ? AND origin = ? AND deleted_at IS NULL)", environmentID, model.GitOpsOriginImported).
		Find(&apps).Error
	return apps, err
}

// FindGitOpsByEnvironment 列出 GitOps 绑定落在该环境的未软删应用（环境删除前置校验）
func (r *ApplicationRepository) FindGitOpsByEnvironment(ctx context.Context, environmentID string) ([]model.Application, error) {
	var apps []model.Application
	err := r.db.WithContext(ctx).
		Where("id IN (SELECT application_id FROM application_gitops_bindings WHERE environment_id = ? AND deleted_at IS NULL)", environmentID).
		Find(&apps).Error
	return apps, err
}

// CountRegisteredTakeoverByEnvironmentIDs 批量统计环境上存量导入绑定数（origin='imported'）
func (r *ApplicationRepository) CountRegisteredTakeoverByEnvironmentIDs(ctx context.Context, environmentIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(environmentIDs))
	if len(environmentIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		EnvironmentID string
		N             int64
	}
	if err := r.db.WithContext(ctx).
		Table("application_gitops_bindings b").
		Select("b.environment_id::text AS environment_id, COUNT(*) AS n").
		Joins("JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL").
		Where("b.deleted_at IS NULL AND b.origin = ? AND b.environment_id IN ?", model.GitOpsOriginImported, environmentIDs).
		Group("b.environment_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.EnvironmentID] = row.N
	}
	return out, nil
}

// CountAssociatedByEnvironmentIDs 批量统计与指定环境存在关联的未删除应用数
// （覆盖 application_gitops_bindings、部署记录、按环境构建配置与流水线）
func (r *ApplicationRepository) CountAssociatedByEnvironmentIDs(ctx context.Context, environmentIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(environmentIDs))
	if len(environmentIDs) == 0 {
		return out, nil
	}
	db := r.db.WithContext(ctx)
	unions := []string{
		`SELECT d.environment_id::text AS environment_id, d.application_id
		 FROM deployment_records d
		 JOIN applications a ON a.id = d.application_id AND a.deleted_at IS NULL
		 WHERE d.environment_id IN ?`,
	}
	args := []any{environmentIDs}
	if r.hasTable(db, &model.ApplicationGitOpsBinding{}, "application_gitops_bindings") {
		unions = append(unions,
			`SELECT b.environment_id::text AS environment_id, b.application_id
			 FROM application_gitops_bindings b
			 JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL
			 WHERE b.deleted_at IS NULL AND b.environment_id IN ?`)
		args = append(args, environmentIDs)
	}
	if r.hasTable(db, &model.ApplicationBuildConfig{}, "application_build_configs") {
		unions = append(unions,
			`SELECT bc.environment_id::text AS environment_id, bc.application_id
			 FROM application_build_configs bc
			 JOIN applications a ON a.id = bc.application_id AND a.deleted_at IS NULL
			 WHERE bc.deleted_at IS NULL AND bc.environment_id IN ?`)
		args = append(args, environmentIDs)
	}
	if r.hasTable(db, &model.Pipeline{}, "pipelines") {
		unions = append(unions,
			`SELECT p.environment_id::text AS environment_id, p.application_id
			 FROM pipelines p
			 JOIN applications a ON a.id = p.application_id AND a.deleted_at IS NULL
			 WHERE p.deleted_at IS NULL AND p.environment_id IN ?`)
		args = append(args, environmentIDs)
	}
	sql := "SELECT environment_id, COUNT(DISTINCT application_id) AS n FROM (" +
		strings.Join(unions, " UNION ") +
		") t GROUP BY environment_id"
	var rows []struct {
		EnvironmentID string
		N             int64
	}
	if err := db.Raw(sql, args...).Scan(&rows).Error; err != nil {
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

// FindByIDs 批量按 ID 查询未软删应用，消除按绑定行逐条 FindByID 的 N+1 查询。
func (r *ApplicationRepository) FindByIDs(ctx context.Context, ids []string) (map[string]*model.Application, error) {
	out := make(map[string]*model.Application, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var apps []model.Application
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&apps).Error; err != nil {
		return nil, err
	}
	for i := range apps {
		out[apps[i].ID] = &apps[i]
	}
	return out, nil
}

// DeleteSecretsByAppAndEnv 单环境解绑时软删该 (application_id, environment_id) 下的业务 Secret 记录。
func (r *ApplicationRepository) DeleteSecretsByAppAndEnv(ctx context.Context, appID, envID string) error {
	if appID == "" || envID == "" {
		return nil
	}
	db := r.db.WithContext(ctx)
	if !r.hasTable(db, &model.ApplicationSecret{}, "application_secrets") {
		return nil
	}
	return db.Where("application_id = ? AND environment_id = ?", appID, envID).Delete(&model.ApplicationSecret{}).Error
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
		if r.hasProjectGroupTables(r.db.WithContext(ctx)) {
			query = query.Where(
				"(EXISTS (SELECT 1 FROM application_members am WHERE am.application_id = applications.id AND am.user_id = ? AND am.deleted_at IS NULL) "+
					"OR (applications.project_id IS NOT NULL AND EXISTS ("+
					"SELECT 1 FROM project_group_members pgm "+
					"JOIN project_groups pg ON pg.id = pgm.project_group_id AND pg.deleted_at IS NULL "+
					"WHERE pgm.project_group_id = applications.project_id AND pgm.user_id = ? AND pgm.deleted_at IS NULL)))",
				memberUserID, memberUserID,
			)
		} else {
			query = query.Joins(
				"JOIN application_members ON application_members.application_id = applications.id "+
					"AND application_members.user_id = ? AND application_members.deleted_at IS NULL",
				memberUserID,
			)
		}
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

func (r *ApplicationRepository) Update(ctx context.Context, app *model.Application, until time.Time) error {
	res := r.db.WithContext(ctx).Model(app).
		Where("external_write_until = ? AND external_write_until > clock_timestamp()", until).
		Select("name", "git_repo", "project_id", "dockerfile_path", "dockerfile_source", "build_template_id", "build_template_version", "build_template_params", "dockerfile_inline", "registry_type", "registry_url", "registry_project", "registry_credential_id", "updated_at").
		Updates(app)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errx.Conflict("应用配置保存权已变化，请重新加载后再保存")
	}
	return nil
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
		if len(cfg.Containers) > 0 {
			app.CPULimit = cfg.Containers[0].CPULimit
			app.MemoryLimit = cfg.Containers[0].MemoryLimit
			if cfg.Containers[0].CPURequest != "" {
				app.CPURequest = cfg.Containers[0].CPURequest
				cols = append(cols, "cpu_request")
			}
			if cfg.Containers[0].MemoryRequest != "" {
				app.MemoryRequest = cfg.Containers[0].MemoryRequest
				cols = append(cols, "memory_request")
			}
		}
	} else {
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

// ListByCredential 列出应用级直接关联了指定镜像凭证的全部活跃应用（凭证引用反查与 PullSecret 重推用）
func (r *ApplicationRepository) ListByCredential(ctx context.Context, credentialID string) ([]model.Application, error) {
	var apps []model.Application
	err := r.db.WithContext(ctx).
		Where("registry_credential_id = ?", credentialID).
		Order("name ASC").
		Find(&apps).Error
	return apps, err
}

// ListGitRepoApps 列出所有配置了源码仓地址的活跃应用（GitLab 克隆凭证引用反查用）
func (r *ApplicationRepository) ListGitRepoApps(ctx context.Context) ([]model.Application, error) {
	var apps []model.Application
	err := r.db.WithContext(ctx).
		Select("id", "name", "git_repo").
		Where("git_repo <> ''").
		Order("name ASC").
		Find(&apps).Error
	return apps, err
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

// ListGitRepos 全量应用的源码仓库地址（GitLab 克隆凭证删除保护用；只取地址列，
// 实例 host 匹配在 service 层做）
func (r *ApplicationRepository) ListGitRepos(ctx context.Context) ([]string, error) {
	var urls []string
	err := r.db.WithContext(ctx).
		Model(&model.Application{}).
		Where("git_repo <> ''").
		Distinct("git_repo").
		Pluck("git_repo", &urls).Error
	return urls, err
}

// ListTemplateRepoURLs 返回所有活跃应用在 application_gitops_bindings 中引用的 GitOps 配置仓地址
func (r *ApplicationRepository) ListTemplateRepoURLs(ctx context.Context) ([]string, error) {
	var urls []string
	err := r.db.WithContext(ctx).Raw(`
		SELECT DISTINCT b.repo_url
		FROM application_gitops_bindings b
		JOIN applications a ON a.id = b.application_id AND a.deleted_at IS NULL
		WHERE b.deleted_at IS NULL AND b.repo_url <> ''
	`).Scan(&urls).Error
	return urls, err
}

// CreateWithOwner reserves the unique application name before external initialization.
// Git failures roll back application, membership, and gitops bindings in one transaction;
// retries reuse valid existing values.
func (r *ApplicationRepository) CreateWithOwner(ctx context.Context, app *model.Application, ownerID string, initialize func(tx *gorm.DB) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(app).Error; err != nil {
			return err
		}
		if err := tx.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: ownerID, Role: model.AppMemberRoleOwner}).Error; err != nil {
			return err
		}
		if initialize != nil {
			if err := initialize(tx); err != nil {
				return err
			}
			return tx.Save(app).Error
		}
		return nil
	})
}
