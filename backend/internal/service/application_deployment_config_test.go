package service

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestSaveDeploymentConfigContainersEnvsHPAGuardAndOptimisticLock(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	suffix := model.NewUUID()[:6]
	appName := "cfg-app-" + suffix
	envName := "dev-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, envName, appName, "kr-local", "example.com/"+appName+":v1", 2)

	repo := model.GitLabRepo{Name: "cfg-repo-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "master", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok"}
	env := model.Environment{Name: envName, IsActive: true}
	app := model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{&repo, &env, &app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       "kr-local",
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   dir,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
	}
	if err := db.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", binding.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})

	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		deploys:        repository.NewDeploymentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}

	view, err := svc.GetValues(ctx, app.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. CPU request > limit 非法组合必须被拒绝
	badReq, badLim := "800m", "200m"
	if _, err := svc.SaveDeploymentConfig(ctx, app.ID, UpdateDeploymentConfig{
		Containers:    []UpdateContainerLimit{{Name: appName, CPURequest: &badReq, CPULimit: &badLim}},
		BaseCommitSHA: view.LastCommitID,
	}, "admin", env.ID); errx.Code(err) != 40001 {
		t.Fatalf("expected request > limit validation failure, got %v", err)
	}

	// 2. 乐观锁冲突：过期 base_commit_sha 拒绝提交
	three := 3
	if _, err := svc.SaveDeploymentConfig(ctx, app.ID, UpdateDeploymentConfig{
		Replicas:      &three,
		BaseCommitSHA: "stale-sha",
	}, "admin", env.ID); errx.Code(err) != 40901 {
		t.Fatalf("expected 409 conflict on stale base_commit_sha, got %v", err)
	}

	// 3. 合法 containers + replace_all_literal_envs 写入并落库快照
	cpuReq, cpuLim := "200m", "1000m"
	memReq, memLim := "256Mi", "2Gi"
	res, err := svc.SaveDeploymentConfig(ctx, app.ID, UpdateDeploymentConfig{
		Replicas: &three,
		Containers: []UpdateContainerLimit{{
			Name:          appName,
			CPURequest:    &cpuReq,
			CPULimit:      &cpuLim,
			MemoryRequest: &memReq,
			MemoryLimit:   &memLim,
		}},
		Envs:                  []kustomize.EnvOverride{{Name: "LOG_LEVEL", Value: "info"}},
		ReplaceAllLiteralEnvs: true,
		BaseCommitSHA:         view.LastCommitID,
	}, "admin", env.ID)
	if err != nil || res.CommitID == "" {
		t.Fatalf("SaveDeploymentConfig failed: res=%+v err=%v", res, err)
	}

	updatedView, err := svc.GetValues(ctx, app.ID, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedView.DeploymentConfig == nil || updatedView.DeploymentConfig.Replicas != 3 ||
		updatedView.DeploymentConfig.Containers[0].CPURequest != "200m" ||
		updatedView.DeploymentConfig.Containers[0].CPULimit != "1" ||
		!strings.Contains(updatedView.RenderedYAML, "LOG_LEVEL") {
		t.Fatalf("unexpected updated deployment config: %+v\n%s", updatedView.DeploymentConfig, updatedView.RenderedYAML)
	}

	// 4. HPA 接管副本数时禁止在平台修改 replicas
	if err := db.Model(&binding).Update("hpa_managed", true).Error; err != nil {
		t.Fatal(err)
	}
	five := 5
	if _, err := svc.SaveDeploymentConfig(ctx, app.ID, UpdateDeploymentConfig{
		Replicas:      &five,
		BaseCommitSHA: updatedView.LastCommitID,
	}, "admin", env.ID); errx.Code(err) != 40001 {
		t.Fatalf("HPA-managed binding must reject manual replica change with 40001, got %v", err)
	}
}

func TestRestartApplicationAndUpdateGitOpsSyncPolicy(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.Environment{},
		&model.ApplicationGitOpsBinding{}, &model.DeploymentRecord{}, &model.DeploymentApproval{}, &model.ApprovalStep{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	suffix := model.NewUUID()[:6]
	appName := "restart-app-" + suffix
	devName := "dev-" + suffix
	prodName := "prod-" + suffix

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	devDir := gitRepo.seedDir(t, devName, appName, "kr-local", "example.com/"+appName+":v1", 1)
	prodDir := gitRepo.seedDir(t, prodName, appName, "kr-prod", "example.com/"+appName+":v1", 2)

	argoSrv, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	for _, pair := range []struct{ envName, ns, dir string }{
		{devName, "kr-local", devDir},
		{prodName, "kr-prod", prodDir},
	} {
		autoSync, selfHeal := true, true
		m, err := argocd.RenderApplicationMap(argocd.ApplicationSpec{
			Kustomize:            true,
			Name:                 kustomize.ArgoCDApplicationName(appName, pair.envName),
			Project:              pair.envName,
			DestinationNamespace: pair.ns,
			DestinationServer:    "https://kubernetes.default.svc",
			RepoURL:              gitSrv.URL + "/team/config.git",
			TargetRevision:       "main",
			Path:                 pair.dir,
			AutoSync:             &autoSync,
			SelfHeal:             &selfHeal,
		})
		if err != nil {
			t.Fatal(err)
		}
		argoState.mu.Lock()
		argoState.save(kustomize.ArgoCDApplicationName(appName, pair.envName), m)
		argoState.mu.Unlock()
	}

	repo := model.GitLabRepo{Name: "restart-repo-" + suffix, URL: gitSrv.URL + "/team/config.git", DefaultBranch: "main", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok"}
	devEnv := model.Environment{Name: devName, IsActive: true, ArgoCDURL: argoSrv.URL, K8sClusterURL: "https://k8s.dev.local"}
	prodEnv := model.Environment{Name: prodName, IsActive: true, IsProduction: true, RequireApproval: true, DefaultApprovers: model.StringList{"ops-approver"}, ArgoCDURL: argoSrv.URL, K8sClusterURL: "https://k8s.prod.local"}
	app := model.Application{Name: appName, CreatedBy: "admin"}
	for _, row := range []any{&repo, &devEnv, &prodEnv, &app} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	devBinding := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: devEnv.ID, Namespace: "kr-local",
		RepoURL: repo.URL, Revision: "main", KustomizePath: devDir,
		WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appName, TargetContainer: appName,
		ArgoCDApplication: kustomize.ArgoCDApplicationName(appName, devName), Project: devName,
		AutoSync: true, SelfHeal: true,
	}
	prodBinding := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID, EnvironmentID: prodEnv.ID, Namespace: "kr-prod",
		RepoURL: repo.URL, Revision: "main", KustomizePath: prodDir,
		WorkloadKind: model.WorkloadKindDeployment, WorkloadName: appName, TargetContainer: appName,
		ArgoCDApplication: kustomize.ArgoCDApplicationName(appName, prodName), Project: prodName,
		AutoSync: true, SelfHeal: true,
	}
	for _, b := range []*model.ApplicationGitOpsBinding{&devBinding, &prodBinding} {
		if err := db.Create(b).Error; err != nil {
			t.Fatal(err)
		}
	}

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	deploysRepo := repository.NewDeploymentRepository(db)
	approvalsRepo := repository.NewApprovalRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)

	appSvc := &ApplicationService{
		apps:           appsRepo,
		gitlabs:        repository.NewGitLabRepoRepository(db),
		envs:           envsRepo,
		deploys:        deploysRepo,
		gitopsBindings: bindingsRepo,
		argo:           DefaultArgoCDClientFactory,
	}
	deploySvc := NewDeploymentService(appsRepo, envsRepo, deploysRepo, DefaultArgoCDClientFactory, approvalsRepo, nil, time.Hour)
	deploySvc.SetApplicationService(appSvc)
	deploySvc.SetPollingGate(func() bool { return false })
	appSvc.SetConfigChangeSubmitter(deploySvc)

	t.Cleanup(func() {
		waitUntil(t, 3*time.Second, func() bool {
			empty := true
			deploySvc.executing.Range(func(_, _ any) bool { empty = false; return false })
			return empty
		}, "restart background goroutines drained")
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id IN ?", []string{devEnv.ID, prodEnv.ID}).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.GitLabRepo{})
	})

	// 1. 免审批环境 RestartApplication：直写 GitLab restartedAt 并落 change_type="restart" 记录
	devRes, err := appSvc.RestartApplication(ctx, app.ID, devEnv.ID, "refresh configmap", "alice")
	if err != nil {
		t.Fatalf("dev RestartApplication failed: %v", err)
	}
	if devRes.PendingApproval || devRes.DeploymentID == "" || devRes.Record == nil || devRes.Record.ChangeType != model.DeploymentChangeTypeRestart {
		t.Fatalf("unexpected dev restart result: %+v", devRes)
	}
	waitForBackgroundChain(t, deploySvc, devRes.DeploymentID)
	if !strings.Contains(gitRepo.fileContent(path.Join(devDir, "kustomization.yaml")), "kubectl.kubernetes.io/restartedAt") {
		t.Fatalf("dev kustomization.yaml missing restartedAt:\n%s", gitRepo.fileContent(path.Join(devDir, "kustomization.yaml")))
	}

	// 2. 生产环境 RestartApplication：生成 pending_approval 的 change_type="restart" 审批单且暂不写 prod 目录
	commitsBeforeProd := len(gitRepo.commits())
	prodRes, err := appSvc.RestartApplication(ctx, app.ID, prodEnv.ID, "prod rolling restart", "alice")
	if err != nil {
		t.Fatalf("prod RestartApplication failed: %v", err)
	}
	if !prodRes.PendingApproval || prodRes.DeploymentID == "" || prodRes.Record == nil ||
		prodRes.Record.ChangeType != model.DeploymentChangeTypeRestart || prodRes.RenderedDiff == "" {
		t.Fatalf("unexpected prod restart result: %+v", prodRes)
	}
	if len(gitRepo.commits()) != commitsBeforeProd {
		t.Fatal("prod RestartApplication must not commit GitLab before approval")
	}

	// 3. UpdateGitOpsSyncPolicy：关闭 autoSync 并同步更新绑定行与 ArgoCD Application syncPolicy
	off := false
	updatedBinding, err := appSvc.UpdateGitOpsSyncPolicy(ctx, app.ID, devEnv.ID, &off, &off)
	if err != nil {
		t.Fatalf("UpdateGitOpsSyncPolicy failed: %v", err)
	}
	if updatedBinding.AutoSync || updatedBinding.SelfHeal {
		t.Fatalf("expected auto_sync=false self_heal=false, got %+v", updatedBinding)
	}
	liveManifest, err := DefaultArgoCDClientFactory(&devEnv).GetApplicationInProject(ctx, devBinding.ArgoCDApplication, devName)
	if err != nil {
		t.Fatal(err)
	}
	if liveHasAutomatedSync(liveManifest) {
		t.Fatalf("ArgoCD Application should have automated sync disabled after UpdateGitOpsSyncPolicy: %+v", liveManifest["spec"])
	}
}
