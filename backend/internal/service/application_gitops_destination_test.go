package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
)

// Reproduce the real zh project constraint without a database or live cluster.
func TestGitOpsFirstDeploymentDestination(t *testing.T) {
	for _, recreate := range []bool{false, true} {
		name := "first-deployment"
		if recreate {
			name = "approval-or-rollback-recreation"
		}
		t.Run(name, func(t *testing.T) {
			created := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/applications/unideploy-zh" {
					if r.URL.Query().Get("project") != "zh" {
						t.Error("missing project scope")
					}
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/applications" || r.URL.Query().Get("upsert") != "true" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var manifest map[string]any
				if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				spec := manifest["spec"].(map[string]any)
				dest := spec["destination"].(map[string]any)
				if spec["project"] != "zh" || dest["server"] != "https://kubernetes.default.svc" || dest["namespace"] != "kr-local" {
					t.Errorf("destination rejected by project zh: %+v", dest)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				source := spec["source"].(map[string]any)
				helm := source["helm"].(map[string]any)
				if source["repoURL"] != "https://git.example/gitops-configs.git" || source["targetRevision"] != "master" || source["path"] != "templates/generic" || helm["releaseName"] != "unideploy" {
					t.Errorf("wrong GitOps source: %+v", source)
				}
				if !reflect.DeepEqual(helm["valueFiles"], []any{"../../apps/unideploy/values.yaml"}) {
					t.Error("lost application values file")
				}
				if !reflect.DeepEqual(helm["parameters"], []any{map[string]any{"name": "image.tag", "value": "origin-master-6"}}) {
					t.Error("must only override the requested image tag")
				}
				if _, ok := spec["syncPolicy"].(map[string]any)["automated"]; !ok {
					t.Error("first creation must enable automatic sync")
				}
				created++
				w.WriteHeader(http.StatusCreated)
			}))
			defer srv.Close()
			app := &model.Application{Name: "unideploy", GitOps: &model.GitOpsBinding{
				Namespace: "kr-local", RepoURL: "https://git.example/gitops-configs.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/unideploy/values.yaml",
			}}
			spec := argocd.ApplicationSpec{Name: "unideploy-zh", DestinationServer: "https://10.80.8.5:6443", DestinationNamespace: app.DeploymentNamespace(), ImageTag: "origin-master-6"}
			applyApplicationGitOpsSpec(app, &spec)
			client := argocd.NewClient(srv.URL, "test-token")
			var err error
			if recreate {
				err = (&DeploymentService{}).patchOrEnsureApplication(context.Background(), client, spec, "ArgoCD 调用失败: ")
			} else {
				err = client.EnsureApplication(context.Background(), spec)
			}
			if err != nil || created != 1 {
				t.Fatalf("automatic creation failed: created=%d err=%v", created, err)
			}
		})
	}
}

func TestGitOpsDestinationPreservesTakeoverAndLegacySpecs(t *testing.T) {
	for _, app := range []*model.Application{
		{Name: "legacy"},
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", Namespace: "kr-local"}},
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", Namespace: "kr-local"}, GitOps: &model.GitOpsBinding{RepoURL: "must-not-be-used"}},
	} {
		spec := argocd.ApplicationSpec{Name: app.Name, DestinationServer: "https://existing-cluster.example", DestinationNamespace: "existing-ns", RepoURL: "https://existing-repo.example", ImageTag: "current", Replicas: 3}
		before := spec
		applyApplicationGitOpsSpec(app, &spec)
		if !reflect.DeepEqual(spec, before) {
			t.Fatalf("changed existing takeover/legacy spec for %s: %+v", app.Name, spec)
		}
	}
}
