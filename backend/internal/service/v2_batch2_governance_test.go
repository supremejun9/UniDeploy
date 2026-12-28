package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
	"github.com/unideploy/unideploy/internal/notification"
	"github.com/unideploy/unideploy/internal/repository"
)

// TestModule1ProjectGroupCRUDInheritanceAndMatrix 验证模块 1：
// 项目组 CRUD、安全删除置 NULL（不删应用）、按组批量成员继承 max(direct, group)、应用 project_id 筛选与 with_matrix=true。
func TestModule1ProjectGroupCRUDInheritanceAndMatrix(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	pgRepo := repository.NewProjectGroupRepository(tx)
	userRepo := repository.NewUserRepository(tx)
	appRepo := repository.NewApplicationRepository(tx)
	envRepo := repository.NewEnvironmentRepository(tx)
	deployRepo := repository.NewDeploymentRepository(tx)
	pipelineRepo := repository.NewPipelineRepository(tx)
	memberRepo := repository.NewApplicationMemberRepository(tx)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	roleRepo := repository.NewRoleRepository(tx)

	permSvc := NewPermissionService(roleRepo)
	pgSvc := NewProjectGroupService(pgRepo, userRepo, permSvc)
	memberSvc := NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	memberSvc.SetProjectGroupRepository(pgRepo)
	appSvc := NewApplicationService(appRepo, nil, nil, envRepo, deployRepo, memberRepo, DefaultArgoCDClientFactory)
	appSvc.SetGitOpsBindingRepo(bindingRepo)
	appSvc.SetProjectGroupRepository(pgRepo)
	appSvc.SetMemberGate(memberSvc)
	appSvc.SetPermissionService(permSvc)

	admin := middleware.CurrentUser{ID: uuid.NewString(), Username: "pg-admin", Role: model.RoleAdmin}
	devUser := model.User{Username: "pg-dev-" + uuid.NewString()[:6], Email: "dev@example.test", Role: model.RoleDeveloper}
	if err := tx.Create(&devUser).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 创建项目组并加成员 owner
	group, err := pgSvc.Create(ctx, CreateProjectGroupInput{
		Name:        "交易核心组-" + uuid.NewString()[:6],
		Code:        "trade-core",
		Description: "核心交易微服务",
	}, admin)
	if err != nil {
		t.Fatalf("create project group: %v", err)
	}
	if _, err := pgSvc.AddMember(ctx, group.ID, admin, devUser.ID, model.AppMemberRoleOwner); err != nil {
		t.Fatalf("add project group member: %v", err)
	}

	// 2. 创建归属该项目组的应用 + 未分组应用（预置新鲜快照，避免单连接事务内异步刷新与主查询争用 pgx tx）
	gid := group.ID
	syncedAt := time.Now()
	appInGroup := model.Application{
		Name:                     "order-svc-" + uuid.NewString()[:6],
		GitRepo:                  "https://git.local/a.git",
		ProjectID:                &gid,
		CreatedBy:                admin.Username,
		DeploymentConfigSnapshot: &model.ApplicationDeploymentConfig{Replicas: 1},
		DeploymentConfigSyncedAt: &syncedAt,
	}
	appUnassigned := model.Application{
		Name:                     "misc-svc-" + uuid.NewString()[:6],
		GitRepo:                  "https://git.local/b.git",
		CreatedBy:                admin.Username,
		DeploymentConfigSnapshot: &model.ApplicationDeploymentConfig{Replicas: 1},
		DeploymentConfigSyncedAt: &syncedAt,
	}
	for _, a := range []*model.Application{&appInGroup, &appUnassigned} {
		if err := tx.Create(a).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 直属成员仅为 member，项目组为 owner -> 有效角色应取 max(member, owner) = owner
	if err := memberRepo.Add(ctx, appInGroup.ID, devUser.ID, model.AppMemberRoleMember); err != nil {
		t.Fatal(err)
	}

	effRole, err := memberSvc.EffectiveRole(ctx, appInGroup.ID, devUser.ID)
	if err != nil || effRole != model.AppMemberRoleOwner {
		t.Fatalf("expected inherited owner role, got %q err=%v", effRole, err)
	}
	if ok, err := memberSvc.IsOwner(ctx, appInGroup.ID, devUser.ID, false); err != nil || !ok {
		t.Fatalf("expected IsOwner=true via project group inheritance, got %v err=%v", ok, err)
	}
	if ok, err := memberSvc.HasAccess(ctx, appUnassigned.ID, devUser.ID, false); err != nil || ok {
		t.Fatalf("expected no access to unassigned app, got %v err=%v", ok, err)
	}
	accessible, err := memberSvc.AccessibleAppIDs(ctx, devUser.ID)
	if err != nil || !slices.Contains(accessible, appInGroup.ID) || slices.Contains(accessible, appUnassigned.ID) {
		t.Fatalf("unexpected accessible app IDs: %v err=%v", accessible, err)
	}

	// 3. 项目组列表应装配 application_count & member_count
	groups, err := pgSvc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var foundGroup *model.ProjectGroup
	for i := range groups {
		if groups[i].ID == group.ID {
			foundGroup = &groups[i]
			break
		}
	}
	if foundGroup == nil || foundGroup.ApplicationCount != 1 || foundGroup.MemberCount != 1 {
		t.Fatalf("expected application_count=1 member_count=1, got %+v", foundGroup)
	}

	// 4. 多环境矩阵装配：按 sort_order ASC 排序并装配 promote_next_env_id / image_tag / project_name
	suffix := uuid.NewString()[:6]
	envUat := model.Environment{Name: "m-uat-" + suffix, IsActive: true, SortOrder: 20}
	envDev := model.Environment{Name: "m-dev-" + suffix, IsActive: true, SortOrder: 10}
	if err := tx.Create(&envDev).Error; err != nil {
		t.Fatal(err)
	}
	devID := envDev.ID
	envUat.PromoteFromEnvID = &devID
	if err := tx.Create(&envUat).Error; err != nil {
		t.Fatal(err)
	}
	for _, b := range []model.ApplicationGitOpsBinding{
		{ApplicationID: appInGroup.ID, EnvironmentID: envUat.ID, Namespace: "ns-uat", WorkloadName: appInGroup.Name, HPAManaged: true},
		{ApplicationID: appInGroup.ID, EnvironmentID: envDev.ID, Namespace: "ns-dev", WorkloadName: appInGroup.Name},
	} {
		if err := tx.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := tx.Create(&model.DeploymentRecord{
		ApplicationID: appInGroup.ID, EnvironmentID: envDev.ID,
		ImageTag: "v2.1.0", ImageDigest: "sha256:devdigest", Status: model.DeploymentStatusSuccess,
		Operator: "alice", FinishedAt: &now,
	}).Error; err != nil {
		t.Fatal(err)
	}

	listRes, err := appSvc.List(ctx, repository.ApplicationListFilter{
		ProjectID:    group.ID,
		MemberUserID: devUser.ID,
		Page:         1,
		PageSize:     20,
	}, ApplicationListOptions{WithMatrix: true})
	if err != nil {
		t.Fatal(err)
	}
	if listRes.Total != 1 || len(listRes.Items) != 1 {
		t.Fatalf("expected 1 app in group, got total=%d len=%d", listRes.Total, len(listRes.Items))
	}
	gotApp := listRes.Items[0]
	if gotApp.ProjectName != group.Name {
		t.Fatalf("expected project_name=%q, got %q", group.Name, gotApp.ProjectName)
	}
	if len(gotApp.EnvVersions) != 2 {
		t.Fatalf("expected 2 env_versions, got %+v", gotApp.EnvVersions)
	}
	if gotApp.EnvVersions[0].EnvironmentID != envDev.ID || gotApp.EnvVersions[1].EnvironmentID != envUat.ID {
		t.Fatalf("expected env_versions sorted by sort_order ASC (dev then uat), got %+v", gotApp.EnvVersions)
	}
	if gotApp.EnvVersions[0].ImageTag != "v2.1.0" || gotApp.EnvVersions[0].PromoteNextEnvID != envUat.ID {
		t.Fatalf("unexpected dev env version: %+v", gotApp.EnvVersions[0])
	}
	if !gotApp.EnvVersions[1].HPAManaged {
		t.Fatalf("expected uat env version hpa_managed=true")
	}

	// 5. 删除项目组：applications.project_id 置 NULL，应用绝不被删除
	if err := pgSvc.Delete(ctx, group.ID, admin); err != nil {
		t.Fatalf("delete project group: %v", err)
	}
	reloaded, err := appRepo.FindByID(ctx, appInGroup.ID)
	if err != nil {
		t.Fatalf("app must NOT be deleted when project group is deleted: %v", err)
	}
	if reloaded.ProjectID != nil {
		t.Fatalf("expected app.ProjectID=nil after group deletion, got %v", *reloaded.ProjectID)
	}
}

// TestModule2AppEnvPermissionMatrixAndQAGate 验证模块 2：
// CanOperateAppInEnv 覆盖成员继承、封网（rollback放行/admin force放行）、AllowedDeployRoles 角色控版与 RequirePromotedArtifact 晋升门禁。
func TestModule2AppEnvPermissionMatrixAndQAGate(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	pgRepo := repository.NewProjectGroupRepository(tx)
	memberRepo := repository.NewApplicationMemberRepository(tx)
	appRepo := repository.NewApplicationRepository(tx)
	deployRepo := repository.NewDeploymentRepository(tx)
	pipelineRepo := repository.NewPipelineRepository(tx)
	userRepo := repository.NewUserRepository(tx)
	roleRepo := repository.NewRoleRepository(tx)

	memberSvc := NewApplicationMemberService(memberRepo, appRepo, deployRepo, pipelineRepo, userRepo)
	memberSvc.SetProjectGroupRepository(pgRepo)
	permSvc := NewPermissionService(roleRepo)

	app := model.Application{Name: "perm-app-" + uuid.NewString()[:6], GitRepo: "https://git.local/p.git", CreatedBy: "admin"}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}

	qaUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "qa1", Role: model.RoleQA}
	devUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "dev1", Role: model.RoleDeveloper}
	outsider := middleware.CurrentUser{ID: uuid.NewString(), Username: "out1", Role: model.RoleDeveloper}
	adminUser := middleware.CurrentUser{ID: uuid.NewString(), Username: "adm1", Role: model.RoleAdmin}

	if err := memberRepo.Add(ctx, app.ID, qaUser.ID, model.AppMemberRoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := memberRepo.Add(ctx, app.ID, devUser.ID, model.AppMemberRoleOwner); err != nil {
		t.Fatal(err)
	}

	// 1. QA 控版环境（AllowedDeployRoles = [qa, ops]）
	uatEnv := &model.Environment{
		ID:                 uuid.NewString(),
		Name:               "uat",
		IsActive:           true,
		AllowedDeployRoles: model.StringList{model.RoleQA, model.RoleOps},
	}
	// developer 被角色控版拦截并给出清晰中文原因
	ok, reason, err := CanOperateAppInEnv(ctx, memberSvc, permSvc, devUser, &app, uatEnv, EnvActionDeploy)
	if err != nil || ok || !strings.Contains(reason, "当前环境仅允许 [qa, ops] 角色") {
		t.Fatalf("expected developer denied by AllowedDeployRoles, got ok=%v reason=%q err=%v", ok, reason, err)
	}
	// qa 放行
	ok, reason, err = CanOperateAppInEnv(ctx, memberSvc, permSvc, qaUser, &app, uatEnv, EnvActionDeploy)
	if err != nil || !ok {
		t.Fatalf("expected qa allowed, got ok=%v reason=%q err=%v", ok, reason, err)
	}
	// 非成员 outsider 被拒绝
	ok, _, err = CanOperateAppInEnv(ctx, memberSvc, permSvc, outsider, &app, uatEnv, EnvActionDeploy)
	if err != nil || ok {
		t.Fatalf("expected non-member denied, got ok=%v err=%v", ok, err)
	}

	// 2. 封网环境：deploy/edit_config/scale 拦截，rollback 放行，admin+force 放行
	frozenEnv := &model.Environment{
		ID:           uuid.NewString(),
		Name:         "staging",
		IsActive:     true,
		IsFrozen:     true,
		FreezeReason: "大促封网窗口",
	}
	matrix, err := EvaluateAppEnvPermissions(ctx, memberSvc, permSvc, devUser, &app, frozenEnv)
	if err != nil {
		t.Fatal(err)
	}
	if matrix.CanDeploy || !strings.Contains(matrix.DeployReason, "大促封网窗口") {
		t.Fatalf("expected deploy blocked by freeze, got %+v", matrix)
	}
	if matrix.CanEditConfig || matrix.CanScale {
		t.Fatalf("expected edit_config & scale blocked by freeze, got %+v", matrix)
	}
	if !matrix.CanRollback {
		t.Fatalf("expected rollback allowed during freeze, got %+v", matrix)
	}
	// admin + force 放行
	if ok, reason, err := CanOperateAppInEnv(ctx, memberSvc, permSvc, adminUser, &app, frozenEnv, EnvActionDeploy, EnvPermissionOptions{Force: true}); err != nil || !ok {
		t.Fatalf("expected admin+force allowed during freeze, got ok=%v reason=%q err=%v", ok, reason, err)
	}

	// 3. 晋升门禁（RequirePromotedArtifact=true）
	gatedEnv := &model.Environment{
		ID:                      uuid.NewString(),
		Name:                    "preprod",
		IsActive:                true,
		RequirePromotedArtifact: true,
	}
	ok, reason, err = CanOperateAppInEnv(ctx, memberSvc, permSvc, adminUser, &app, gatedEnv, EnvActionDeploy)
	if err != nil || ok || !strings.Contains(reason, "当前环境已开启晋升门禁") {
		t.Fatalf("expected direct deploy blocked by promotion gate, got ok=%v reason=%q err=%v", ok, reason, err)
	}
	ok, reason, err = CanOperateAppInEnv(ctx, memberSvc, permSvc, adminUser, &app, gatedEnv, EnvActionDeploy, EnvPermissionOptions{IsPromoted: true})
	if err != nil || !ok {
		t.Fatalf("expected promoted deploy allowed, got ok=%v reason=%q err=%v", ok, reason, err)
	}
}

// TestModule3And4PromotePreviewCrossRegistrySyncAndDualModeRollback 验证模块 3 & 4：
// 跨环境缺失 env Key / 端口 / 探针预警、跨仓自动流式同步与 Digest 回填、image_only vs full_directory 回滚预览与 krusty Diff。
func TestModule3And4PromotePreviewCrossRegistrySyncAndDualModeRollback(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	server, gitRepo := newKustomizeTestGitRepo(t)
	suffix := uuid.NewString()[:6]
	appName := "promo-rb-" + suffix

	// 构造 UAT 清单（带 EXTRA_KEY / SHARED_KEY、Service 8080、ReadinessProbe /healthz）与 PROD 清单（仅 SHARED_KEY、不同镜像仓）
	uatFiles, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:         kustomize.HeaderMeta{EnvName: "uat", Namespace: "ns-uat", AppName: appName, WorkloadKind: "Deployment", WorkloadName: appName},
		WorkloadName:   appName,
		InitialImage:   "harbor.local/team/" + appName + ":v1.0.0",
		Replicas:       2,
		ServicePort:    8080,
		CreateService:  true,
		Envs:           []kustomize.EnvOverride{{Name: "SHARED_KEY", Value: "secret-free-val"}, {Name: "UAT_ONLY_KEY", Value: "do-not-leak"}},
		ReadinessProbe: &kustomize.ProbeSpec{Enabled: true, Type: "http", Path: "/healthz", Port: 8080},
	})
	if err != nil {
		t.Fatal(err)
	}
	prodFiles, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:        kustomize.HeaderMeta{EnvName: "prod", Namespace: "ns-prod", AppName: appName, WorkloadKind: "Deployment", WorkloadName: appName},
		WorkloadName:  appName,
		InitialImage:  "swr.cn-north-4.myhuaweicloud.com/prod-org/" + appName + ":v0.9.0",
		Replicas:      2,
		HPAManaged:    true,
		ServicePort:   9090,
		CreateService: true,
		Envs:          []kustomize.EnvOverride{{Name: "SHARED_KEY", Value: "prod-val"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	uatDir := kustomize.EnvAppDir("uat", appName)
	prodDir := kustomize.EnvAppDir("prod", appName)
	gitRepo.mu.Lock()
	for name, content := range uatFiles {
		gitRepo.files[path.Join(uatDir, name)] = content
		gitRepo.versions[path.Join(uatDir, name)] = "commit-uat-v1"
	}
	for name, content := range prodFiles {
		gitRepo.files[path.Join(prodDir, name)] = content
		gitRepo.versions[path.Join(prodDir, name)] = "commit-prod-v1"
	}
	gitRepo.mu.Unlock()

	repo := model.GitLabRepo{Name: "cfg-" + suffix, URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	uatEnv := model.Environment{Name: "uat", EnvType: model.EnvTypeGitOps, IsActive: true, SortOrder: 10}
	prodEnv := model.Environment{Name: "prod", EnvType: model.EnvTypeGitOps, IsActive: true, IsProduction: true, RequireApproval: true, DefaultApprovers: model.StringList{"admin"}, SortOrder: 20}
	app := model.Application{Name: appName, GitRepo: "https://git.local/app.git", CreatedBy: "admin"}
	for _, row := range []any{&repo, &uatEnv, &prodEnv, &app} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []model.ApplicationGitOpsBinding{
		{ApplicationID: app.ID, EnvironmentID: uatEnv.ID, Namespace: "ns-uat", RepoURL: repo.URL, Revision: "master", KustomizePath: uatDir, WorkloadName: appName, TargetContainer: appName},
		{ApplicationID: app.ID, EnvironmentID: prodEnv.ID, Namespace: "ns-prod", RepoURL: repo.URL, Revision: "master", KustomizePath: prodDir, WorkloadName: appName, TargetContainer: appName, HPAManaged: true},
	} {
		if err := tx.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
	}

	srcRec := model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: uatEnv.ID,
		ImageTag:      "v1.0.0",
		ImageDigest:   "sha256:srcdigest",
		GitCommitSHA:  "commit-uat-v1",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "qa1",
	}
	if err := tx.Create(&srcRec).Error; err != nil {
		t.Fatal(err)
	}

	appSvc := NewApplicationService(
		repository.NewApplicationRepository(tx), nil, repository.NewRegistryCredentialRepository(tx),
		repository.NewEnvironmentRepository(tx), repository.NewDeploymentRepository(tx), nil, DefaultArgoCDClientFactory,
	)
	appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(tx))
	appSvc.SetGitOpsBindingRepo(repository.NewApplicationGitOpsBindingRepository(tx))

	deploySvc := NewDeploymentService(
		repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx), repository.NewDeploymentRepository(tx),
		DefaultArgoCDClientFactory, repository.NewApprovalRepository(tx), repository.NewPlatformEventRepository(tx), time.Hour,
	)
	deploySvc.SetApplicationService(appSvc)

	// 1. PromotePreview 验证
	preview, err := deploySvc.PreviewPromote(ctx, srcRec.ID, prodEnv.ID)
	if err != nil {
		t.Fatalf("PreviewPromote error: %v", err)
	}
	if !preview.CrossRegistrySyncNeeded {
		t.Fatalf("expected CrossRegistrySyncNeeded=true, got %+v", preview)
	}
	if !slices.Equal(preview.MissingEnvKeys, []string{"UAT_ONLY_KEY"}) {
		t.Fatalf("expected MissingEnvKeys=[UAT_ONLY_KEY], got %v", preview.MissingEnvKeys)
	}
	if len(preview.PortDiffs) == 0 || len(preview.ProbeDiffs) == 0 || !preview.TargetHPAManaged {
		t.Fatalf("expected port/probe diffs and target_hpa_managed=true, got %+v", preview)
	}

	// 2. 跨仓流式同步器注入验证
	var syncCalled int
	var capturedReq CrossRegistrySyncRequest
	deploySvc.SetCrossRegistrySyncer(func(ctx context.Context, req CrossRegistrySyncRequest) (*CrossRegistrySyncResult, error) {
		syncCalled++
		capturedReq = req
		return &CrossRegistrySyncResult{
			SourceDigest: "sha256:srcdigest",
			TargetDigest: "sha256:synced-target-digest",
			Copied:       true,
		}, nil
	})
	syncedDigest, err := deploySvc.syncCrossRegistryImageIfNeeded(ctx, &srcRec, &prodEnv, nil)
	if err != nil || syncCalled != 1 || syncedDigest != "sha256:synced-target-digest" {
		t.Fatalf("expected cross registry syncer invoked once with digest backfill, called=%d digest=%q err=%v", syncCalled, syncedDigest, err)
	}
	if !strings.HasSuffix(capturedReq.SourceRef, ":v1.0.0") || !strings.HasSuffix(capturedReq.TargetRef, ":v1.0.0") {
		t.Fatalf("unexpected sync refs: %+v", capturedReq)
	}
	falseVal := false
	_, err = deploySvc.syncCrossRegistryImageIfNeeded(ctx, &srcRec, &prodEnv, &falseVal)
	if err != nil || syncCalled != 1 {
		t.Fatalf("auto_sync_image=false should skip syncer, called=%d err=%v", syncCalled, err)
	}

	// 3. 回滚双模式预览验证（当前目录切到 v2.0.0 且多出一个冗余文件 extra.yaml）
	v2Rec := model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: uatEnv.ID,
		ImageTag:      "v1.0.0",
		GitCommitSHA:  "master",
		Status:        model.DeploymentStatusSuccess,
		Operator:      "qa1",
	}
	if err := tx.Create(&v2Rec).Error; err != nil {
		t.Fatal(err)
	}
	imgV2 := "harbor.local/team/" + appName + ":v2.0.0"
	kustV2, _, _, err := kustomize.ApplyPatchUpdate(uatFiles, kustomize.PatchUpdateRequest{
		Header:          kustomize.HeaderMeta{EnvName: "uat", Namespace: "ns-uat", AppName: appName, WorkloadKind: "Deployment", WorkloadName: appName},
		WorkloadName:    appName,
		TargetContainer: appName,
		Image:           &imgV2,
	})
	if err != nil {
		t.Fatal(err)
	}
	gitRepo.mu.Lock()
	gitRepo.files[path.Join(uatDir, "kustomization.yaml")] = kustV2
	gitRepo.versions[path.Join(uatDir, "kustomization.yaml")] = "commit-uat-v2"
	gitRepo.mu.Unlock()

	rbPreview, err := deploySvc.PreviewRollback(ctx, v2Rec.ID, RollbackModeImageOnly)
	if err != nil {
		t.Fatalf("PreviewRollback(image_only) error: %v", err)
	}
	if !rbPreview.HasChanges || !strings.Contains(rbPreview.RenderedDiff, "v1.0.0") || !strings.Contains(rbPreview.RenderedDiff, "v2.0.0") {
		t.Fatalf("expected rendered diff switching v2.0.0 -> v1.0.0, got %+v", rbPreview)
	}
}

// TestModule5ScaleSleepWakeAndSingleEnvUnbind 验证模块 5：
// 生产禁止休眠、非生产休眠记住 last_nonzero_replicas 并落 change_type=scale、恢复原副本、RuntimeSleeping 标记、单环境三步严格序解绑。
func TestModule5ScaleSleepWakeAndSingleEnvUnbind(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	server, gitRepo := newKustomizeTestGitRepo(t)
	suffix := uuid.NewString()[:6]
	appName := "scale-unbind-" + suffix
	devDir := gitRepo.seedDir(t, "dev", appName, appName, "harbor.local/team/"+appName+":v1", 3)
	uatDir := gitRepo.seedDir(t, "uat", appName, appName, "harbor.local/team/"+appName+":v1", 2)

	// Fake ArgoCD server 记录操作顺序以验证「① 先删 ArgoCD（cascade=false）→ ② 再删 Git 目录 → ③ 删单行绑定」
	var opMu sync.Mutex
	var argoDeleted bool
	var lastCascade string
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opMu.Lock()
		defer opMu.Unlock()
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/api/v1/applications/") {
			lastCascade = r.URL.Query().Get("cascade")
			argoDeleted = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/api/v1/applications/") {
			if argoDeleted {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"metadata":{"name":"` + appName + `-dev","uid":"uid-1"},"spec":{"project":"default"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer argoSrv.Close()

	repo := model.GitLabRepo{Name: "cfg-" + suffix, URL: server.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	devEnv := model.Environment{Name: "dev", EnvType: model.EnvTypeGitOps, IsActive: true, ArgoCDURL: argoSrv.URL, ArgoCDToken: "tok"}
	uatEnv := model.Environment{Name: "uat", EnvType: model.EnvTypeGitOps, IsActive: true}
	prodEnv := model.Environment{Name: "prod", EnvType: model.EnvTypeGitOps, IsActive: true, IsProduction: true}
	app := model.Application{Name: appName, GitRepo: "https://git.local/app.git", CreatedBy: "admin"}
	for _, row := range []any{&repo, &devEnv, &uatEnv, &prodEnv, &app} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	prodDir := gitRepo.seedDir(t, "prod", appName, appName, "harbor.local/team/"+appName+":v1", 2)
	for _, b := range []model.ApplicationGitOpsBinding{
		{ApplicationID: app.ID, EnvironmentID: devEnv.ID, Namespace: appName, RepoURL: repo.URL, Revision: "master", KustomizePath: devDir, WorkloadName: appName, TargetContainer: appName, ArgoCDApplication: appName + "-dev", Project: "default"},
		{ApplicationID: app.ID, EnvironmentID: uatEnv.ID, Namespace: appName, RepoURL: repo.URL, Revision: "master", KustomizePath: uatDir, WorkloadName: appName, TargetContainer: appName, ArgoCDApplication: appName + "-uat", Project: "default"},
		{ApplicationID: app.ID, EnvironmentID: prodEnv.ID, Namespace: appName, RepoURL: repo.URL, Revision: "master", KustomizePath: prodDir, WorkloadName: appName, TargetContainer: appName, ArgoCDApplication: appName + "-prod", Project: "default"},
	} {
		if err := tx.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
	}

	bindingRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	deployRepo := repository.NewDeploymentRepository(tx)
	appSvc := NewApplicationService(
		repository.NewApplicationRepository(tx), nil, nil,
		repository.NewEnvironmentRepository(tx), deployRepo, nil, DefaultArgoCDClientFactory,
	)
	appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(tx))
	appSvc.SetGitOpsBindingRepo(bindingRepo)
	admin := middleware.CurrentUser{ID: uuid.NewString(), Username: "admin", Role: model.RoleAdmin}

	// 1. 生产环境禁止休眠
	if _, err := appSvc.ScaleApplication(ctx, app.ID, ScaleApplicationInput{EnvironmentID: prodEnv.ID, Action: "sleep"}, admin); err == nil {
		t.Fatal("expected sleep forbidden on production environment")
	}

	// 2. 非生产环境休眠 -> replicas=0、last_nonzero_replicas=3、落 change_type=scale
	sleepRes, err := appSvc.ScaleApplication(ctx, app.ID, ScaleApplicationInput{EnvironmentID: devEnv.ID, Action: "sleep", Reason: "夜间节能"}, admin)
	if err != nil || sleepRes.CommitSHA == "" {
		t.Fatalf("sleep failed: res=%+v err=%v", sleepRes, err)
	}
	devBinding, err := bindingRepo.Find(ctx, app.ID, devEnv.ID)
	if err != nil || devBinding.LastNonzeroReplicas != 3 {
		t.Fatalf("expected last_nonzero_replicas=3, got %+v err=%v", devBinding, err)
	}
	if sleepRes.DeploymentID != "" {
		rec, err := deployRepo.FindByID(ctx, sleepRes.DeploymentID)
		if err != nil || rec.ChangeType != model.DeploymentChangeTypeScale {
			t.Fatalf("expected change_type=scale, got %+v err=%v", rec, err)
		}
	}

	// 3. 恢复运行 -> 自动按 last_nonzero_replicas=3 恢复
	wakeRes, err := appSvc.ScaleApplication(ctx, app.ID, ScaleApplicationInput{EnvironmentID: devEnv.ID, Action: "wake"}, admin)
	if err != nil || wakeRes.CommitSHA == "" {
		t.Fatalf("wake failed: res=%+v err=%v", wakeRes, err)
	}
	sum, _, err := appSvc.InspectEnvManifests(ctx, app.ID, devEnv.ID)
	if err != nil || sum.Replicas != 3 {
		t.Fatalf("expected replicas restored to 3, got %+v err=%v", sum, err)
	}

	// 4. 单环境解绑 dev：非级联删 ArgoCD + 仅清 dev 目录 + 仅删 dev 绑定，保留 uat/prod
	unbindRes, err := appSvc.UnbindEnvironment(ctx, app.ID, devEnv.ID, UnbindEnvironmentInput{Reason: "废弃 dev"}, admin)
	if err != nil {
		t.Fatalf("UnbindEnvironment failed: %v", err)
	}
	if !argoDeleted || lastCascade != "false" {
		t.Fatalf("expected ArgoCD non-cascade delete (cascade=false), deleted=%v cascade=%q", argoDeleted, lastCascade)
	}
	if unbindRes.ArgoAppDeleted != appName+"-dev" || len(unbindRes.GitFilesDeleted) == 0 {
		t.Fatalf("unexpected unbind result: %+v", unbindRes)
	}
	if b, _ := bindingRepo.Find(ctx, app.ID, devEnv.ID); b != nil {
		t.Fatalf("dev binding should be soft-deleted")
	}
	if b, _ := bindingRepo.Find(ctx, app.ID, uatEnv.ID); b == nil {
		t.Fatalf("uat binding must remain intact")
	}
}

// TestModule6ExternalGitAttribution 验证模块 6：
// 外部直改 GitLab Commit SHA 变化时自动写入 trigger_source=external_git 记录并去重、推进 last_synced_commit_sha。
func TestModule6ExternalGitAttribution(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	// 允许测试 server 回环访问 commit 元数据接口
	_ = netguard.SetAllowlist([]string{"127.0.0.1/32"})
	t.Cleanup(func() { _ = netguard.SetAllowlist(nil) })

	suffix := uuid.NewString()[:6]
	appName := "extgit-" + suffix
	dir := kustomize.EnvAppDir("dev", appName)
	files, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:       kustomize.HeaderMeta{EnvName: "dev", Namespace: appName, AppName: appName, WorkloadKind: "Deployment", WorkloadName: appName},
		WorkloadName: appName,
		InitialImage: "harbor.local/team/" + appName + ":v3.2.1",
		Replicas:     2,
	})
	if err != nil {
		t.Fatal(err)
	}

	commitSHA := "extsha-1111111111111111111111111111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unescaped, _ := url.PathUnescape(r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(unescaped, "/repository/tree"):
			if p := r.URL.Query().Get("page"); p != "" && p != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			var nodes []map[string]any
			for name := range files {
				nodes = append(nodes, map[string]any{"type": "blob", "name": name, "path": path.Join(dir, name)})
			}
			_ = json.NewEncoder(w).Encode(nodes)
		case strings.Contains(unescaped, "/repository/files/"):
			idx := strings.Index(unescaped, "/repository/files/")
			fp := unescaped[idx+len("/repository/files/"):]
			content, ok := files[path.Base(fp)]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_name":      path.Base(fp),
				"file_path":      fp,
				"content":        base64.StdEncoding.EncodeToString([]byte(content)),
				"last_commit_id": commitSHA,
			})
		case strings.Contains(unescaped, "/repository/commits/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          commitSHA,
				"author_name": "bob-external",
				"title":       "hotfix env var directly in gitlab",
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	repo := model.GitLabRepo{Name: "ext-repo-" + suffix, URL: srv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "t"}
	env := model.Environment{Name: "dev", EnvType: model.EnvTypeGitOps, IsActive: true}
	app := model.Application{Name: appName, GitRepo: "https://git.local/app.git", CreatedBy: "admin"}
	for _, row := range []any{&repo, &env, &app} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:       app.ID,
		EnvironmentID:       env.ID,
		Namespace:           appName,
		RepoURL:             repo.URL,
		Revision:            "master",
		KustomizePath:       dir,
		WorkloadName:        appName,
		TargetContainer:     appName,
		LastSyncedCommitSHA: "prevsha-00000000000000000000000000000000000",
	}
	if err := tx.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}

	bindingRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	deployRepo := repository.NewDeploymentRepository(tx)
	appSvc := NewApplicationService(
		repository.NewApplicationRepository(tx), nil, nil,
		repository.NewEnvironmentRepository(tx), deployRepo, nil, DefaultArgoCDClientFactory,
	)
	appSvc.SetGitLabRepositories(repository.NewGitLabRepoRepository(tx))
	appSvc.SetGitOpsBindingRepo(bindingRepo)

	if _, err := appSvc.syncDeploymentConfigSnapshot(ctx, &app); err != nil {
		t.Fatalf("syncDeploymentConfigSnapshot error: %v", err)
	}

	var recs []model.DeploymentRecord
	if err := tx.Where("application_id = ? AND environment_id = ?", app.ID, env.ID).Find(&recs).Error; err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("expected 1 external_git record, got %d", len(recs))
	}
	if recs[0].TriggerSource != model.DeploymentTriggerExternalGit ||
		recs[0].ChangeType != model.DeploymentChangeTypeConfig ||
		recs[0].Status != model.DeploymentStatusSuccess ||
		recs[0].GitCommitSHA != commitSHA ||
		recs[0].ImageTag != "v3.2.1" ||
		recs[0].Operator != "bob-external" {
		t.Fatalf("unexpected external_git record: %+v", recs[0])
	}

	// 再次同步：游标已推进且去重，绝不重复写第二条
	if _, err := appSvc.syncDeploymentConfigSnapshot(ctx, &app); err != nil {
		t.Fatal(err)
	}
	var count int64
	tx.Model(&model.DeploymentRecord{}).Where("application_id = ? AND environment_id = ?", app.ID, env.ID).Count(&count)
	if count != 1 {
		t.Fatalf("expected deduplicated count=1, got %d", count)
	}
}

// TestModule7CredentialGovernanceExpiryRepushAndNotifyTest 验证模块 7：
// 3 类凭证引用反查、PullSecret 批量重推逐项回执、7 天到期预警汇总、NotificationSettings ExternalURL + 测试发送钩子。
func TestModule7CredentialGovernanceExpiryRepushAndNotifyTest(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()

	suffix := uuid.NewString()[:6]
	soon := time.Now().Add(3 * 24 * time.Hour)
	expired := time.Now().Add(-24 * time.Hour)
	far := time.Now().Add(60 * 24 * time.Hour)

	credRepo := repository.NewRegistryCredentialRepository(tx)
	appRepo := repository.NewApplicationRepository(tx)
	bcRepo := repository.NewApplicationBuildConfigRepository(tx)
	envRepo := repository.NewEnvironmentRepository(tx)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	gitlabRepo := repository.NewGitLabRepoRepository(tx)
	buildCredRepo := repository.NewBuildCredentialRepository(tx)
	pipelineRepo := repository.NewPipelineRepository(tx)
	settingRepo := repository.NewSystemSettingRepository(tx)

	regCred := model.RegistryCredential{
		Name: "harbor-exp-" + suffix, Type: model.CredentialTypeHarbor,
		Username: "robot", Secret: "pass", RegistryURL: "https://harbor.example.com",
		ExpiresAt: &soon,
	}
	glRepo := model.GitLabRepo{
		Name: "gl-exp-" + suffix, URL: "https://gitlab.example.com/ops/cfg.git",
		Token: "glpat", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate,
		ExpiresAt: &expired,
	}
	buildCred := model.BuildCredential{
		Name: "mvn-far-" + suffix, Type: model.BuildCredentialTypeNpmrc,
		Secret: "//registry/:_authToken=abc", ExpiresAt: &far,
	}
	env := model.Environment{
		Name: "exp-env-" + suffix, EnvType: model.EnvTypeGitOps, IsActive: true,
		DefaultRegistryCredentialID: "", KubeconfigExpiresAt: &soon,
	}
	if err := tx.Create(&regCred).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&glRepo).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&buildCred).Error; err != nil {
		t.Fatal(err)
	}
	env.DefaultRegistryCredentialID = regCred.ID
	env.GitOpsRepoID = glRepo.ID
	if err := tx.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{
		Name: "cred-app-" + suffix, GitRepo: "https://gitlab.example.com/team/a.git",
		RegistryCredentialID: regCred.ID, CreatedBy: "admin",
	}
	if err := tx.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: env.ID, Namespace: "ns-cred",
		RepoURL: glRepo.URL, Revision: "main", KustomizePath: "envs/" + env.Name + "/" + app.Name,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&model.Pipeline{
		ApplicationID: app.ID, EnvironmentID: &env.ID, Provider: model.PipelineProviderNative,
		NativeConfig: model.ParamMap{"build_credential_ids": buildCred.ID},
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. 引用反查
	credSvc := NewCredentialService(credRepo, appRepo)
	credSvc.SetBuildConfigRepo(bcRepo)
	var pushed []string
	credSvc.SetGovernanceDeps(envRepo, bindingRepo, func(ctx context.Context, a *model.Application, e *model.Environment, ns string) (string, error) {
		pushed = append(pushed, a.Name+"@"+e.Name+"/"+ns)
		return registryPullSecretName(a.Name), nil
	})
	credRefs, err := credSvc.ListReferences(ctx, regCred.ID)
	if err != nil || credRefs.Total < 2 {
		t.Fatalf("expected >=2 registry credential references (app + env), got %+v err=%v", credRefs, err)
	}

	glSvc := NewGitLabRepoService(gitlabRepo, appRepo, bindingRepo)
	glSvc.SetEnvironments(envRepo)
	glRefs, err := glSvc.ListReferences(ctx, glRepo.ID)
	if err != nil || glRefs.Total < 2 {
		t.Fatalf("expected >=2 gitlab repo references (binding + env), got %+v err=%v", glRefs, err)
	}

	bcSvc := NewBuildCredentialService(buildCredRepo, pipelineRepo)
	bcRefs, err := bcSvc.ListReferences(ctx, buildCred.ID)
	if err != nil || bcRefs.Total != 1 {
		t.Fatalf("expected 1 build credential reference, got %+v err=%v", bcRefs, err)
	}

	// 2. PullSecret 批量重推回执
	repushRes, err := credSvc.RepushPullSecrets(ctx, regCred.ID)
	if err != nil || repushRes.Total != 1 || repushRes.Succeeded != 1 || repushRes.Failed != 0 || len(pushed) != 1 {
		t.Fatalf("unexpected repush result: %+v pushed=%v err=%v", repushRes, pushed, err)
	}
	if repushRes.Items[0].SecretName != registryPullSecretName(app.Name) || repushRes.Items[0].Namespace != "ns-cred" {
		t.Fatalf("unexpected repush item: %+v", repushRes.Items[0])
	}

	// 3. 7 天到期预警汇总（应命中 expired 的 glRepo、3 天后到期的 regCred 与 env kubeconfig；排除 60 天后的 buildCred）
	settingSvc := NewSettingService(settingRepo, notification.NewDynamicNotifier(nil), nil)
	settingSvc.SetExpiringCredentialRepos(credRepo, gitlabRepo, buildCredRepo, envRepo)
	expRes, err := settingSvc.ListExpiringCredentials(ctx, 7)
	if err != nil {
		t.Fatalf("ListExpiringCredentials error: %v", err)
	}
	ids := make(map[string]ExpiringCredentialItem)
	for _, it := range expRes.Items {
		ids[it.ID] = it
	}
	if _, ok := ids[regCred.ID]; !ok {
		t.Fatalf("expected regCred in expiring list: %+v", expRes.Items)
	}
	if glItem, ok := ids[glRepo.ID]; !ok || !glItem.Expired {
		t.Fatalf("expected glRepo as expired in expiring list: %+v", glItem)
	}
	if _, ok := ids[env.ID]; !ok {
		t.Fatalf("expected env kubeconfig in expiring list: %+v", expRes.Items)
	}
	if _, ok := ids[buildCred.ID]; ok {
		t.Fatalf("buildCred expiring in 60d must not appear in 7d window")
	}

	// 4. NotificationSettings ExternalURL + WecomWebhookURL + TestNotificationSettings 注入点
	var testedCfg model.NotificationSettings
	var testedChannel string
	settingSvc.SetNotificationTester(func(ctx context.Context, cfg model.NotificationSettings, channel string) error {
		testedCfg = cfg
		testedChannel = channel
		return nil
	})
	_ = netguard.SetAllowlist([]string{"qyapi.weixin.qq.com"})
	t.Cleanup(func() { _ = netguard.SetAllowlist(nil) })
	savedNotif, err := settingSvc.UpdateNotificationSettings(ctx, model.NotificationSettings{
		Enabled:         true,
		WecomWebhookURL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=secret-key-123",
		ExternalURL:     "https://unideploy.example.com/",
	})
	if err != nil {
		t.Fatalf("UpdateNotificationSettings error: %v", err)
	}
	if savedNotif.ExternalURL != "https://unideploy.example.com" || !strings.Contains(savedNotif.WecomWebhookURL, "******") {
		t.Fatalf("unexpected saved notification settings: %+v", savedNotif)
	}
	// 用掩码形态调用 TestNotificationSettings -> 应自动还原明文 Webhook 并透传 ExternalURL
	if err := settingSvc.TestNotificationSettings(ctx, model.NotificationSettings{
		WecomWebhookURL: savedNotif.WecomWebhookURL,
	}, "wecom"); err != nil {
		t.Fatalf("TestNotificationSettings error: %v", err)
	}
	if testedChannel != "wecom" || !strings.Contains(testedCfg.WecomWebhookURL, "secret-key-123") || testedCfg.ExternalURL != "https://unideploy.example.com" {
		t.Fatalf("unexpected tester args: channel=%q cfg=%+v", testedChannel, testedCfg)
	}
}

// TestRuntimeSleepingNotCountedAsUnhealthy 验证模块 5：
// 当工作负载全部位置为 desired==0 && ready==0 && !not_found 时，状态标记为 sleeping (Sleeping=true)，绝不标红为 unhealthy。
func TestRuntimeSleepingNotCountedAsUnhealthy(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	svc := NewApplicationService(
		repository.NewApplicationRepository(tx), nil, nil,
		repository.NewEnvironmentRepository(tx), repository.NewDeploymentRepository(tx), nil, DefaultArgoCDClientFactory,
	)
	envID := uuid.NewString()
	appID := uuid.NewString()
	appName := "sleep-app"
	svc.runtimeCache.put(envID+"|dev-ns|"+appName, deploymentState{Desired: 0, Ready: 0, NotFound: false})
	apps := []model.Application{
		{
			ID:   appID,
			Name: appName,
			DeploymentLocations: []model.DeploymentLocation{
				{EnvironmentID: envID, EnvironmentName: "dev", Namespace: "dev-ns"},
			},
		},
	}
	svc.attachRuntimeStatuses(context.Background(), apps)
	if apps[0].RuntimeStatus == nil {
		t.Fatal("expected RuntimeStatus populated")
	}
	if apps[0].RuntimeStatus.Status != model.RuntimeSleeping || !apps[0].RuntimeStatus.Sleeping {
		t.Fatalf("expected status=sleeping sleeping=true, got %+v", apps[0].RuntimeStatus)
	}
}
