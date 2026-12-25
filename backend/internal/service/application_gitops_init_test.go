package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
)

func TestInitializeEnvGitOpsSelectedNamespaceAndCreate(t *testing.T) {
	for _, mode := range []string{"create", "reuse", "incompatible", "forbidden"} {
		t.Run(mode, func(t *testing.T) {
			db := testServiceDB(t)
			if err := db.AutoMigrate(&model.Application{}, &model.ApplicationMember{}, &model.Environment{}, &model.GitLabRepo{}, &model.ApplicationGitOpsBinding{}); err != nil {
				t.Fatal(err)
			}
			tx := db.Begin()
			defer tx.Rollback()

			appName := "bootstrap-app-" + mode
			envName := "uat-" + mode
			dir := kustomize.EnvAppDir(envName, appName)

			var gitURL string
			var gitRepo *kustomizeTestGitRepo
			if mode == "forbidden" {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusForbidden)
				}))
				t.Cleanup(srv.Close)
				gitURL = srv.URL
			} else {
				var srv *httptest.Server
				srv, gitRepo = newKustomizeTestGitRepo(t)
				gitURL = srv.URL
				if mode == "reuse" {
					gitRepo.seedDir(t, envName, appName, "kr-local", "harbor.example/team/"+appName+":v1", 3)
				} else if mode == "incompatible" {
					gitRepo.setDirFiles(dir, map[string]string{
						"kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - missing.yaml\n",
						"deployment.yaml":    "invalid",
					}, "sha-bad")
				}
			}

			repos := repository.NewGitLabRepoRepository(tx)
			repo := &model.GitLabRepo{
				Name:          "bootstrap-repo-" + mode,
				URL:           gitURL + "/devops/gitops-configs.git",
				DefaultBranch: "master",
				Purpose:       model.GitLabRepoPurposeTemplate,
				Token:         "test-token",
			}
			if err := repos.Create(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
			kube := newMockOnboardCluster(t, []string{"kr-local"}, []appsv1.Deployment{})
			env := &model.Environment{
				Name:                 envName,
				IsActive:             true,
				K8sClusterURL:        "https://k8s.uat.local",
				K8sKubeconfig:        kube,
				GitOpsRepoID:         repo.ID,
				GitOpsBranch:         "master",
				AllowCreateNamespace: true,
			}
			if err := tx.Create(env).Error; err != nil {
				t.Fatal(err)
			}

			bindingsRepo := repository.NewApplicationGitOpsBindingRepository(tx)
			svc := NewApplicationService(
				repository.NewApplicationRepository(tx),
				registry.NewManager("", "", "", ""),
				nil,
				repository.NewEnvironmentRepository(tx),
				nil,
				repository.NewApplicationMemberRepository(tx),
				nil,
			)
			svc.SetGitLabRepositories(repos)
			svc.SetGitOpsBindingRepo(bindingsRepo)

			app, err := svc.Create(context.Background(), CreateApplicationInput{
				Name:            appName,
				GitRepo:         "https://source.example/app.git",
				RegistryType:    "harbor",
				RegistryURL:     "https://harbor.example/team",
				EnvironmentID:   env.ID,
				Namespace:       "kr-local",
				DefaultReplicas: 2,
				CPURequest:      "100m",
				MemoryRequest:   "128Mi",
				CPULimit:        "500m",
				MemoryLimit:     "1Gi",
				ServicePort:     8080,
				CreateService:   true,
			}, "tester", "00000000-0000-0000-0000-00000000a001")

			wantFail := mode == "forbidden" || mode == "incompatible"
			if (err != nil) != wantFail {
				t.Fatalf("mode=%s unexpected result: err=%v", mode, err)
			}
			var count int64
			tx.Model(&model.Application{}).Where("name = ?", appName).Count(&count)
			if wantFail {
				if count != 0 {
					t.Fatal("failed initialization must roll back application")
				}
				return
			}

			row, err := bindingsRepo.Find(context.Background(), app.ID, env.ID)
			if err != nil || row == nil || row.KustomizePath != dir || row.Namespace != "kr-local" || row.Origin != model.GitOpsOriginCreated {
				t.Fatalf("binding not persisted: row=%+v err=%v", row, err)
			}
			role, ok, err := svc.members.RoleOf(context.Background(), app.ID, "00000000-0000-0000-0000-00000000a001")
			if err != nil || !ok || role != model.AppMemberRoleOwner {
				t.Fatal("owner missing")
			}
			if mode == "reuse" {
				if len(gitRepo.commits()) != 0 {
					t.Fatalf("existing valid Kustomize manifests must be reused without overwrite, got %d commits", len(gitRepo.commits()))
				}
				return
			}
			if len(gitRepo.commits()) != 1 {
				t.Fatalf("expected 1 atomic commit creating Kustomize manifests, got %d", len(gitRepo.commits()))
			}
			if gitRepo.fileContent(path.Join(dir, "service.yaml")) == "" {
				t.Fatal("create_service=true with service_port=8080 should generate service.yaml")
			}
			if app.CPURequest != "100m" || app.MemoryRequest != "128Mi" {
				t.Fatalf("CPURequest/MemoryRequest not persisted on Application: %+v", app)
			}
		})
	}
}

func TestGitOpsDeploymentCreatesArgoApplication(t *testing.T) {
	for _, scenario := range []string{"direct", "approved"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			db := testServiceDB(t)
			if err := db.AutoMigrate(&model.ApplicationGitOpsBinding{}); err != nil {
				t.Fatal(err)
			}
			git, gitRepo := newKustomizeTestGitRepo(t)
			srv, argo := newFakeArgoWriter(t, "v2", "Healthy", "Synced")

			appName := "bootstrap-deploy-" + scenario + "-" + model.NewUUID()[:6]
			envName := "bootstrap-env-" + scenario + "-" + model.NewUUID()[:6]
			dir := gitRepo.seedDir(t, envName, appName, "kr-local", "example.com/"+appName+":current", 1)

			repo := model.GitLabRepo{
				Name:          "bootstrap-config-" + scenario + "-" + model.NewUUID()[:6],
				URL:           git.URL + "/team/config.git",
				Purpose:       model.GitLabRepoPurposeTemplate,
				Token:         "fixture-token",
				DefaultBranch: "master",
			}
			createDeploymentFixtureRow(t, db, &repo)
			env := &model.Environment{
				Name:             envName,
				ArgoCDURL:        srv.URL,
				ArgoCDToken:      "test",
				K8sClusterURL:    "https://cluster.example",
				IsActive:         true,
				RequireApproval:  scenario == "approved",
				DefaultApprovers: model.StringList{"reviewer"},
			}
			createDeploymentFixtureRow(t, db, env)
			app := &model.Application{
				Name:      appName,
				GitRepo:   "https://source.example/app.git",
				CreatedBy: "tester",
				GitOps: &model.GitOpsBinding{
					EnvironmentID: env.ID,
					Namespace:     "kr-local",
					RepoURL:       repo.URL,
					Revision:      "master",
					KustomizePath: dir,
					ValuesPath:    dir + "/kustomization.yaml",
					AutoSync:      true,
					SelfHeal:      true,
				},
			}
			createDeploymentFixtureRow(t, db, app)
			bindingRow := &model.ApplicationGitOpsBinding{
				ApplicationID:     app.ID,
				EnvironmentID:     env.ID,
				Namespace:         "kr-local",
				RepoURL:           repo.URL,
				Revision:          "master",
				KustomizePath:     dir,
				ValuesPath:        dir + "/kustomization.yaml",
				WorkloadKind:      model.WorkloadKindDeployment,
				WorkloadName:      appName,
				TargetContainer:   appName,
				ArgoCDApplication: kustomize.ArgoCDApplicationName(appName, envName),
				Project:           envName,
				AutoSync:          true,
				SelfHeal:          true,
			}
			if err := db.Create(bindingRow).Error; err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				db.Unscoped().Delete(&model.ApplicationGitOpsBinding{}, "id = ?", bindingRow.ID)
			})

			deploys, approvals := repository.NewDeploymentRepository(db), repository.NewApprovalRepository(db)
			svc := newPollingTestService(t, db, nil)
			bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
			svc.SetApplicationService(&ApplicationService{
				apps:           repository.NewApplicationRepository(db),
				envs:           repository.NewEnvironmentRepository(db),
				gitlabs:        repository.NewGitLabRepoRepository(db),
				gitopsBindings: bindingsRepo,
			})
			svc.SetPollingGate(func() bool { return false })
			registerDeploymentFixtureCleanup(t, db, svc, app.ID, env.ID)

			rec, err := svc.CreateDeployment(ctx, CreateDeploymentInput{
				ApplicationID: app.ID,
				EnvironmentID: env.ID,
				ImageTag:      "v2",
			}, middleware.CurrentUser{Username: "tester", Role: model.RoleAdmin})
			if err != nil {
				t.Fatal(err)
			}
			if rec.Target == nil || rec.Target.ArgoCreateState != model.ArgoCreateAllowed || rec.Target.ArgoUID != "" {
				t.Fatalf("expected create-only admission: %+v", rec.Target)
			}
			if env.RequireApproval {
				if rec.Status != model.DeploymentStatusPendingApproval || argo.writeCount() != 0 || len(gitRepo.commits()) != 0 {
					t.Fatal("application must not be created or committed before approval")
				}
				reviewer := seedApprovalActor(t, db, "reviewer", model.RoleOps)
				if ok, err := approvals.ApproveTx(ctx, rec.ID, reviewer.ID, ""); err != nil || !ok {
					t.Fatalf("approve: %v %v", ok, err)
				}
				if _, err := svc.ExecuteApprovedDeployment(ctx, rec.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				waitForBackgroundChain(t, svc, rec.ID)
			}

			saved, err := deploys.FindByID(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := svc.argo(env).GetApplicationInProject(ctx, saved.ArgoCDApplicationName, env.Name)
			if err != nil {
				t.Fatal(err)
			}
			meta := manifest["metadata"].(map[string]any)
			if saved.Target == nil || saved.Target.ArgoUID == "" || saved.Target.ArgoUID != meta["uid"] || saved.Target.ArgoCreateState != "" || saved.AppliedAt == nil || argo.writeCount() != 1 {
				t.Fatalf("expected one confirmed create: status=%s target=%+v applied=%v", saved.Status, saved.Target, saved.AppliedAt)
			}
			if meta["annotations"].(map[string]any)[deploymentCreateAnnotation] != rec.ID || saved.Namespace != "kr-local" || !liveHasAutomatedSync(manifest) {
				t.Fatal("created application lost its ownership marker, namespace or automatic sync")
			}
			src := manifest["spec"].(map[string]any)["source"].(map[string]any)
			if src["path"] != dir || src["helm"] != nil {
				t.Fatalf("v2.0 created ArgoCD Application must point directly to Kustomize dir without helm: %+v", src)
			}
			if !strings.Contains(gitRepo.fileContent(path.Join(dir, "kustomization.yaml")), "example.com/"+appName+":v2") {
				t.Fatalf("expected v2 image committed to kustomization.yaml:\n%s", gitRepo.fileContent(path.Join(dir, "kustomization.yaml")))
			}
			if err := verifyDeploymentImageSpec(manifest, deploymentSpec(*saved.Target, app, "v2")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
