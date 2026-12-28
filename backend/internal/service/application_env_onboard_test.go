package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sort"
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
	files := map[string]string{}
	committed := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		unescaped, _ := url.PathUnescape(r.URL.EscapedPath())
		if strings.Contains(unescaped, "/branches/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "master"})
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(unescaped, "/repository/tree") {
			if pg := r.URL.Query().Get("page"); pg != "" && pg != "1" {
				_ = json.NewEncoder(w).Encode([]map[string]string{})
				return
			}
			dir := strings.Trim(r.URL.Query().Get("path"), "/")
			prefix := dir + "/"
			nodes := make([]map[string]string, 0)
			for fp := range files {
				if strings.HasPrefix(fp, prefix) && !strings.Contains(strings.TrimPrefix(fp, prefix), "/") {
					nodes = append(nodes, map[string]string{"type": "blob", "name": path.Base(fp), "path": fp})
				}
			}
			sort.Slice(nodes, func(i, j int) bool { return nodes[i]["path"] < nodes[j]["path"] })
			_ = json.NewEncoder(w).Encode(nodes)
			return
		}
		if strings.HasSuffix(unescaped, "/commits") {
			var body struct {
				Actions []struct {
					Action, Content, Encoding string
					FilePath                  string `json:"file_path"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, a := range body.Actions {
				text := a.Content
				if a.Encoding == "base64" {
					raw, _ := base64.StdEncoding.DecodeString(a.Content)
					text = string(raw)
				}
				files[a.FilePath] = text
				committed = append(committed, a.FilePath)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "commit-1"})
			return
		}
		if strings.Contains(unescaped, "/repository/files/") {
			_, fp, _ := strings.Cut(unescaped, "/repository/files/")
			if text, ok := files[fp]; ok {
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

	uatEnv := &model.Environment{Name: "uat-" + model.NewUUID()[:6], K8sClusterURL: "https://uat.k8s", ArgoCDURL: "https://uat.argo", GitOpsRepoID: repo.ID, GitOpsBranch: "master", IsActive: true}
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
	occupiedEnv := &model.Environment{Name: "dev-occ-" + model.NewUUID()[:6], K8sClusterURL: "https://dev.k8s", K8sKubeconfig: occupiedKube, ArgoCDURL: "https://dev.argo", GitOpsRepoID: repo.ID, GitOpsBranch: "master", IsActive: true}
	createDeploymentFixtureRow(t, db, occupiedEnv)

	cleanKube := newMockOnboardCluster(t, []string{"default", "kr-local"}, nil)
	cleanEnv := &model.Environment{Name: "dev-clean-" + model.NewUUID()[:6], K8sClusterURL: "https://clean.k8s", K8sKubeconfig: cleanKube, ArgoCDURL: "https://clean.argo", GitOpsRepoID: repo.ID, GitOpsBranch: "master", IsActive: true}
	createDeploymentFixtureRow(t, db, cleanEnv)

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	svc := NewApplicationService(appsRepo, registry.NewManager("", "", "", ""), nil, envsRepo, nil, nil, nil)
	svc.SetGitLabRepositories(repository.NewGitLabRepoRepository(db))
	svc.SetGitOpsBindingRepo(bindingsRepo)

	t.Run("环境类型隔离：Host 应用禁止混接 K8s 环境", func(t *testing.T) {
		hostEnv := &model.Environment{Name: "host-" + model.NewUUID()[:6], EnvType: model.EnvTypeHost, IsActive: true}
		createDeploymentFixtureRow(t, db, hostEnv)
		app := &model.Application{
			Name:      "onboard-host-" + model.NewUUID()[:6],
			GitRepo:   "https://git.example/app.git",
			CreatedBy: "tester",
		}
		createDeploymentFixtureRow(t, db, app)
		hostBinding := &model.ApplicationGitOpsBinding{ApplicationID: app.ID, EnvironmentID: hostEnv.ID}
		if err := db.Create(hostBinding).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", hostBinding.ID)
		})

		if _, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, cleanEnv.ID); errx.Code(err) != 40001 {
			t.Fatalf("expected 40001 validation error when onboarding host app to gitops env, got %v", err)
		}
		if _, err := svc.BindEnvironment(ctx, app.ID, BindEnvironmentInput{EnvironmentID: cleanEnv.ID, Namespace: "kr-local"}, "tester"); errx.Code(err) != 40001 {
			t.Fatalf("expected 40001 validation error on BindEnvironment cross env type, got %v", err)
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

	t.Run("干净新环境预检通过并初始化 values 与绑定行（不覆盖既有环境绑定）", func(t *testing.T) {
		appName := "onboard-clean-" + model.NewUUID()[:6]
		app := &model.Application{
			Name:            appName,
			GitRepo:         "https://git.example/" + appName + ".git",
			DefaultReplicas: 1,
			CPULimit:        "",
			MemoryLimit:     "",
			CreatedBy:       "tester",
		}
		createDeploymentFixtureRow(t, db, app)
		uatDir := "envs/" + uatEnv.Name + "/" + appName
		uatRow := &model.ApplicationGitOpsBinding{
			ApplicationID: app.ID,
			EnvironmentID: uatEnv.ID,
			Namespace:     "kr-local",
			RepoURL:       repo.URL,
			Revision:      "master",
			KustomizePath: uatDir,
			ValuesPath:    uatDir + "/kustomization.yaml",
		}
		if err := db.Create(uatRow).Error; err != nil {
			t.Fatal(err)
		}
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
		wantDir := "envs/" + cleanEnv.Name + "/" + appName
		if bound.EnvironmentID != cleanEnv.ID || bound.Namespace != "kr-local" || bound.KustomizePath != wantDir {
			t.Fatalf("unexpected bound GitOps: %+v", bound)
		}
		commits := committedPaths()
		sort.Strings(commits)
		if len(commits) != 2 || commits[0] != wantDir+"/deployment.yaml" || commits[1] != wantDir+"/kustomization.yaml" {
			t.Fatalf("expected 2 kustomize files committed under %q, got %+v", wantDir, commits)
		}
		// 既有 uatEnv 绑定保持不变，新增环境独立落入 application_gitops_bindings
		stillUAT, err := bindingsRepo.Find(ctx, app.ID, uatEnv.ID)
		if err != nil || stillUAT == nil || stillUAT.KustomizePath != uatDir {
			t.Fatalf("existing uatEnv binding must stay intact, got %+v %v", stillUAT, err)
		}
		row, err := bindingsRepo.Find(ctx, app.ID, cleanEnv.ID)
		if err != nil || row == nil || row.KustomizePath != wantDir {
			t.Fatalf("expected persisted env binding row, got %+v %v", row, err)
		}
		// 再次预检应返回 already_bound
		again, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, cleanEnv.ID)
		if err != nil || again.Status != EnvOnboardStatusAlreadyBound {
			t.Fatalf("expected already_bound after bind, got %+v %v", again, err)
		}
	})

	t.Run("同集群多命名空间隔离：其他环境已纳管的同名负载不阻断新环境接入，并支持 clone_from_env_id 克隆", func(t *testing.T) {
		appName := "shared-cluster-app-" + model.NewUUID()[:6]
		sharedKube := newMockOnboardCluster(t, []string{"uat-ns", "prod-ns"}, []appsv1.Deployment{
			{
				ObjectMeta: metav1.ObjectMeta{Name: appName, Namespace: "uat-ns"},
				Spec: appsv1.DeploymentSpec{
					Replicas: &r2,
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: appName, Image: "harbor.uat/e2e/" + appName + ":v1.0.0"}}},
					},
				},
				Status: appsv1.DeploymentStatus{ReadyReplicas: 2},
			},
		})
		sharedUat := &model.Environment{Name: "suat-" + model.NewUUID()[:6], K8sClusterURL: "https://shared.k8s", K8sKubeconfig: sharedKube, ArgoCDURL: "https://shared.argo", GitOpsRepoID: repo.ID, GitOpsBranch: "master", IsActive: true}
		sharedProd := &model.Environment{Name: "sprod-" + model.NewUUID()[:6], K8sClusterURL: "https://shared.k8s", K8sKubeconfig: sharedKube, ArgoCDURL: "https://shared.argo", GitOpsRepoID: repo.ID, GitOpsBranch: "master", IsActive: true}
		createDeploymentFixtureRow(t, db, sharedUat)
		createDeploymentFixtureRow(t, db, sharedProd)

		app := &model.Application{
			Name:            appName,
			GitRepo:         "https://git.example/" + appName + ".git",
			DefaultReplicas: 1,
			CreatedBy:       "tester",
		}
		createDeploymentFixtureRow(t, db, app)
		t.Cleanup(func() {
			db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		})

		// 1. 先在 uat-ns 绑定 uat（用 cleanKube/或者直接登记 binding 行，模拟 uat 已经纳管 uat-ns/<appName>）
		uatDir := "envs/" + sharedUat.Name + "/" + appName
		uatRow := &model.ApplicationGitOpsBinding{
			ApplicationID:   app.ID,
			EnvironmentID:   sharedUat.ID,
			Namespace:       "uat-ns",
			RepoURL:         repo.URL,
			Revision:        "master",
			KustomizePath:   uatDir,
			ValuesPath:      uatDir + "/kustomization.yaml",
			WorkloadKind:    model.WorkloadKindDeployment,
			WorkloadName:    appName,
			TargetContainer: appName,
		}
		if err := db.Create(uatRow).Error; err != nil {
			t.Fatal(err)
		}

		// 2. 预检同集群的 sharedProd，不应被 uat-ns 已纳管的同名负载误判为 existing_workload
		pre, err := svc.PreflightEnvironmentOnboard(ctx, app.ID, sharedProd.ID)
		if err != nil {
			t.Fatalf("PreflightEnvironmentOnboard sharedProd: %v", err)
		}
		if pre.Status != EnvOnboardStatusReady {
			t.Fatalf("expected ready on shared cluster when existing deployment is managed by uat-ns, got %+v", pre)
		}

		// 3. 在 prod-ns 直接 init 接入应成功（不触发 409 同名冲突）
		boundProd, err := svc.BindEnvironment(ctx, app.ID, BindEnvironmentInput{
			EnvironmentID: sharedProd.ID,
			Namespace:     "prod-ns",
		}, "tester")
		if err != nil {
			t.Fatalf("BindEnvironment sharedProd: %v", err)
		}
		if boundProd.Namespace != "prod-ns" {
			t.Fatalf("expected prod-ns binding, got %+v", boundProd)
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
	git, gitRepo := newKustomizeTestGitRepo(t)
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
	envName := "guard-env-" + model.NewUUID()[:6]
	kustDir := gitRepo.seedDir(t, envName, appName, "kr-local", "example.com/"+appName+":current", 1)

	kube := newMockOnboardCluster(t, []string{"kr-local"}, []appsv1.Deployment{
		{ObjectMeta: metav1.ObjectMeta{Name: appName, Namespace: "kr-local"}},
	})
	env := &model.Environment{
		Name:          envName,
		ArgoCDURL:     argoSrv.URL,
		ArgoCDToken:   "test",
		K8sClusterURL: "https://cluster.example",
		K8sKubeconfig: kube,
		IsActive:      true,
	}
	createDeploymentFixtureRow(t, db, env)

	app := &model.Application{
		Name:      appName,
		GitRepo:   "https://source.example/app.git",
		CreatedBy: "tester",
	}
	createDeploymentFixtureRow(t, db, app)
	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       "kr-local",
		RepoURL:         repo.URL,
		Revision:        "master",
		KustomizePath:   kustDir,
		ValuesPath:      kustDir + "/kustomization.yaml",
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    appName,
		TargetContainer: appName,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID)
	})

	svc := newPollingTestService(t, db, nil)
	svc.SetApplicationService(&ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitlabs:        repository.NewGitLabRepoRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	})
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
