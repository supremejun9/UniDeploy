package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestGitOpsMissingImageSummaryFallsBackToBoundDeployment(t *testing.T) {
	calls := 0
	image := "registry/app:v2"
	ready := int32(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/apis/apps/v1/namespaces/bound-ns/deployments/custom-workload" {
			t.Errorf("unexpected workload read: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata":   map[string]any{"name": "custom-workload", "generation": 2},
			"spec": map[string]any{
				"replicas": 1,
				"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": image}}}},
			},
			"status": map[string]any{"observedGeneration": 2, "replicas": 1, "updatedReplicas": ready, "readyReplicas": ready, "availableReplicas": ready},
		})
	}))
	defer server.Close()
	env := &model.Environment{
		ID:            "env",
		K8sKubeconfig: "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n",
	}
	record := &model.DeploymentRecord{
		EnvironmentID:         "env",
		ArgoCDApplicationName: "argo-app",
		GitOpsImage:           "registry/app:v2",
		Target:                &model.DeploymentTarget{WorkloadName: "custom-workload"},
		Application:           &model.Application{Name: "app", Takeover: &model.TakeoverBinding{EnvironmentID: "env", Namespace: "bound-ns", ArgoCDApplication: "argo-app"}},
	}
	status := &argocd.ApplicationStatus{Health: "Healthy", Sync: "Synced"}
	matched, err := matchesDeploymentImage(context.Background(), record, status, env)
	if err != nil || !matched || calls != 1 {
		t.Fatalf("missing summary fallback: %v %v %d", matched, err, calls)
	}
	image = "registry/app:v1"
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched {
		t.Fatal("old cluster image accepted")
	}
	image = "registry/app:v2"
	ready = 0
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched {
		t.Fatal("unfinished rollout accepted as success")
	}
	status.Health = "Degraded"
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); !matched {
		t.Fatal("new image degradation must be detectable")
	}
	status.Images = []string{"registry/app:v1"}
	before := calls
	if matched, _ := matchesDeploymentImage(context.Background(), record, status, env); matched || calls != before {
		t.Fatal("masked an explicit old-image summary")
	}
}

// S9：纯 GitOps / Kustomize 部署在 ArgoCD 省略 status.summary.images 时，按 EffectiveWorkloadName 直查目标集群 Deployment 收敛终态
func TestPureGitOpsMissingImageSummaryFallsBackToClusterDeployment(t *testing.T) {
	calls := 0
	image := "zh-harbor.dev.bitv-ex.com/dist/demo:latest-4"
	ready := int32(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/apis/apps/v1/namespaces/kr-local/deployments/demo-hetero" {
			t.Errorf("unexpected workload read: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata":   map[string]any{"name": "demo-hetero", "generation": 2},
			"spec": map[string]any{
				"replicas": 1,
				"template": map[string]any{
					"spec": map[string]any{
						"containers": []any{map[string]any{"name": "demo", "image": image}},
					},
				},
			},
			"status": map[string]any{
				"observedGeneration": 2,
				"replicas":           1,
				"updatedReplicas":    ready,
				"readyReplicas":      ready,
				"availableReplicas":  ready,
			},
		})
	}))
	defer server.Close()

	env := &model.Environment{
		ID:            "dev",
		K8sKubeconfig: "apiVersion: v1\nkind: Config\nclusters:\n- name: local\n  cluster:\n    server: " + server.URL + "\ncontexts:\n- name: local\n  context: {cluster: local, user: reader}\ncurrent-context: local\nusers:\n- name: reader\n  user: {}\n",
	}
	binding := &model.GitOpsBinding{WorkloadName: "demo-hetero", KustomizePath: "envs/dev/demo"}
	record := &model.DeploymentRecord{
		EnvironmentID: "dev",
		Namespace:     "kr-local",
		ImageTag:      "latest-4",
		Target:        &model.DeploymentTarget{Path: "envs/dev/demo", ValuesPath: "envs/dev/demo/kustomization.yaml", WorkloadName: "demo-hetero"},
		Application:   &model.Application{Name: "demo"},
		Environment:   env,
	}
	source := map[string]any{"path": "envs/dev/demo"}
	liveOf := func(health, sync string, images []any) map[string]any {
		return map[string]any{
			"status": map[string]any{
				"health":  map[string]any{"status": health},
				"sync":    map[string]any{"status": sync},
				"summary": map[string]any{"images": images},
			},
		}
	}

	if got, err := observedDeploymentStatus(context.Background(), record, binding, liveOf("Healthy", "Synced", nil), source); err != nil || got != model.DeploymentStatusSuccess || calls != 1 {
		t.Fatalf("expected success via cluster fallback, got=%q err=%v calls=%d", got, err, calls)
	}
	image = "zh-harbor.dev.bitv-ex.com/dist/demo:latest-3"
	if got, err := observedDeploymentStatus(context.Background(), record, binding, liveOf("Healthy", "Synced", nil), source); err != nil || got != "" {
		t.Fatalf("old cluster image must not converge, got=%q err=%v", got, err)
	}
	image = "zh-harbor.dev.bitv-ex.com/dist/demo:latest-4"
	ready = 0
	if got, err := observedDeploymentStatus(context.Background(), record, binding, liveOf("Healthy", "Synced", nil), source); err != nil || got != "" {
		t.Fatalf("unready rollout must not converge, got=%q err=%v", got, err)
	}
	if got, err := observedDeploymentStatus(context.Background(), record, binding, liveOf("Degraded", "Synced", nil), source); err != nil || got != model.DeploymentStatusFailed {
		t.Fatalf("degraded new image must converge failed, got=%q err=%v", got, err)
	}
	before := calls
	if got, err := observedDeploymentStatus(context.Background(), record, binding, liveOf("Healthy", "Synced", []any{"zh-harbor.dev.bitv-ex.com/dist/demo:latest-3"}), source); err != nil || got != "" || calls != before {
		t.Fatalf("explicit old summary must not be masked, got=%q err=%v calls=%d/%d", got, err, calls, before)
	}
}

func TestGitOpsImageTagsUseValuesRepositoryAndMatchingCredential(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.GitLabRepo{}, &model.RegistryCredential{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	registryCalls := 0
	harbor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryCalls++
		if !strings.Contains(r.URL.Path, "/projects/dist/repositories/actual-service/artifacts") {
			t.Errorf("wrong repository: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tags":[{"name":"v2","push_time":"2026-09-29T00:00:00Z"}],"push_time":"2026-09-29T00:00:00Z"}]`))
	}))
	defer harbor.Close()

	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	dir := gitRepo.seedDir(t, "dev", "office-bpm", "kr-local", strings.TrimPrefix(harbor.URL, "http://")+"/dist/actual-service:current", 1)

	repo := model.GitLabRepo{Name: "tag-config", URL: gitSrv.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	cred := model.RegistryCredential{Name: "tag-credential", Type: "harbor", RegistryURL: harbor.URL, Username: "fixture", Secret: "fixture"}
	env := model.Environment{Name: "dev", IsActive: true}
	app := model.Application{Name: "office-bpm", CreatedBy: "admin"}
	for _, v := range []any{&repo, &cred, &env, &app} {
		if err := tx.Create(v).Error; err != nil {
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
		WorkloadName:    "office-bpm",
		TargetContainer: "office-bpm",
	}
	if err := tx.Create(&binding).Error; err != nil {
		t.Fatal(err)
	}
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(tx),
		envs:           repository.NewEnvironmentRepository(tx),
		gitlabs:        repository.NewGitLabRepoRepository(tx),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(tx),
		creds:          repository.NewRegistryCredentialRepository(tx),
		registry:       registry.NewManager("", "", "", ""),
	}
	tags, err := svc.ListImageTags(context.Background(), app.ID, "", 10)
	if err != nil || len(tags) != 1 || tags[0].Tag != "v2" || registryCalls != 1 {
		t.Fatalf("tags=%+v err=%v requests=%d", tags, err, registryCalls)
	}
	wrong := model.RegistryCredential{Name: "wrong-credential", Type: "harbor", RegistryURL: "https://different.example", Username: "fixture", Secret: "fixture"}
	if err := tx.Create(&wrong).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&app).Update("registry_credential_id", wrong.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListImageTags(context.Background(), app.ID, "", 10); err == nil || registryCalls != 1 {
		t.Fatal("sent credential to mismatched host")
	}
}

func waitForBackgroundChain(t *testing.T, svc *DeploymentService, recordID string) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool {
		_, busy := svc.executing.Load(recordID)
		return !busy
	}, "后台执行链已结束")
}

// TestGitOpsUnifiedDeploymentLifecycle 验证 v2.0 Kustomize 部署生命周期：写 kustomization.yaml → hard refresh → 手动 sync → 收敛 success → 回滚
func TestGitOpsUnifiedDeploymentLifecycleAndRollback(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	argo, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")

	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	appsRepo, envsRepo := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := appsRepo.FindByID(ctx, seed.ApplicationID)
	env, _ := envsRepo.FindByID(ctx, seed.EnvironmentID)

	dir := gitRepo.seedDir(t, env.Name, app.Name, "kr-local", "example.com/"+app.Name+":v1", 3)
	repo := model.GitLabRepo{Name: "config-" + app.Name, URL: gitSrv.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	createDeploymentFixtureRow(t, db, &repo)

	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "kr-local",
		ArgoCDApplication: seed.ArgoCDApplicationName,
		Project:           env.Name,
		RepoURL:           repo.URL,
		Revision:          "master",
		KustomizePath:     dir,
		ValuesPath:        dir + "/kustomization.yaml",
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      app.Name,
		TargetContainer:   app.Name,
		AutoSync:          true,
		SelfHeal:          true,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID)
	})
	app.GitOps = bindingRow.ToBinding()
	if err := db.Save(app).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(seed).Updates(map[string]any{
		"image_tag":       "v1",
		"namespace":       "kr-local",
		"path":            dir,
		"target_revision": "master",
	}).Error; err != nil {
		t.Fatal(err)
	}
	uid := argoState.seedDeployment(t, db, seed, "v1", true)
	pinExistingDeploymentFixture(t, db, seed, uid, true)

	deploys := repository.NewDeploymentRepository(db)
	bindings := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := &ApplicationService{apps: appsRepo, envs: envsRepo, gitlabs: repository.NewGitLabRepoRepository(db), gitopsBindings: bindings}
	svc := NewDeploymentService(appsRepo, envsRepo, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(appSvc)
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}

	// 1. 部署 v2：写 kustomization.yaml + hard refresh
	rec, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}, user)
	if err != nil {
		t.Fatal(err)
	}
	waitForBackgroundChain(t, svc, rec.ID)
	rec, err = deploys.FindByID(ctx, rec.ID)
	if err != nil || rec.AppliedAt == nil || argoState.refreshCount() == 0 {
		t.Fatalf("expected AppliedAt and ArgoCD hard refresh: rec=%+v refreshes=%d err=%v", rec, argoState.refreshCount(), err)
	}
	argoState.setLiveTag("v2")
	if _, handled, err := svc.HandleArgoCDStatusChange(ctx, seed.ArgoCDApplicationName); err != nil || !handled {
		t.Fatalf("v2 convergence failed: handled=%v err=%v", handled, err)
	}
	if got := recordStatus(t, db, rec.ID); got != model.DeploymentStatusSuccess {
		t.Fatalf("expected success status, got %s", got)
	}

	// 2. 回滚到 v1：写回 v1 镜像且保留 replicas: 3
	rolled, err := svc.RollbackDeployment(ctx, seed.ID, RollbackInput{Reason: "restore v1"}, user)
	if err != nil || rolled.RollbackFrom == nil || *rolled.RollbackFrom != seed.ID {
		t.Fatalf("rollback failed: %+v %v", rolled, err)
	}
	waitForBackgroundChain(t, svc, rolled.ID)
	kustContent := gitRepo.fileContent(path.Join(dir, "kustomization.yaml"))
	if !strings.Contains(kustContent, "example.com/"+app.Name+":v1") {
		t.Fatalf("rollback did not write v1 image:\n%s", kustContent)
	}
	sum, err := kustomize.InspectManifests(map[string]string{
		"kustomization.yaml": kustContent,
		"deployment.yaml":    gitRepo.fileContent(path.Join(dir, "deployment.yaml")),
	}, app.Name, app.Name)
	if err != nil || sum.Replicas != 3 {
		t.Fatalf("rollback must preserve replicas=3: sum=%+v err=%v", sum, err)
	}
}

// 发版前置护栏单测：① 封网冻结拦截（附 freeze_reason，Force 放行） ② 生产拒绝 :latest ③ 镜像 Manifest 预检（404 拦截 / 命中回填 Digest）
func TestDeploymentPreFlightGuardrails(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.RegistryCredential{}, &model.ApplicationBuildConfig{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gitSrv, gitRepo := newKustomizeTestGitRepo(t)
	argo, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")

	var wantDigest = "sha256:" + strings.Repeat("e", 64)
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/":
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/manifests/missing-tag"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`))
		case strings.HasSuffix(r.URL.Path, "/manifests/v2.0.0"):
			w.Header().Set("Docker-Content-Digest", wantDigest)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer regSrv.Close()
	regHost := strings.TrimPrefix(regSrv.URL, "http://")

	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	appsRepo, envsRepo := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := appsRepo.FindByID(ctx, seed.ApplicationID)
	env, _ := envsRepo.FindByID(ctx, seed.EnvironmentID)

	dir := gitRepo.seedDir(t, env.Name, app.Name, "kr-local", regHost+"/team/"+app.Name+":v1", 1)
	repo := model.GitLabRepo{Name: "guard-repo-" + app.Name, URL: gitSrv.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "tok", DefaultBranch: "master"}
	cred := model.RegistryCredential{Name: "guard-cred-" + app.Name, Type: model.CredentialTypeHarbor, RegistryURL: regSrv.URL, Username: "robot", Secret: "secret"}
	createDeploymentFixtureRow(t, db, &repo)
	createDeploymentFixtureRow(t, db, &cred)

	buildCfgRepo := repository.NewApplicationBuildConfigRepository(db)
	if err := buildCfgRepo.Save(ctx, &model.ApplicationBuildConfig{
		ApplicationID:        app.ID,
		EnvironmentID:        env.ID,
		RegistryType:         model.CredentialTypeHarbor,
		RegistryURL:          regSrv.URL + "/team",
		RegistryCredentialID: cred.ID,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationBuildConfig{})
	})

	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "kr-local",
		ArgoCDApplication: seed.ArgoCDApplicationName,
		Project:           env.Name,
		RepoURL:           repo.URL,
		Revision:          "master",
		KustomizePath:     dir,
		ValuesPath:        dir + "/kustomization.yaml",
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      app.Name,
		TargetContainer:   app.Name,
		AutoSync:          true,
		SelfHeal:          true,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID)
	})
	app.GitOps = bindingRow.ToBinding()
	_ = db.Save(app)
	_ = db.Model(seed).Updates(map[string]any{"path": dir, "target_revision": "master", "namespace": "kr-local"})
	uid := argoState.seedDeployment(t, db, seed, "v1", true)
	pinExistingDeploymentFixture(t, db, seed, uid, true)

	bindings := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := &ApplicationService{
		apps:           appsRepo,
		envs:           envsRepo,
		gitlabs:        repository.NewGitLabRepoRepository(db),
		gitopsBindings: bindings,
		creds:          repository.NewRegistryCredentialRepository(db),
		buildConfigs:   buildCfgRepo,
		registry:       registry.NewManager("", "", "", ""),
	}
	svc := NewDeploymentService(appsRepo, envsRepo, repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(appSvc)
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}

	// ① 环境冻结拦截并返回 freeze_reason
	if err := db.Model(env).Updates(map[string]any{"is_frozen": true, "freeze_reason": "双十一大促封网"}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2.0.0"}, user)
	if errx.Code(err) != 40901 || !strings.Contains(err.Error(), "双十一大促封网") {
		t.Fatalf("expected freeze conflict with freeze_reason, got %v", err)
	}

	// ② 生产环境禁止 :latest（即使解除冻结也拒绝）
	if err := db.Model(env).Updates(map[string]any{"is_frozen": false, "is_production": true, "require_approval": true, "default_approvers": model.StringList{"ops"}}).Error; err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "latest"}, user)
	if errx.Code(err) != 40001 || !strings.Contains(err.Error(), "latest") {
		t.Fatalf("expected production latest tag rejection, got %v", err)
	}

	// ③ 镜像仓库不存在目标 Tag（404 MANIFEST_UNKNOWN）在写 GitLab 前精准拦截
	_, err = svc.CreateDeployment(ctx, CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "missing-tag"}, user)
	if errx.Code(err) != 40001 || len(gitRepo.commits()) != 0 {
		t.Fatalf("expected missing manifest rejection before Git write, got err=%v commits=%d", err, len(gitRepo.commits()))
	}

	// ④ 真实存在的镜像通过 Manifest 预检并自动回填 ImageDigest（封网时 Force=true 放行进入审批）
	if err := db.Model(env).Updates(map[string]any{"is_frozen": true, "freeze_reason": "紧急热修窗口"}).Error; err != nil {
		t.Fatal(err)
	}
	rec, err := svc.CreateDeployment(ctx, CreateDeploymentInput{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		ImageTag:        "v2.0.0",
		ImageRepository: regHost + "/team/" + app.Name,
		Force:           true,
	}, user)
	if err != nil || rec.Status != model.DeploymentStatusPendingApproval || rec.ImageDigest != wantDigest {
		t.Fatalf("expected Force=true to pass freeze and backfill ImageDigest=%q, got rec=%+v err=%v", wantDigest, rec, err)
	}
}

func TestRollbackApprovalFlagIndependent(t *testing.T) {
	db := testServiceDB(t)
	tx := db.Begin()
	t.Cleanup(func() { tx.Rollback() })
	argo, argoState := newFakeArgoWriter(t, "current", "Healthy", "Synced")
	target := seedDeploymentFixture(t, tx, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	uid := argoState.seedDeployment(t, tx, target, "current", true)
	pinExistingDeploymentFixture(t, tx, target, uid, true)
	if err := tx.Model(&model.Environment{}).Where("id = ?", target.EnvironmentID).
		Updates(map[string]any{"rollback_require_approval": true, "default_approvers": model.StringList{"ops-approver"}}).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(
		repository.NewApplicationRepository(tx), repository.NewEnvironmentRepository(tx),
		repository.NewDeploymentRepository(tx), DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(tx), nil, time.Hour)
	record, err := svc.RollbackDeployment(context.Background(), target.ID, RollbackInput{Reason: "回归排查"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("rollback with standalone approval flag should enter approval flow: %v", err)
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("standalone rollback approval flag ignored, status: %s", record.Status)
	}
	if record.RollbackFrom == nil || *record.RollbackFrom != target.ID {
		t.Fatalf("rollback intent must link source record: %+v", record.RollbackFrom)
	}
}

func TestUpdateDeploymentApplicationPreservesIgnoreDifferences(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	record := seedStartedFixture(t, db, argo.URL)
	uid := keeper.seedDeployment(t, db, record, "v1", true)
	pinExistingDeploymentFixture(t, db, record, uid, true)
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	spec := deploymentSpec(*saved.Target, saved.Application, "v2")
	ignoreRules := []any{
		map[string]any{"group": "apps", "kind": "Deployment", "jsonPointers": []any{"/spec/replicas"}},
		map[string]any{"group": "batch", "kind": "Job", "jqPathExpressions": []any{".spec.template.metadata.labels"}},
	}
	keeper.mu.Lock()
	liveSpec, _ := keeper.apps[spec.Name]["spec"].(map[string]any)
	liveSpec["ignoreDifferences"] = ignoreRules
	keeper.mu.Unlock()

	svc := newPollingTestService(t, db, nil)
	client := argocd.NewClient(argo.URL, saved.Environment.ArgoCDToken)
	changed, err := svc.updateDeploymentApplication(context.Background(), client, saved.Application, saved.Environment, spec, uid, false, false)
	if err != nil || !changed {
		t.Fatalf("首次覆盖应变更 spec：changed=%v err=%v", changed, err)
	}
	keeper.mu.Lock()
	after, _ := keeper.apps[spec.Name]["spec"].(map[string]any)
	_, stillThere := after["ignoreDifferences"]
	afterRules, _ := json.Marshal(after["ignoreDifferences"])
	wantRules, _ := json.Marshal(ignoreRules)
	patchesAfterFirst, attemptsAfterFirst := keeper.patches, keeper.writes
	keeper.mu.Unlock()
	if !stillThere || string(afterRules) != string(wantRules) {
		t.Fatalf("全量覆盖后免管规则丢失或被改写: %s", afterRules)
	}

	changed, err = svc.updateDeploymentApplication(context.Background(), client, saved.Application, saved.Environment, spec, uid, false, false)
	if err != nil || changed {
		t.Fatalf("同参数重复执行应 changed=false：changed=%v err=%v", changed, err)
	}
	keeper.mu.Lock()
	defer keeper.mu.Unlock()
	if keeper.patches != patchesAfterFirst || keeper.writes != attemptsAfterFirst {
		t.Fatalf("幂等重放不应产生额外写入：patch %d→%d write %d→%d",
			patchesAfterFirst, keeper.patches, attemptsAfterFirst, keeper.writes)
	}
}

func TestPureGitOpsGitFailureAbortsDeployment(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.DeploymentRecord{}, &model.GitLabRepo{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	gitFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(gitFail.Close)
	argo, argoState := newFakeArgoWriter(t, "v1", "Healthy", "Synced")
	seed := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "admin", argo.URL, nil)
	appsRepo, envsRepo := repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db)
	app, _ := appsRepo.FindByID(context.Background(), seed.ApplicationID)
	env, _ := envsRepo.FindByID(context.Background(), seed.EnvironmentID)
	dir := kustomize.EnvAppDir(env.Name, app.Name)
	repo := model.GitLabRepo{Name: "s5-fail-" + app.Name, URL: gitFail.URL + "/team/config.git", Purpose: model.GitLabRepoPurposeTemplate, Token: "fixture-token", DefaultBranch: "master"}
	createDeploymentFixtureRow(t, db, &repo)
	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "kr-local",
		ArgoCDApplication: seed.ArgoCDApplicationName,
		Project:           env.Name,
		RepoURL:           repo.URL,
		Revision:          "master",
		KustomizePath:     dir,
		ValuesPath:        dir + "/kustomization.yaml",
		AutoSync:          true,
		SelfHeal:          true,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID)
	})
	_ = db.Model(seed).Updates(map[string]any{"path": dir, "target_revision": "master", "namespace": "kr-local"})
	argoState.seedDeployment(t, db, seed, "v1", true)

	deploys := repository.NewDeploymentRepository(db)
	svc := NewDeploymentService(appsRepo, envsRepo, deploys, DefaultArgoCDClientFactory, repository.NewApprovalRepository(db), nil, time.Hour)
	svc.SetApplicationService(&ApplicationService{
		apps:           appsRepo,
		envs:           envsRepo,
		gitlabs:        repository.NewGitLabRepoRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	})
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)

	rec, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v2"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	waitForBackgroundChain(t, svc, rec.ID)
	saved, err := deploys.FindByID(context.Background(), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != model.DeploymentStatusFailed || saved.AppliedAt != nil {
		t.Fatalf("Git 写入失败必须中止部署并标 failed，实际 status=%s applied=%v", saved.Status, saved.AppliedAt)
	}
	if argoState.writeCount() != 0 {
		t.Fatalf("Git 失败时绝不能写入 ArgoCD，实际 writes=%d", argoState.writeCount())
	}
}
