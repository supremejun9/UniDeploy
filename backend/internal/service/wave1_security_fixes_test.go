package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// ---- [P0-1] 生产环境部署单 Pod 日志/事件门禁 & 应用维度网络测试参数校验 ----

func TestDeploymentGuardProdPodAccess(t *testing.T) {
	ctx := context.Background()
	devEnv := &model.Environment{Name: "dev", IsProduction: false}
	prodEnv := &model.Environment{Name: "prod", IsProduction: true}
	adminUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "admin", Role: model.RoleAdmin}
	devUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "dev", Role: model.RoleDeveloper}

	svc := NewDeploymentService(nil, nil, nil, DefaultArgoCDClientFactory, nil, nil, time.Hour)

	// 1. 非生产环境：开关关闭且无 pods:logs 仍放行
	if err := svc.guardProdPodAccess(ctx, devEnv, devUser, "Pod 日志"); err != nil {
		t.Fatalf("非生产环境应放行，实际: %v", err)
	}

	// 2. 生产环境默认关闭开关：连 admin 都必须 403 拒绝
	err := svc.guardProdPodAccess(ctx, prodEnv, adminUser, "Pod 日志")
	if err == nil || !isForbiddenAppError(err) {
		t.Fatalf("生产开关关闭时 admin 也应被 403 拒绝，实际: %v", err)
	}

	// 3. 开启生产开关后：admin 绕过放行；无 PermissionService 的非 admin 走 fail-closed 403
	svc.SetProdOpsEnabled(true)
	if err := svc.guardProdPodAccess(ctx, prodEnv, adminUser, "Pod 日志"); err != nil {
		t.Fatalf("开启开关后 admin 应放行，实际: %v", err)
	}
	err = svc.guardProdPodAccess(ctx, prodEnv, devUser, "Pod 诊断")
	if err == nil || !isForbiddenAppError(err) {
		t.Fatalf("开启开关后无 pods:logs 权限的非 admin 应 403 拒绝，实际: %v", err)
	}
}

func TestValidateNetworkTestTarget(t *testing.T) {
	if _, err := validateNetworkTestTarget("", 80); err == nil {
		t.Fatal("空 host 应拒绝")
	}
	if _, err := validateNetworkTestTarget("127.0.0.1;rm -rf /", 80); err == nil {
		t.Fatal("非法 host 注入字符应拒绝")
	}
	if _, err := validateNetworkTestTarget("redis.default.svc", 0); err == nil {
		t.Fatal("端口 0 应拒绝")
	}
	if _, err := validateNetworkTestTarget("redis.default.svc", 70000); err == nil {
		t.Fatal("超范围端口应拒绝")
	}
	got, err := validateNetworkTestTarget("  redis.default.svc  ", 6379)
	if err != nil || got != "redis.default.svc" {
		t.Fatalf("合法目标应通过并裁剪空白，实际 got=%q err=%v", got, err)
	}
}

// ---- [P0-4] 实时清理 ArgoCD 清单校验（空 valueFiles / 缺 UID / 跨项目拒绝）----

func TestValidateLiveCleanupManifest(t *testing.T) {
	target := LiveCleanupTarget{
		EnvironmentName: "dev",
		ArgoApp:         "demo-dev",
		Project:         "dev",
		Namespace:       "demo",
		RepoURL:         "https://gitlab.example.com/ops/gitops.git",
		KustomizePath:   "envs/dev/demo",
		ValuesDir:       "envs/dev/demo",
		ValuesPath:      "envs/dev/demo/kustomization.yaml",
	}
	validLive := func() map[string]any {
		return map[string]any{
			"metadata": map[string]any{
				"name": "demo-dev",
				"uid":  "uid-1234",
			},
			"spec": map[string]any{
				"project": "dev",
				"source": map[string]any{
					"repoURL": "https://gitlab.example.com/ops/gitops.git",
					"path":    "envs/dev/demo",
				},
				"destination": map[string]any{
					"namespace": "demo",
				},
			},
		}
	}

	// 1. 完全匹配标准 envs/<env>/<app> Kustomize 目录应返回 UID
	uid, err := validateLiveCleanupManifest(validLive(), target, "demo")
	if err != nil || uid != "uid-1234" {
		t.Fatalf("合法清单应通过并返回 UID，实际 uid=%q err=%v", uid, err)
	}

	// 2. 非受管路径（非 envs/<env>/<app>）必须拒绝，防止误删非绑定 ArgoCD 应用
	unmanagedPath := validLive()
	unmanagedPath["spec"].(map[string]any)["source"].(map[string]any)["path"] = "envs/dev/other-app"
	if _, err := validateLiveCleanupManifest(unmanagedPath, target, "demo"); err == nil {
		t.Fatal("非受管 Kustomize 目录必须拒绝删除，防止误删非绑定 ArgoCD 应用")
	}

	// 3. 缺少 metadata.uid 必须拒绝
	noUID := validLive()
	delete(noUID["metadata"].(map[string]any), "uid")
	if _, err := validateLiveCleanupManifest(noUID, target, "demo"); err == nil {
		t.Fatal("缺少 metadata.uid 必须拒绝")
	}

	// 4. project 不一致必须拒绝
	wrongProject := validLive()
	wrongProject["spec"].(map[string]any)["project"] = "prod"
	if _, err := validateLiveCleanupManifest(wrongProject, target, "demo"); err == nil {
		t.Fatal("project 不一致必须拒绝")
	}

	// 5. namespace 不一致必须拒绝
	wrongNS := validLive()
	wrongNS["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "other"
	if _, err := validateLiveCleanupManifest(wrongNS, target, "demo"); err == nil {
		t.Fatal("namespace 不一致必须拒绝")
	}
}

// ---- [B1] ExecuteApprovedDeployment 登记 s.executing 防重复执行 ----

func TestExecuteApprovedDeploymentRejectsConcurrentDuplicate(t *testing.T) {
	svc := NewDeploymentService(nil, nil, nil, DefaultArgoCDClientFactory, nil, nil, time.Hour)
	id := model.NewUUID()
	svc.executing.Store(id, struct{}{})
	defer svc.executing.Delete(id)

	_, err := svc.ExecuteApprovedDeployment(context.Background(), id)
	var appErr *errx.AppError
	if !errors.As(err, &appErr) || appErr.HTTPStatus != http.StatusConflict {
		t.Fatalf("已在 executing 中的部署应立即返回 409 Conflict，实际: %v", err)
	}
}

// ---- [B3 & B4] 多角色审批匹配与非成员历史审批回看 ----

func TestApprovalMatchesActorMultiRoleAndHistorical(t *testing.T) {
	approvedBy := "alice"
	rejectedBy := "bob"
	head := &model.DeploymentApproval{
		Status:     model.ApprovalStatusApproved,
		Approvers:  model.StringList{"release-approver", "carol"},
		ApprovedBy: &approvedBy,
	}
	// 1. 多角色用户在次要角色命中审批人列表
	if !approvalMatchesActor(head, "dave", []string{model.RoleDeveloper, "release-approver"}) {
		t.Fatal("次要有效角色命中 approvers 应匹配")
	}
	// 2. 历史批准人即使已不在 approvers 中也应能回看
	if !approvalMatchesActor(head, "alice", []string{model.RoleDeveloper}) {
		t.Fatal("approved_by 历史裁决人应能回看")
	}
	// 3. 历史拒绝人同样应能回看
	rejectedHead := &model.DeploymentApproval{
		Status:     model.ApprovalStatusRejected,
		Approvers:  model.StringList{"ops"},
		RejectedBy: &rejectedBy,
	}
	if !approvalMatchesActor(rejectedHead, "bob", []string{model.RoleDeveloper}) {
		t.Fatal("rejected_by 历史裁决人应能回看")
	}
	// 4. 无关非成员用户必须拒绝
	if approvalMatchesActor(head, "stranger", []string{model.RoleDeveloper}) {
		t.Fatal("无关用户不应匹配审批单")
	}
}

// [B3 & B4] 取消已批准部署（authorizeCancel）按有效多角色并集判定审批人资格；
// 非管理员查询未登记在平台的集群工作负载漂移归因（app==nil）必须 403 拒绝
func TestWave1MultiRoleAndDriftGuardsDB(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	seq := time.Now().UnixNano()

	t.Run("DriftAttributionUnmanagedRequiresAdmin", func(t *testing.T) {
		envRepo := repository.NewEnvironmentRepository(db)
		appRepo := repository.NewApplicationRepository(db)
		env := &model.Environment{Name: fmt.Sprintf("w1-drift-env-%d", seq), K8sClusterURL: "https://k8s.local", ArgoCDURL: "https://argo.local", IsActive: true}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(&model.Environment{}, "id = ?", env.ID) })

		appSvc := NewApplicationService(appRepo, nil, nil, envRepo, nil, nil, DefaultArgoCDClientFactory)
		_, err := appSvc.DriftAttribution(ctx, env.Name, "unmanaged-cluster-app", model.NewUUID(), false)
		if err == nil || !isForbiddenAppError(err) {
			t.Fatalf("非管理员查询未登记应用的漂移归因应返回 403，实际: %v", err)
		}
	})

	t.Run("AuthorizeCancelMatchesSecondaryRole", func(t *testing.T) {
		record := seedDeploymentFixture(t, db, model.DeploymentStatusApproved, "dev-initiator", "", model.StringList{"release-approver"})
		deploySvc := NewDeploymentService(
			repository.NewApplicationRepository(db),
			repository.NewEnvironmentRepository(db),
			repository.NewDeploymentRepository(db),
			DefaultArgoCDClientFactory,
			repository.NewApprovalRepository(db),
			nil,
			time.Hour,
		)
		env := &model.Environment{ID: record.EnvironmentID, Name: "prod", IsProduction: true}
		multiRoleApprover := middleware.CurrentUser{
			ID:       model.NewUUID(),
			Username: "multi-approver",
			Role:     model.RoleDeveloper,
			Roles:    []string{model.RoleDeveloper, "release-approver"},
		}
		if err := deploySvc.authorizeCancel(ctx, env, record, multiRoleApprover); err != nil {
			t.Fatalf("次要有效角色命中审批人名单应允许取消已批准部署，实际: %v", err)
		}
		stranger := middleware.CurrentUser{ID: model.NewUUID(), Username: "stranger", Role: model.RoleDeveloper, Roles: []string{model.RoleDeveloper}}
		if err := deploySvc.authorizeCancel(ctx, env, record, stranger); err == nil || !isForbiddenAppError(err) {
			t.Fatalf("非审批人取消已批准部署应返回 403，实际: %v", err)
		}
	})
}

// ---- [B7] 跨环境接管并存：仅接管环境走接管分支，已毕业 GitOps 环境可正常解析 ----

func TestResolveDeploymentTargetCrossEnvTakeoverCoexistence(t *testing.T) {
	devEnv := &model.Environment{ID: model.NewUUID(), Name: "dev", IsActive: true, ArgoCDURL: "https://argo.dev", K8sClusterURL: "https://k8s.dev"}
	prodEnv := &model.Environment{ID: model.NewUUID(), Name: "prod", IsActive: true, ArgoCDURL: "https://argo.prod", K8sClusterURL: "https://k8s.prod"}
	stagingEnv := &model.Environment{ID: model.NewUUID(), Name: "staging", IsActive: true, ArgoCDURL: "https://argo.staging", K8sClusterURL: "https://k8s.staging"}

	devBinding := &model.GitOpsBinding{
		EnvironmentID:     devEnv.ID,
		RepoURL:           "https://gitlab.example.com/ops/gitops.git",
		Revision:          "main",
		KustomizePath:     "envs/dev/orders",
		ValuesPath:        "envs/dev/orders/kustomization.yaml",
		Namespace:         "orders-dev",
		Project:           "dev",
		ArgoCDApplication: "orders-dev",
	}
	app := &model.Application{
		ID:     model.NewUUID(),
		Name:   "orders",
		GitOps: devBinding,
		Takeover: &model.TakeoverBinding{
			Status:            model.TakeoverBindingStatusRegistered,
			EnvironmentID:     prodEnv.ID,
			RepoURL:           "https://gitlab.example.com/ops/gitops.git",
			Revision:          "main",
			ChartPath:         "envs/prod/orders",
			ValuesPath:        "envs/prod/orders/kustomization.yaml",
			Namespace:         "orders-prod",
			Project:           "prod",
			ArgoCDApplication: "orders-prod",
		},
	}

	// 1. 接管环境（prod）命中接管分支
	prodTarget, err := resolveDeploymentTarget(app, prodEnv, "", "", nil)
	if err != nil {
		t.Fatalf("接管环境应可正常解析目标: %v", err)
	}
	if prodTarget.Namespace != "orders-prod" || prodTarget.Name != "orders-prod" {
		t.Fatalf("接管环境目标不符: %+v", prodTarget)
	}

	// 2. 已绑定的 dev 环境与 prod 接管并存时，应走 GitOps 分支而非被接管分支拦截
	devTarget, err := resolveDeploymentTarget(app, devEnv, "", "", devBinding)
	if err != nil {
		t.Fatalf("跨环境接管并存时已绑定 GitOps 环境应可解析: %v", err)
	}
	if devTarget.Namespace != "orders-dev" || devTarget.Name != "orders-dev" || devTarget.Path != "envs/dev/orders" || devTarget.ValuesPath != "envs/dev/orders/kustomization.yaml" {
		t.Fatalf("已绑定环境目标不符: %+v", devTarget)
	}

	// 3. 未绑定的 staging 环境仍被拒绝
	if _, err := resolveDeploymentTarget(app, stagingEnv, "", "", nil); err == nil {
		t.Fatal("未绑定环境应被拒绝")
	}

	// 4. 纯接管应用（无 GitOps 绑定）部署到非接管环境仍被拒绝
	pureTakeover := &model.Application{ID: model.NewUUID(), Name: "legacy", Takeover: app.Takeover}
	if _, err := resolveDeploymentTarget(pureTakeover, devEnv, "", "", nil); err == nil {
		t.Fatal("纯接管应用部署到其他环境应被拒绝")
	}
}

// ---- DB-backed tests (auto-skip when Postgres is unavailable in sandbox) ----

func TestWave1DBGuards(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	seq := time.Now().UnixNano()

	// [P0-3] TestJenkinsSettings 修改 URL/Username 且未重填 Token 应被拒绝
	t.Run("JenkinsTestRejectsChangedURLWithoutToken", func(t *testing.T) {
		settingRepo := repository.NewSystemSettingRepository(db)
		val, _ := model.FromStruct(&model.JenkinsSettings{
			URL:      "http://jenkins.internal:8080",
			Username: "ci-bot",
			APIToken: "super-secret-token",
		})
		_ = settingRepo.Upsert(ctx, &model.SystemSetting{Key: model.SettingKeyJenkins, Value: val})
		svc := NewSettingService(settingRepo, nil, nil)
		err := svc.TestJenkinsSettings(ctx, UpdateJenkinsSettingsInput{
			URL:      "http://attacker.invalid:8080",
			Username: "ci-bot",
			APIToken: "",
		})
		if err == nil || errx.Code(err) != errx.Code(errx.Validation("")) {
			t.Fatalf("修改 Jenkins URL 且空 Token 应返回 400 Validation，实际: %v", err)
		}
	})

	// [P0-3] CredentialService.Update 修改目标地址/用户名且未重填密钥应拒绝
	t.Run("CredentialUpdateRejectsChangedTargetWithoutSecret", func(t *testing.T) {
		credRepo := repository.NewRegistryCredentialRepository(db)
		appRepo := repository.NewApplicationRepository(db)
		buildCfgRepo := repository.NewApplicationBuildConfigRepository(db)
		credSvc := NewCredentialService(credRepo, appRepo)
		credSvc.SetBuildConfigRepo(buildCfgRepo)

		cred, err := credSvc.Create(ctx, SaveCredentialInput{
			Name:        fmt.Sprintf("w1-cred-%d", seq),
			Type:        model.CredentialTypeHarbor,
			Username:    "robot",
			Secret:      "old-secret",
			RegistryURL: "https://harbor.internal",
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(&model.RegistryCredential{}, "id = ?", cred.ID) })

		evilURL := "https://evil.example.com"
		if _, err := credSvc.Update(ctx, cred.ID, UpdateCredentialInput{RegistryURL: &evilURL}); err == nil || errx.Code(err) != errx.Code(errx.Validation("")) {
			t.Fatalf("修改仓库地址未填密钥应返回 Validation，实际: %v", err)
		}

		// [B5] 凭证被环境构建配置引用时禁止删除；应用软删级联软删构建配置后允许删除
		env := &model.Environment{Name: fmt.Sprintf("w1-env-%d", seq), K8sClusterURL: "https://k8s.local", ArgoCDURL: "https://argo.local", IsActive: true}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(&model.Environment{}, "id = ?", env.ID) })

		app := &model.Application{Name: fmt.Sprintf("w1-app-%d", seq), CreatedBy: "admin"}
		if err := db.Create(app).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationBuildConfig{})
			db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID)
		})

		cfg := &model.ApplicationBuildConfig{
			ApplicationID:        app.ID,
			EnvironmentID:        env.ID,
			RegistryType:         model.CredentialTypeHarbor,
			RegistryURL:          "https://harbor.internal",
			RegistryCredentialID: cred.ID,
		}
		if err := buildCfgRepo.Save(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		if err := credSvc.Delete(ctx, cred.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
			t.Fatalf("凭证被环境构建配置引用时应返回 409 Conflict，实际: %v", err)
		}
		// 软删应用应级联软删 application_build_configs
		if err := appRepo.Delete(ctx, app.ID); err != nil {
			t.Fatalf("删除应用失败: %v", err)
		}
		foundCfg, err := buildCfgRepo.Find(ctx, app.ID, env.ID)
		if err != nil || foundCfg != nil {
			t.Fatalf("应用软删后 build_config 应级联软删，实际 found=%+v err=%v", foundCfg, err)
		}
		if err := credSvc.Delete(ctx, cred.ID); err != nil {
			t.Fatalf("应用软删释放构建配置后凭证应可删除，实际: %v", err)
		}
	})

	// [P0-5] 软删除的 LDAP 账号不得被 Unscoped 查询漏掉
	t.Run("SoftDeletedUserUnscopedLookup", func(t *testing.T) {
		userRepo := repository.NewUserRepository(db)
		uname := fmt.Sprintf("w1-ldap-%d", seq)
		u := &model.User{Username: uname, Email: uname + "@example.com", Role: model.RoleDeveloper, AuthSource: model.AuthSourceLDAP}
		if err := userRepo.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Unscoped().Delete(&model.User{}, "id = ?", u.ID) })
		if err := userRepo.Delete(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := userRepo.FindByUsername(ctx, uname); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("软删后 FindByUsername 应返回 ErrRecordNotFound，实际: %v", err)
		}
		if got, err := userRepo.FindByUsernameUnscoped(ctx, uname); err != nil || got.ID != u.ID {
			t.Fatalf("FindByUsernameUnscoped 应命中软删用户，实际: got=%+v err=%v", got, err)
		}
		allNames, err := userRepo.ListAllUsernamesUnscoped(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := allNames[uname]; !exists {
			t.Fatal("ListAllUsernamesUnscoped 必须包含软删用户名")
		}
	})

	// [B2] 目标环境已软删除时 GetValues 返回明确 404 NotFound，不返回 500
	t.Run("GetValuesReturns404ForSoftDeletedEnv", func(t *testing.T) {
		envRepo := repository.NewEnvironmentRepository(db)
		appRepo := repository.NewApplicationRepository(db)
		deployRepo := repository.NewDeploymentRepository(db)
		bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
		env := &model.Environment{Name: fmt.Sprintf("w1-del-env-%d", seq), K8sClusterURL: "https://k8s.local", ArgoCDURL: "https://argo.local", IsActive: true}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		app := &model.Application{Name: fmt.Sprintf("w1-del-app-%d", seq), CreatedBy: "admin"}
		if err := db.Create(app).Error; err != nil {
			t.Fatal(err)
		}
		binding := &model.ApplicationGitOpsBinding{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			Namespace:     app.Name,
			RepoURL:       "https://git.example.com/ops/gitops.git",
			Revision:      "main",
			KustomizePath: "envs/" + env.Name + "/" + app.Name,
		}
		if err := db.Create(binding).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", binding.ID)
			db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID)
			db.Unscoped().Delete(&model.Environment{}, "id = ?", env.ID)
		})
		if err := envRepo.Delete(ctx, env.ID); err != nil {
			t.Fatal(err)
		}
		appSvc := NewApplicationService(appRepo, nil, nil, envRepo, deployRepo, nil, DefaultArgoCDClientFactory)
		appSvc.SetGitOpsBindingRepo(bindingRepo)
		_, err := appSvc.GetValues(ctx, app.ID, env.ID)
		if err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
			t.Fatalf("历史环境已软删时 GetValues 应返回 404 NotFound，实际: %v", err)
		}
	})

	// [B5] 环境改名/删除护栏（含 pipelines.environment_id）
	t.Run("EnvironmentRenameAndDeletePipelineGuard", func(t *testing.T) {
		envRepo := repository.NewEnvironmentRepository(db)
		appRepo := repository.NewApplicationRepository(db)
		deployRepo := repository.NewDeploymentRepository(db)
		userRepo := repository.NewUserRepository(db)
		envSvc := NewEnvironmentService(envRepo, deployRepo, appRepo, userRepo)

		env := &model.Environment{Name: fmt.Sprintf("w1-pl-env-%d", seq), K8sClusterURL: "https://k8s.local", ArgoCDURL: "https://argo.local", IsActive: true}
		if err := db.Create(env).Error; err != nil {
			t.Fatal(err)
		}
		app := &model.Application{Name: fmt.Sprintf("w1-pl-app-%d", seq), CreatedBy: "admin"}
		if err := db.Create(app).Error; err != nil {
			t.Fatal(err)
		}
		pl := &model.Pipeline{ApplicationID: app.ID, EnvironmentID: &env.ID, JenkinsJob: "job", Provider: model.PipelineProviderDAG}
		if err := db.Create(pl).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Unscoped().Delete(&model.Pipeline{}, "id = ?", pl.ID)
			db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID)
			db.Unscoped().Delete(&model.Environment{}, "id = ?", env.ID)
		})

		newName := fmt.Sprintf("w1-pl-env-renamed-%d", seq)
		if _, err := envSvc.Update(ctx, env.ID, UpdateEnvironmentInput{Name: &newName}); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
			t.Fatalf("存在关联流水线的环境应禁止改名，实际: %v", err)
		}
		if err := envSvc.Delete(ctx, env.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
			t.Fatalf("存在关联流水线的环境应禁止删除，实际: %v", err)
		}
	})
}
