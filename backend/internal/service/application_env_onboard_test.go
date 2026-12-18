package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func newMockOnboardGitLab(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	files := map[string]string{
		"templates/generic/Chart.yaml":  "apiVersion: v2\nname: generic\nversion: 1.0.0\n",
		"templates/generic/values.yaml": "service: {enabled: false}\n",
	}
	committed := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := r.URL.Path
		if strings.Contains(path, "/branches/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "master"})
			return
		}
		if strings.HasSuffix(path, "/commits") {
			var body struct {
				Actions []struct {
					Action, Content string
					FilePath        string `json:"file_path"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, a := range body.Actions {
				raw, _ := base64.StdEncoding.DecodeString(a.Content)
				files[a.FilePath] = string(raw)
				committed = append(committed, a.FilePath)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "commit-1"})
			return
		}
		for filePath, text := range files {
			if strings.Contains(path, filePath) {
				_ = json.NewEncoder(w).Encode(map[string]string{
					"content":        base64.StdEncoding.EncodeToString([]byte(text)),
					"last_commit_id": "v1",
				})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(committed))
		copy(out, committed)
		return out
	}
}

func newMockOnboardCluster(t *testing.T, namespaces []string, deployments []appsv1.Deployment) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/namespaces":
			items := make([]corev1.Namespace, 0, len(namespaces))
			for _, ns := range namespaces {
				items = append(items, corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{Name: ns},
					Status:     corev1.NamespaceStatus{Phase: corev1.NamespaceActive},
				})
			}
			_ = json.NewEncoder(w).Encode(corev1.NamespaceList{Items: items})
		case r.URL.Path == "/apis/apps/v1/deployments":
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{Items: deployments})
		case strings.HasPrefix(r.URL.Path, "/apis/apps/v1/namespaces/") && strings.Contains(r.URL.Path, "/deployments/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/apis/apps/v1/namespaces/"), "/")
			if len(parts) == 3 {
				ns, name := parts[0], parts[2]
				for i := range deployments {
					if deployments[i].Namespace == ns && deployments[i].Name == name {
						_ = json.NewEncoder(w).Encode(deployments[i])
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return "apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + srv.URL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n"
}

func TestEnvironmentOnboardPreflightAndBind(t *testing.T) {
	ctx := context.Background()
	db := testServiceDB(t)
	git, committedPaths := newMockOnboardGitLab(t)
	repo := model.GitLabRepo{
		Name:          "onboard-template-" + model.NewUUID()[:8],
		URL:           git.URL + "/team/config.git",
		Purpose:       model.GitLabRepoPurposeTemplate,
		Token:         "fixture-token",
		DefaultBranch: "master",
	}
	createDeploymentFixtureRow(t, db, &repo)

	uatEnv := &model.Environment{Name: "uat-" + model.NewUUID()[:6], K8sClusterURL: "https://uat.k8s", ArgoCDURL: "https://uat.argo", IsActive: true}
	createDeploymentFixtureRow(t, db, uatEnv)

	r2 := int32(2)
	occupiedKube := newMockOnboardCluster(t, []string{"default", "kr-local"}, []appsv1.Deployment{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "onboard-app", Namespace: "kr-local"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &r2,
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "onboard-app", Image: "harbor.example.com/dist/onboard-app:1.0"}}},
				},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 2},
		},
	})
	occupiedEnv := &model.Environment{Name: "dev-occ-" + model.NewUUID()[:6], K8sClusterURL: "https://dev.k8s", K8sKubeconfig: occupiedKube, ArgoCDURL: "https://dev.argo", IsActive: true}
	createDeploymentFixtureRow(t, db, occupiedEnv)

	cleanKube := newMockOnboardCluster(t, []string{"default", "kr-local"}, nil)
	cleanEnv := &model.Environment{Name: "dev-clean-" + model.NewUUID()[:6], K8sClusterURL: "https://clean.k8s", K8sKubeconfig: cleanKube, ArgoCDURL: "https://clean.argo", IsActive: true}
	createDeploymentFixtureRow(t, db, cleanEnv)

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	svc := NewApplicationService(appsRepo, registry.NewManager("", "", "", ""), nil, envsRepo, nil, nil, nil)
	svc.SetGitLabRepositories(repository.NewGitLabRepoRepository(db))
	svc.SetGitOpsBindingRepo(bindingsRepo)

	t.Run("接管进行中锁定其他环境接入", func(t *testing.T) {
		app := &model.Application{
			Name:      "onboard-locked-" + model.NewUUID()[:6],
			GitRepo:   "https://git.example/app.git",
			CreatedBy: "tester",
			Takeover: &model.TakeoverBinding{
				Status: model.TakeoverBindingStatusRegistered, EnvironmentID: uatEnv.ID,
				Namespace: "kr-local", ArgoCDApplication: "locked-uat", Project: "uat",
				RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/uat/locked/values.yaml",
			},
		}
		createDeploymentFixtureRow(t, db, app)

		pre, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, cleanEnv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pre.Status != EnvOnboardStatusTakeoverLocked || pre.BlockingEnvName != uatEnv.Name {
			t.Fatalf("expected takeover_locked by %s, got %+v", uatEnv.Name, pre)
		}
		if _, err := svc.BindEnvironment(ctx, app.ID, BindEnvironmentInput{EnvironmentID: cleanEnv.ID, Namespace: "kr-local"}, "tester"); errx.Code(err) != 40901 {
			t.Fatalf("expected 409 conflict while takeover active, got %v", err)
		}
	})

	t.Run("目标集群存在同名存量负载时返回 existing_workload 并阻断绑定", func(t *testing.T) {
		app := &model.Application{
			Name:            "onboard-app",
			GitRepo:         "https://git.example/onboard-app.git",
			DefaultReplicas: 1,
			CPULimit:        "500m",
			MemoryLimit:     "1Gi",
			CreatedBy:       "tester",
			GitOps: &model.GitOpsBinding{
				EnvironmentID: uatEnv.ID, Namespace: "kr-local",
				RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic",
				ValuesPath: "apps/" + uatEnv.Name + "/onboard-app/values.yaml",
			},
		}
		createDeploymentFixtureRow(t, db, app)

		pre, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, occupiedEnv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pre.Status != EnvOnboardStatusExistingWorkload || len(pre.ExistingDeployments) != 1 || pre.ExistingDeployments[0].Namespace != "kr-local" {
			t.Fatalf("expected existing_workload in kr-local, got %+v", pre)
		}
		if _, err := svc.BindEnvironment(ctx, app.ID, BindEnvironmentInput{EnvironmentID: occupiedEnv.ID, Namespace: "default"}, "tester"); errx.Code(err) != 40901 {
			t.Fatalf("BindEnvironment must reject when cluster has same-name workload, got %v", err)
		}
		if len(committedPaths()) != 0 {
			t.Fatalf("must not write git values when blocked: %+v", committedPaths())
		}
	})

	t.Run("干净新环境预检通过并初始化 values 与绑定行（不覆盖主绑定）", func(t *testing.T) {
		appName := "onboard-clean-" + model.NewUUID()[:6]
		app := &model.Application{
			Name:            appName,
			GitRepo:         "https://git.example/" + appName + ".git",
			DefaultReplicas: 1,
			// 模拟接管毕业后未设置资源 limits 的应用，验证 bootstrapValues 兼容空 limits
			CPULimit:    "",
			MemoryLimit: "",
			CreatedBy:   "tester",
			GitOps: &model.GitOpsBinding{
				EnvironmentID: uatEnv.ID, Namespace: "kr-local",
				RepoURL: repo.URL, Revision: "master", ChartPath: "templates/generic",
				ValuesPath: "apps/" + uatEnv.Name + "/" + appName + "/values.yaml",
			},
		}
		createDeploymentFixtureRow(t, db, app)
		t.Cleanup(func() {
			db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		})

		pre, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, cleanEnv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if pre.Status != EnvOnboardStatusReady || pre.SuggestedNamespace != "kr-local" || len(pre.Namespaces) != 2 {
			t.Fatalf("expected ready preflight with suggested kr-local, got %+v", pre)
		}

		bound, err := svc.BindEnvironment(ctx, app.ID, BindEnvironmentInput{EnvironmentID: cleanEnv.ID, Namespace: "kr-local"}, "tester")
		if err != nil {
			t.Fatal(err)
		}
		wantValuesPath := "apps/" + cleanEnv.Name + "/" + appName + "/values.yaml"
		if bound.EnvironmentID != cleanEnv.ID || bound.Namespace != "kr-local" || bound.ValuesPath != wantValuesPath {
			t.Fatalf("unexpected bound GitOps: %+v", bound)
		}
		if commits := committedPaths(); len(commits) != 1 || commits[0] != wantValuesPath {
			t.Fatalf("expected single values commit %q, got %+v", wantValuesPath, commits)
		}
		// 主绑定保持指向 uatEnv，新增环境独立落入 application_gitops_bindings
		reloaded, err := appsRepo.FindByID(ctx, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.GitOps == nil || reloaded.GitOps.EnvironmentID != uatEnv.ID {
			t.Fatalf("primary GitOps binding must stay on uatEnv, got %+v", reloaded.GitOps)
		}
		row, err := bindingsRepo.Find(ctx, app.ID, cleanEnv.ID)
		if err != nil || row == nil || row.ValuesPath != wantValuesPath {
			t.Fatalf("expected persisted env binding row, got %+v %v", row, err)
		}
		// 再次预检应返回 already_bound
		again, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, cleanEnv.ID)
		if err != nil || again.Status != EnvOnboardStatusAlreadyBound {
			t.Fatalf("expected already_bound after bind, got %+v %v", again, err)
		}
	})
}

func TestResolveDeploymentTargetRejectsUnboundEnvForScopedGitOps(t *testing.T) {
	uatID := model.NewUUID()
	devEnv := &model.Environment{ID: model.NewUUID(), Name: "dev", K8sClusterURL: "https://dev.k8s", IsActive: true}
	app := &model.Application{
		Name:    "graduated-app",
		GitRepo: "https://git.example/graduated-app.git",
		GitOps: &model.GitOpsBinding{
			EnvironmentID: uatID,
			Namespace:     "kr-local",
			RepoURL:       "https://git.example/gitops.git",
			Revision:      "master",
			ChartPath:     "templates/generic",
			ValuesPath:    "apps/uat/graduated-app/values.yaml",
		},
	}
	_, err := resolveDeploymentTarget(app, devEnv, "", "", app.GitOps)
	if errx.Code(err) != 40901 {
		t.Fatalf("scoped GitOps app must not silently fall back to source repo on unbound env, got %v", err)
	}
	// 运行时调用方传的是 envBinding 未命中的 nil（主绑定在其他环境），
	// 回落主绑定后必须同样命中「禁止静默回退」护栏而非整段跳过
	_, err = resolveDeploymentTarget(app, devEnv, "", "", nil)
	if errx.Code(err) != 40901 {
		t.Fatalf("nil env binding must fall back to primary GitOps guard, got %v", err)
	}
}

func TestCreateDeploymentRejectsUnmanagedDeploymentBeforeCreate(t *testing.T) {
	ctx := context.Background()
	db := testServiceDB(t)
	git, gitState := newGitOpsFixtureRepo(t)
	argoSrv, argo := newFakeArgoWriter(t, "v2", "Healthy", "Synced")
	repo := model.GitLabRepo{
		Name:          "guard-config-" + model.NewUUID()[:8],
		URL:           git.URL + "/team/config.git",
		Purpose:       model.GitLabRepoPurposeTemplate,
		Token:         "fixture-token",
		DefaultBranch: "master",
	}
	createDeploymentFixtureRow(t, db, &repo)
	appName := "guard-unmanaged-" + model.NewUUID()[:6]
	app := &model.Application{
		Name:      appName,
		GitRepo:   "https://source.example/app.git",
		CreatedBy: "tester",
		GitOps: &model.GitOpsBinding{
			Namespace:  "kr-local",
			RepoURL:    repo.URL,
			Revision:   "master",
			ChartPath:  "templates/generic",
			ValuesPath: "apps/" + appName + "/values.yaml",
		},
	}
	createDeploymentFixtureRow(t, db, app)
	gitState.setValues(app.GitOps.ValuesPath, strings.ReplaceAll(configFixture, "office-bpm", app.Name))

	kube := newMockOnboardCluster(t, []string{"kr-local"}, []appsv1.Deployment{
		{ObjectMeta: metav1.ObjectMeta{Name: appName, Namespace: "kr-local"}},
	})
	env := &model.Environment{
		Name:          "guard-env-" + model.NewUUID()[:6],
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "test",
		K8sClusterURL: "https://cluster.example",
		K8sKubeconfig: kube,
		IsActive:      true,
	}
	createDeploymentFixtureRow(t, db, env)

	svc := newPollingTestService(t, db, nil)
	svc.SetApplicationService(&ApplicationService{apps: repository.NewApplicationRepository(db), gitlabs: repository.NewGitLabRepoRepository(db)})
	svc.SetPollingGate(func() bool { return false })
	registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)

	_, err := svc.CreateDeployment(ctx, CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v2",
	}, middleware.CurrentUser{Username: "tester", Role: model.RoleAdmin})
	if errx.Code(err) != 40901 {
		t.Fatalf("expected 409 conflict when target namespace already has unmanaged deployment, got %v", err)
	}
	if argo.writeCount() != 0 {
		t.Fatalf("must not write ArgoCD when blocked by existing workload, writes=%d", argo.writeCount())
	}
}
