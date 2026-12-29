package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/crypto"
	"github.com/unideploy/unideploy/pkg/errx"
)

func strPtr(s string) *string { return &s }

func TestBuildResourcePatchToleratesUnchangedSidecarAndRejectsSidecarMutation(t *testing.T) {
	target := &kustomize.ContainerSummary{
		Name:          "app",
		IsTarget:      true,
		CPURequest:    "100m",
		MemoryRequest: "128Mi",
		CPULimit:      "500m",
		MemoryLimit:   "512Mi",
	}
	sidecar := kustomize.ContainerSummary{
		Name:          "istio-proxy",
		IsTarget:      false,
		CPURequest:    "100m",
		MemoryRequest: "128Mi",
		CPULimit:      "200m",
		MemoryLimit:   "256Mi",
	}
	all := []kustomize.ContainerSummary{*target, sidecar}

	// Frontend echoes summary.containers with unchanged sidecar (even semantically equal "0.1" == "100m") while updating main container
	patch, err := buildResourcePatch(UpdateDeploymentConfig{
		Containers: []UpdateContainerLimit{
			{
				Name:          "app",
				CPURequest:    strPtr("200m"),
				MemoryRequest: strPtr("256Mi"),
				CPULimit:      strPtr("1000m"),
				MemoryLimit:   strPtr("1Gi"),
			},
			{
				Name:          "istio-proxy",
				CPURequest:    strPtr("0.1"),
				MemoryRequest: strPtr("128Mi"),
				CPULimit:      strPtr("200m"),
				MemoryLimit:   strPtr("256Mi"),
			},
		},
	}, target, all)
	if err != nil {
		t.Fatalf("expected unchanged echoed sidecar to be tolerated without 400, got: %v", err)
	}
	if patch == nil || patch.CPURequest == nil || *patch.CPURequest != "200m" {
		t.Fatalf("expected main container patch applied, got: %+v", patch)
	}

	// Actual mutation of sidecar resources MUST fail with 400 validation error
	_, err = buildResourcePatch(UpdateDeploymentConfig{
		Containers: []UpdateContainerLimit{
			{
				Name:     "istio-proxy",
				CPULimit: strPtr("500m"),
			},
		},
	}, target, all)
	if err == nil || errx.Code(err) != 40001 {
		t.Fatalf("expected 400 validation error when mutating sidecar resources, got: %v", err)
	}
}

func TestBuildEnvHeaderMetaAndRenderGateSemanticLint(t *testing.T) {
	env := &model.Environment{
		Name:          "prod-hz",
		IsProduction:  true,
		K8sClusterURL: "https://k8s-prod-hz.internal:6443",
	}
	hdr := buildEnvHeaderMeta(env, "finance", "ledger", "Deployment", "ledger")
	if hdr.EnvDisplay != "生产环境" {
		t.Fatalf("expected EnvDisplay=生产环境, got %q", hdr.EnvDisplay)
	}
	if hdr.ClusterName != "k8s-prod-hz.internal:6443" {
		t.Fatalf("expected ClusterName derived from K8sClusterURL, got %q", hdr.ClusterName)
	}
	banner := kustomize.RenderBanner(hdr)
	if strings.Contains(banner, "default-cluster") || !strings.Contains(banner, "k8s-prod-hz.internal:6443") {
		t.Fatalf("expected RenderBanner to contain real cluster name and never default-cluster:\n%s", banner)
	}

	// renderGate must run Post-Krusty Semantic Lint and return 400 on Service selector mismatch
	gfFiles, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          hdr,
		WorkloadName:    "ledger",
		TargetContainer: "ledger",
		InitialImage:    "harbor.example.com/fin/ledger:v1",
		Replicas:        1,
		ServicePort:     8080,
		CreateService:   true,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}
	if _, err := renderGate(gfFiles); err != nil {
		t.Fatalf("valid manifests failed renderGate: %v", err)
	}

	broken := map[string]string{
		"kustomization.yaml": gfFiles["kustomization.yaml"],
		"deployment.yaml":    gfFiles["deployment.yaml"],
		"service.yaml":       strings.ReplaceAll(gfFiles["service.yaml"], "app: ledger", "app: typo-selector"),
	}
	if _, err := renderGate(broken); err == nil || errx.Code(err) != 40001 {
		t.Fatalf("expected renderGate to return 400 validation error on Service selector mismatch, got: %v", err)
	}
}

func TestValidateArgoProjectDestinationsAndAutoSleepGuard(t *testing.T) {
	env := &model.Environment{
		Name:                    "dev",
		K8sClusterURL:           "https://k8s-dev.example.com:6443",
		ArgoCDDestinationServer: "https://kubernetes.default.svc",
		DefaultNamespace:        "team-dev",
	}

	allowProj := map[string]any{
		"spec": map[string]any{
			"destinations": []any{
				map[string]any{"server": "https://kubernetes.default.svc", "namespace": "team-*"},
			},
		},
	}
	if err := validateArgoProjectDestinations(allowProj, env); err != nil {
		t.Fatalf("expected matching destination to pass, got: %v", err)
	}

	denyNSProj := map[string]any{
		"spec": map[string]any{
			"destinations": []any{
				map[string]any{"server": "*", "namespace": "other-ns"},
			},
		},
	}
	if err := validateArgoProjectDestinations(denyNSProj, env); err == nil || !strings.Contains(err.Error(), "Namespace") {
		t.Fatalf("expected unpermitted namespace error, got: %v", err)
	}

	denyServerProj := map[string]any{
		"spec": map[string]any{
			"destinations": []any{
				map[string]any{"server": "https://other-cluster:6443", "namespace": "*"},
			},
		},
	}
	if err := validateArgoProjectDestinations(denyServerProj, env); err == nil || !strings.Contains(err.Error(), "Server") {
		t.Fatalf("expected unpermitted server error, got: %v", err)
	}

	// FinOps Auto-Sleep must reject production environments and validate 5-field cron expressions
	if err := validateEnvironmentAutoSleep(true, true, "0 22 * * 1-5", "0 8 * * 1-5"); err == nil || errx.Code(err) != 40001 {
		t.Fatalf("expected enabling auto_sleep on production environment to fail with 400, got: %v", err)
	}
	if err := validateEnvironmentAutoSleep(false, true, "invalid-cron", "0 8 * * 1-5"); err == nil || errx.Code(err) != 40001 {
		t.Fatalf("expected invalid auto_sleep_cron to fail with 400, got: %v", err)
	}
	if err := validateEnvironmentAutoSleep(false, true, "0 22 * * 1-5", "0 8 * * 1-5"); err != nil {
		t.Fatalf("expected valid non-prod auto-sleep cron to pass, got: %v", err)
	}
}

func TestCrossRegistryPromoteInsecureTLSAndSourceDigestMismatch(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.Environment{},
		&model.RegistryCredential{},
		&model.ApplicationBuildConfig{},
		&model.DeploymentRecord{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	_ = crypto.Init("0123456789abcdef0123456789abcdef")

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	credsRepo := repository.NewRegistryCredentialRepository(db)
	buildCfgRepo := repository.NewApplicationBuildConfigRepository(db)
	deploysRepo := repository.NewDeploymentRepository(db)

	srcCred := &model.RegistryCredential{
		Name:                  "ut-harbor-dev-selfsigned",
		Type:                  "harbor",
		RegistryURL:           "https://harbor-dev.internal",
		Username:              "robot",
		Secret:                "sec",
		InsecureSkipTLSVerify: true,
	}
	tgtCred := &model.RegistryCredential{
		Name:                  "ut-harbor-prod",
		Type:                  "harbor",
		RegistryURL:           "https://harbor-prod.internal",
		Username:              "robot",
		Secret:                "sec",
		InsecureSkipTLSVerify: false,
	}
	for _, c := range []*model.RegistryCredential{srcCred, tgtCred} {
		if err := credsRepo.Create(context.Background(), c); err != nil {
			t.Fatalf("create cred: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(c) })
	}

	devEnv := &model.Environment{Name: "ut-promo-dev", EnvType: model.EnvTypeGitOps, IsActive: true}
	prodEnv := &model.Environment{Name: "ut-promo-prod", EnvType: model.EnvTypeGitOps, IsActive: true, IsProduction: true}
	for _, e := range []*model.Environment{devEnv, prodEnv} {
		if err := db.Create(e).Error; err != nil {
			t.Fatalf("create env: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(e) })
	}

	app := &model.Application{Name: "ut-promo-app", GitRepo: "https://git.example.com/team/promo.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	for _, cfg := range []*model.ApplicationBuildConfig{
		{ApplicationID: app.ID, EnvironmentID: devEnv.ID, RegistryType: "harbor", RegistryURL: "https://harbor-dev.internal/team", RegistryCredentialID: srcCred.ID},
		{ApplicationID: app.ID, EnvironmentID: prodEnv.ID, RegistryType: "harbor", RegistryURL: "https://harbor-prod.internal/team", RegistryCredentialID: tgtCred.ID},
	} {
		if err := buildCfgRepo.Save(context.Background(), cfg); err != nil {
			t.Fatalf("save build cfg: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(cfg) })
	}

	appSvc := NewApplicationService(appsRepo, nil, credsRepo, envsRepo, nil, nil, nil)
	appSvc.buildConfigs = buildCfgRepo
	deploySvc := NewDeploymentService(appsRepo, envsRepo, deploysRepo, nil, nil, nil, 0)
	deploySvc.SetApplicationService(appSvc)

	var capturedReq CrossRegistrySyncRequest
	deploySvc.SetCrossRegistrySyncer(func(_ context.Context, req CrossRegistrySyncRequest) (*CrossRegistrySyncResult, error) {
		capturedReq = req
		return &CrossRegistrySyncResult{
			SourceDigest: "sha256:tampered11111111111111111111111111111111111111111111111111111111",
			TargetDigest: "sha256:tampered11111111111111111111111111111111111111111111111111111111",
			Copied:       true,
		}, nil
	})

	sourceRec := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: devEnv.ID,
		ImageTag:      "v1.0.0",
		ImageDigest:   "sha256:expected00000000000000000000000000000000000000000000000000000000",
	}
	_, err := deploySvc.syncCrossRegistryImageIfNeeded(context.Background(), sourceRec, prodEnv, nil)
	if !capturedReq.InsecureSkipVerify || capturedReq.SourceCred == nil || !capturedReq.SourceCred.InsecureSkipTLSVerify {
		t.Fatalf("expected InsecureSkipVerify=true propagated from source credential, got: %+v", capturedReq)
	}
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("expected 409 Conflict on source ImageDigest mismatch, got: %v", err)
	}
}

func TestApplicationConfigSecretPropagatesClusterSyncErrorsAndSoftDeletesOnDeleteAndUnbind(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.Environment{},
		&model.ApplicationSecret{},
		&model.ApplicationGitOpsBinding{},
		&model.ApplicationMember{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	_ = crypto.Init("0123456789abcdef0123456789abcdef")

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	secretsRepo := repository.NewApplicationSecretRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	membersRepo := repository.NewApplicationMemberRepository(db)

	env := &model.Environment{Name: "ut-sec-env", EnvType: model.EnvTypeGitOps, IsActive: true, DefaultNamespace: "sec-ns"}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	app := &model.Application{Name: "ut-sec-app", GitRepo: "https://git.example.com/team/sec.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	appSvc := NewApplicationService(appsRepo, nil, nil, envsRepo, nil, membersRepo, nil)
	appSvc.gitopsBindings = bindingsRepo
	secSvc := NewApplicationConfigSecretService(appSvc, secretsRepo, appsRepo, envsRepo, bindingsRepo)

	attachFalse := false
	// 1. Cross-app conflict -> 409
	secSvc.ApplySecretFn = func(_ context.Context, _ []byte, _, _ string, _ corev1.SecretType, _ map[string][]byte, _ string, _ k8s.SecretApplyOptions) error {
		return k8s.ErrPullSecretOwnedByOther
	}
	_, err := secSvc.CreateSecretWithResult(context.Background(), app.ID, CreateApplicationSecretInput{
		EnvironmentID: env.ID,
		SecretName:    "db-creds-conflict",
		Data:          map[string]string{"DB_PASS": "s3cr3t"},
		AttachEnvFrom: &attachFalse,
	}, "tester")
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("expected 409 Conflict when syncSecretToCluster hits ErrPullSecretOwnedByOther, got: %v", err)
	}

	// 2. K8s RBAC Forbidden -> 403
	secSvc.ApplySecretFn = func(_ context.Context, _ []byte, _, name string, _ corev1.SecretType, _ map[string][]byte, _ string, _ k8s.SecretApplyOptions) error {
		return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, name, nil)
	}
	_, err = secSvc.CreateSecretWithResult(context.Background(), app.ID, CreateApplicationSecretInput{
		EnvironmentID: env.ID,
		SecretName:    "db-creds-forbidden",
		Data:          map[string]string{"DB_PASS": "s3cr3t"},
		AttachEnvFrom: &attachFalse,
	}, "tester")
	if err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("expected 403 Forbidden when syncSecretToCluster hits K8s Forbidden, got: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationSecret{}).Error
	})

	// 3. Successful secret creation + UnbindEnvironment soft-deletes application_secrets for (app.ID, env.ID)
	secSvc.ApplySecretFn = func(_ context.Context, _ []byte, _, _ string, _ corev1.SecretType, _ map[string][]byte, _ string, _ k8s.SecretApplyOptions) error {
		return nil
	}
	createdRes, err := secSvc.CreateSecretWithResult(context.Background(), app.ID, CreateApplicationSecretInput{
		EnvironmentID: env.ID,
		SecretName:    "db-creds-ok",
		Data:          map[string]string{"DB_PASS": "s3cr3t"},
		AttachEnvFrom: &attachFalse,
	}, "tester")
	if err != nil || createdRes == nil {
		t.Fatalf("expected CreateSecretWithResult success, got: %v", err)
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "sec-ns",
		ArgoCDApplication: "ut-sec-app-ut-sec-env",
		Origin:            model.GitOpsOriginCreated,
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

	if _, err := appSvc.UnbindEnvironment(context.Background(), app.ID, env.ID, UnbindEnvironmentInput{Reason: "unbind"}, middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}); err != nil {
		t.Fatalf("UnbindEnvironment: %v", err)
	}
	remaining, err := secretsRepo.ListByAppAndEnv(context.Background(), app.ID, env.ID)
	if err != nil {
		t.Fatalf("ListByAppAndEnv: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected application_secrets soft-deleted after UnbindEnvironment, still found %d rows", len(remaining))
	}
}

func TestDeleteRedlineForcesArgoDetachBeforeGitDelete(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.Environment{},
		&model.GitLabRepo{},
		&model.ApplicationGitOpsBinding{},
		&model.ApplicationSecret{},
		&model.ApplicationMember{},
		&model.AuditLog{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	_ = crypto.Init("0123456789abcdef0123456789abcdef")

	var mu sync.Mutex
	var events []string
	var lastDeleteCascade string
	argoDeleted := false
	gitDeleted := false

	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		unescaped, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case r.Method == http.MethodGet && strings.Contains(unescaped, "/branches/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "main"})
		case r.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree"):
			if gitDeleted || (r.URL.Query().Get("page") != "" && r.URL.Query().Get("page") != "1") {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "kustomization.yaml", "path": "envs/ut-del-env/ut-del-app/kustomization.yaml", "type": "blob"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(unescaped, "/repository/commits"):
			events = append(events, "git_delete_dir")
			gitDeleted = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"deadbeef"}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer gitSrv.Close()
	gitRepoURL := gitSrv.URL + "/ops/gitops.git"

	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if argoDeleted {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{
					"name":            "ut-del-app-ut-del-env",
					"uid":             "uid-del-1",
					"resourceVersion": "7",
					"finalizers":      []any{"resources-finalizer.argocd.argoproj.io"},
				},
				"spec": map[string]any{
					"project": "default",
					"source": map[string]any{
						"repoURL":        gitRepoURL,
						"path":           "envs/ut-del-env/ut-del-app",
						"targetRevision": "main",
					},
					"destination": map[string]any{
						"server":    model.DefaultArgoCDDestinationServer,
						"namespace": "ut-del-app",
					},
					"syncPolicy": map[string]any{"automated": map[string]any{"prune": true}},
				},
			})
		case http.MethodPut, http.MethodPatch:
			events = append(events, "argo_clear_finalizers")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"metadata": map[string]any{"name": "ut-del-app-ut-del-env", "uid": "uid-del-1", "resourceVersion": "8"},
				"spec":     map[string]any{"project": "default"},
			})
		case http.MethodDelete:
			lastDeleteCascade = r.URL.Query().Get("cascade")
			events = append(events, "argo_delete")
			argoDeleted = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer argoSrv.Close()

	glRepo := &model.GitLabRepo{Name: "ut-del-gitops", URL: gitRepoURL, Token: "tok", DefaultBranch: "main"}
	if err := db.Create(glRepo).Error; err != nil {
		t.Fatalf("create gitlab repo: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(glRepo) })

	env := &model.Environment{
		Name:                    "ut-del-env",
		EnvType:                 model.EnvTypeGitOps,
		IsActive:                true,
		ArgoCDURL:               argoSrv.URL,
		ArgoCDToken:             "tok",
		ArgoCDDestinationServer: model.DefaultArgoCDDestinationServer,
		ArgoCDProject:           "default",
		GitOpsRepoID:            glRepo.ID,
		GitOpsBranch:            "main",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	app := &model.Application{Name: "ut-del-app", GitRepo: "https://git.example.com/team/del.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "ut-del-app",
		RepoURL:           gitRepoURL,
		Revision:          "main",
		KustomizePath:     "envs/ut-del-env/ut-del-app",
		ValuesPath:        "envs/ut-del-env/ut-del-app/kustomization.yaml",
		ArgoCDApplication: "ut-del-app-ut-del-env",
		Project:           "default",
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

	sec := &model.ApplicationSecret{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		SecretName:    "app-secret",
	}
	if err := sec.SetPlainData(map[string]string{"K": "V"}); err != nil {
		t.Fatalf("SetPlainData: %v", err)
	}
	if err := db.Create(sec).Error; err != nil {
		t.Fatalf("create secret: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(sec) })

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	gitlabsRepo := repository.NewGitLabRepoRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	secretsRepo := repository.NewApplicationSecretRepository(db)

	appSvc := NewApplicationService(appsRepo, nil, nil, envsRepo, nil, nil, nil)
	appSvc.gitopsBindings = bindingsRepo
	appSvc.SetGitLabRepositories(gitlabsRepo)
	appSvc.SetSecretRepository(secretsRepo)
	appSvc.argo = func(e *model.Environment) *argocd.Client {
		return argocd.NewClient(e.ArgoCDURL, e.ArgoCDToken)
	}

	// Non-admin trying DestroyWorkload=true MUST be rejected with 403
	err := appSvc.Delete(context.Background(), app.ID, DeleteApplicationInput{
		Reason:           "cleanup",
		User:             middleware.CurrentUser{ID: "00000000-0000-0000-0000-000000000099", Username: "ops1", Role: model.RoleOps},
		CleanupGitEnvIDs: []string{env.ID},
		ConfirmName:      app.Name,
		DestroyWorkload:  true,
	})
	if err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("expected non-admin DestroyWorkload=true rejected with 403, got: %v", err)
	}

	// Passing ONLY CleanupGitEnvIDs (without CleanupArgoEnvIDs) MUST auto-detach ArgoCD (cascade=false) BEFORE deleting Git directory!
	err = appSvc.Delete(context.Background(), app.ID, DeleteApplicationInput{
		Reason:           "retire app safely",
		User:             middleware.CurrentUser{ID: "00000000-0000-0000-0000-000000000001", Username: "admin", Role: model.RoleAdmin},
		CleanupGitEnvIDs: []string{env.ID},
		CleanupConfirmed: app.Name,
	})
	if err != nil {
		t.Fatalf("Delete with CleanupGitEnvIDs failed: %v", err)
	}
	if lastDeleteCascade != "false" {
		t.Fatalf("expected default non-cascade ArgoCD delete (cascade=false), got %q", lastDeleteCascade)
	}
	if len(events) < 3 || events[0] != "argo_clear_finalizers" || events[1] != "argo_delete" || events[len(events)-1] != "git_delete_dir" {
		t.Fatalf("expected strict ordering [argo_clear_finalizers -> argo_delete -> git_delete_dir], got: %v", events)
	}

	secsAfter, err := secretsRepo.ListByAppAndEnv(context.Background(), app.ID, env.ID)
	if err != nil {
		t.Fatalf("ListByAppAndEnv: %v", err)
	}
	if len(secsAfter) != 0 {
		t.Fatalf("expected application_secrets soft-deleted on ApplicationService.Delete, got %d", len(secsAfter))
	}
}

func TestCanaryAdmissionInApprovalEnvAndActiveVerifyingGuard(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.Environment{},
		&model.ApplicationGitOpsBinding{},
		&model.DeploymentRecord{},
		&model.DeploymentApproval{},
		&model.ApprovalStep{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": "ut-canary-app-ut-canary-prod", "uid": "uid-canary-1", "resourceVersion": "5"},
			"spec": map[string]any{
				"project": "default",
				"source": map[string]any{
					"repoURL":        "https://git.example.com/ops/gitops.git",
					"path":           "envs/ut-canary-prod/ut-canary-app",
					"targetRevision": "main",
				},
				"destination": map[string]any{
					"server":    model.DefaultArgoCDDestinationServer,
					"namespace": "ut-canary-app",
				},
			},
		})
	}))
	defer argoSrv.Close()

	env := &model.Environment{
		Name:                    "ut-canary-prod",
		EnvType:                 model.EnvTypeGitOps,
		IsActive:                true,
		IsProduction:            true,
		RequireApproval:         true,
		DefaultApprovers:        model.StringList{"approver1"},
		K8sClusterURL:           "https://k8s.example.com:6443",
		K8sKubeconfig:           "dummy-kubeconfig",
		ArgoCDURL:               argoSrv.URL,
		ArgoCDToken:             "tok",
		ArgoCDDestinationServer: model.DefaultArgoCDDestinationServer,
		ArgoCDProject:           "default",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	app := &model.Application{Name: "ut-canary-app", GitRepo: "https://git.example.com/team/canary.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "ut-canary-app",
		RepoURL:           "https://git.example.com/ops/gitops.git",
		Revision:          "main",
		KustomizePath:     "envs/ut-canary-prod/ut-canary-app",
		ValuesPath:        "envs/ut-canary-prod/ut-canary-app/kustomization.yaml",
		ArgoCDApplication: "ut-canary-app-ut-canary-prod",
		Project:           "default",
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	deploysRepo := repository.NewDeploymentRepository(db)
	approvalsRepo := repository.NewApprovalRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)

	appSvc := NewApplicationService(appsRepo, nil, nil, envsRepo, deploysRepo, nil, nil)
	appSvc.gitopsBindings = bindingsRepo

	deploySvc := NewDeploymentService(appsRepo, envsRepo, deploysRepo, func(e *model.Environment) *argocd.Client {
		return argocd.NewClient(e.ArgoCDURL, e.ArgoCDToken)
	}, approvalsRepo, nil, 0)
	deploySvc.SetApplicationService(appSvc)

	admin := middleware.CurrentUser{ID: "00000000-0000-0000-0000-000000000001", Username: "admin", Role: model.RoleAdmin}

	// 1. Canary=true in require_approval env MUST create pending_approval record with CanaryEnabled=true
	rec, err := deploySvc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v2.1.0",
		Canary:        true,
	}, admin)
	if err != nil {
		t.Fatalf("expected Canary=true in require_approval env to succeed into pending_approval, got: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("deployment_id = ?", rec.ID).Delete(&model.DeploymentApproval{}).Error
		_ = db.Unscoped().Delete(rec).Error
	})
	if rec.Status != model.DeploymentStatusPendingApproval || !rec.CanaryEnabled {
		t.Fatalf("expected status=pending_approval and CanaryEnabled=true, got status=%s canary=%v", rec.Status, rec.CanaryEnabled)
	}

	// Simulate rec finishing into verifying canary state, then verify second Canary=true deploy is blocked with 409
	if err := db.Model(rec).Updates(map[string]any{
		"status":        model.DeploymentStatusSuccess,
		"canary_status": model.CanaryStatusVerifying,
	}).Error; err != nil {
		t.Fatalf("update to verifying canary: %v", err)
	}
	_, err = deploySvc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v2.2.0",
		Canary:        true,
	}, admin)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("expected second Canary=true deploy blocked with 409 while verifying canary exists, got: %v", err)
	}
}

func TestReverseArchiveReleaseGitTagAndPreviewRollbackRelativePath(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(
		&model.Application{},
		&model.Environment{},
		&model.GitLabRepo{},
		&model.ApplicationGitOpsBinding{},
		&model.DeploymentRecord{},
	); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	_ = crypto.Init("0123456789abcdef0123456789abcdef")

	var gotTagName, gotRef string
	srcGitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/tags"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotTagName = body["tag_name"]
			gotRef = body["ref"]
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"` + gotTagName + `"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/projects/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": "main"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srcGitSrv.Close()

	gfFiles, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header:          kustomize.HeaderMeta{EnvName: "ut-tag-prod", Namespace: "fin", AppName: "ut-tag-app"},
		WorkloadName:    "ut-tag-app",
		TargetContainer: "ut-tag-app",
		InitialImage:    "harbor.example.com/fin/ut-tag-app:v1.0.0",
		Replicas:        1,
	})
	if err != nil {
		t.Fatalf("BuildGreenfieldManifests: %v", err)
	}
	histFiles, _, _, err := kustomize.UpsertConfigFile(gfFiles, kustomize.ConfigFileUpsertRequest{
		Header:          kustomize.HeaderMeta{EnvName: "ut-tag-prod", Namespace: "fin", AppName: "ut-tag-app"},
		WorkloadKind:    "Deployment",
		WorkloadName:    "ut-tag-app",
		TargetContainer: "ut-tag-app",
		Name:            "application.yaml",
		Content:         "server:\n  port: 8080\n",
		MountPath:       "/etc/app/application.yaml",
	})
	if err != nil {
		t.Fatalf("UpsertConfigFile: %v", err)
	}
	mergedHist := make(map[string]string, len(gfFiles)+len(histFiles))
	for k, v := range gfFiles {
		mergedHist[k] = v
	}
	for k, v := range histFiles {
		mergedHist[k] = v
	}

	gitopsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ref := r.URL.Query().Get("ref")
		fileSet := gfFiles
		if ref == "hist-sha-1" {
			fileSet = mergedHist
		}
		unescaped, _ := url.PathUnescape(r.URL.EscapedPath())
		switch {
		case strings.HasSuffix(unescaped, "/repository/tree"):
			if pg := r.URL.Query().Get("page"); pg != "" && pg != "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{})
				return
			}
			dir := strings.Trim(r.URL.Query().Get("path"), "/")
			baseDir := "envs/ut-tag-prod/ut-tag-app"
			nodes := make([]map[string]any, 0)
			if dir == baseDir {
				hasConfigs := false
				for name := range fileSet {
					if strings.HasPrefix(name, "configs/") {
						hasConfigs = true
						continue
					}
					nodes = append(nodes, map[string]any{
						"name": name,
						"path": baseDir + "/" + name,
						"type": "blob",
					})
				}
				if hasConfigs {
					nodes = append(nodes, map[string]any{
						"name": "configs",
						"path": baseDir + "/configs",
						"type": "tree",
					})
				}
			} else if dir == baseDir+"/configs" {
				for name := range fileSet {
					if strings.HasPrefix(name, "configs/") {
						cfgName := path.Base(name)
						nodes = append(nodes, map[string]any{
							"name": cfgName,
							"path": baseDir + "/" + name,
							"type": "blob",
						})
					}
				}
			}
			_ = json.NewEncoder(w).Encode(nodes)
		case strings.Contains(unescaped, "/repository/files/"):
			_, fp, _ := strings.Cut(unescaped, "/repository/files/")
			rel := strings.TrimPrefix(fp, "envs/ut-tag-prod/ut-tag-app/")
			content, ok := fileSet[rel]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"content":        base64.StdEncoding.EncodeToString([]byte(content)),
				"last_commit_id": ref,
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer gitopsSrv.Close()

	srcGL := &model.GitLabRepo{Name: "ut-src-gl", URL: srcGitSrv.URL + "/fin/ut-tag-app.git", Token: "src-tok", DefaultBranch: "main"}
	opsGL := &model.GitLabRepo{Name: "ut-ops-gl", URL: gitopsSrv.URL + "/ops/gitops.git", Token: "ops-tok", DefaultBranch: "main"}
	for _, g := range []*model.GitLabRepo{srcGL, opsGL} {
		if err := db.Create(g).Error; err != nil {
			t.Fatalf("create gl: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(g) })
	}

	env := &model.Environment{
		Name:                "ut-tag-prod",
		EnvType:             model.EnvTypeGitOps,
		IsActive:            true,
		IsProduction:        true,
		GitOpsRepoID:        opsGL.ID,
		GitOpsBranch:        "main",
		AutoArchiveGitTag:   true,
		ArchiveGitTagPrefix: "rel-",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("create env: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	app := &model.Application{Name: "ut-tag-app", GitRepo: srcGitSrv.URL + "/fin/ut-tag-app.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("create app: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })

	binding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		Namespace:     "fin",
		RepoURL:       opsGL.URL,
		Revision:      "main",
		KustomizePath: "envs/ut-tag-prod/ut-tag-app",
		ValuesPath:    "envs/ut-tag-prod/ut-tag-app/kustomization.yaml",
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	gitlabsRepo := repository.NewGitLabRepoRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	deploysRepo := repository.NewDeploymentRepository(db)

	appSvc := NewApplicationService(appsRepo, nil, nil, envsRepo, deploysRepo, nil, nil)
	appSvc.gitopsBindings = bindingsRepo
	appSvc.SetGitLabRepositories(gitlabsRepo)
	deploySvc := NewDeploymentService(appsRepo, envsRepo, deploysRepo, nil, nil, nil, 0)
	deploySvc.SetApplicationService(appSvc)

	rev := "9f8e7d6c"
	rec := &model.DeploymentRecord{
		ID:             "00000000-0000-0000-0000-00000000a001",
		ApplicationID:  app.ID,
		EnvironmentID:  env.ID,
		ImageTag:       "v1.4.2@sha256:abcdef",
		TargetRevision: &rev,
		Status:         model.DeploymentStatusSuccess,
	}
	if err := deploySvc.archiveReleaseGitTag(context.Background(), app, env, rec); err != nil {
		t.Fatalf("archiveReleaseGitTag: %v", err)
	}
	if gotTagName != "rel-ut-tag-prod-v1.4.2" || gotRef != "9f8e7d6c" {
		t.Fatalf("expected tag rel-ut-tag-prod-v1.4.2 at ref 9f8e7d6c, got tag=%q ref=%q", gotTagName, gotRef)
	}

	// Verify PreviewRollbackManifests preserves nested configs/application.yaml relative path (not stripped by path.Base)
	preview, err := appSvc.PreviewRollbackManifests(context.Background(), app.ID, env.ID, RollbackModeFullDirectory, "v0.9.0", "hist-sha-1")
	if err != nil {
		t.Fatalf("PreviewRollbackManifests: %v", err)
	}
	foundConfigsRelPath := false
	for _, cf := range preview.ChangedFiles {
		if cf.Path == "configs/application.yaml" {
			foundConfigsRelPath = true
			break
		}
	}
	if !foundConfigsRelPath {
		t.Fatalf("expected ChangedFiles to preserve nested relative path configs/application.yaml, got: %+v", preview.ChangedFiles)
	}
}
