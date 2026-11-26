package service

import (
	"reflect"
	"testing"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
)

func TestGitOpsFirstDeploymentDestination(t *testing.T) {
	app := &model.Application{Name: "unideploy", GitOps: &model.GitOpsBinding{
		Namespace: "kr-local", RepoURL: "https://git.example/gitops-configs.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/unideploy/values.yaml",
	}}
	env := &model.Environment{Name: "dev", K8sClusterURL: "https://10.80.8.5:6443", IsActive: true}
	target, err := resolveDeploymentTarget(app, env, "", "")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := argocd.RenderApplicationMap(deploymentSpec(target, app, "origin-master-6"))
	if err != nil {
		t.Fatal(err)
	}
	spec := manifest["spec"].(map[string]any)
	dest := spec["destination"].(map[string]any)
	if spec["project"] != "dev" || dest["server"] != "https://kubernetes.default.svc" || dest["namespace"] != "kr-local" {
		t.Fatalf("destination rejected by project dev: %+v", dest)
	}
	source := spec["source"].(map[string]any)
	helm := source["helm"].(map[string]any)
	if source["repoURL"] != app.GitOps.RepoURL || source["targetRevision"] != "master" || source["path"] != "templates/generic" || helm["releaseName"] != app.Name {
		t.Fatalf("wrong GitOps source: %+v", source)
	}
	if !reflect.DeepEqual(helm["valueFiles"], []any{"../../apps/unideploy/values.yaml"}) {
		t.Fatal("lost application values file")
	}
	if !reflect.DeepEqual(helm["parameters"], []any{map[string]any{"name": "image.tag", "value": "origin-master-6"}}) {
		t.Fatal("must only override the requested image tag")
	}
	if !liveHasAutomatedSync(manifest) {
		t.Fatal("first creation must enable automatic sync")
	}
}

// 接管应用由 resolveDeploymentTarget 取绑定模板仓填充（GitOps 源码仓即使存在也不使用）；
// legacy（无绑定）保持源码仓部署形态
func TestGitOpsDestinationPreservesTakeoverAndLegacySpecs(t *testing.T) {
	env := &model.Environment{ID: "00000000-0000-0000-0000-00000000e041", Name: "dev", K8sClusterURL: "https://10.80.8.5:6443", IsActive: true}
	legacy := &model.Application{Name: "legacy", GitRepo: "https://git.example/legacy.git"}
	target, err := resolveDeploymentTarget(legacy, env, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spec := deploymentSpec(target, legacy, "current")
	if spec.RepoURL != legacy.GitRepo || spec.DestinationServer != env.K8sClusterURL || spec.ValuesFiles != nil {
		t.Fatalf("changed legacy spec: %+v", spec)
	}
	for _, app := range []*model.Application{
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, ArgoCDApplication: "office-bpm-dev", Namespace: "kr-local", RepoURL: "https://git.example/configs.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/office-bpm/values.yaml"}},
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, ArgoCDApplication: "office-bpm-dev", Namespace: "kr-local", RepoURL: "https://git.example/configs.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/office-bpm/values.yaml"}, GitOps: &model.GitOpsBinding{RepoURL: "must-not-be-used"}},
	} {
		target, err := resolveDeploymentTarget(app, env, "", "")
		if err != nil {
			t.Fatal(err)
		}
		spec := deploymentSpec(target, app, "current")
		if spec.RepoURL != "https://git.example/configs.git" || spec.TargetRevision != "master" || spec.Path != "templates/generic" {
			t.Fatalf("takeover binding not applied for %s: %+v", app.Name, spec)
		}
		if spec.DestinationServer != "https://kubernetes.default.svc" || spec.DestinationNamespace != "kr-local" {
			t.Fatalf("takeover destination must be in-cluster binding namespace: %+v", spec)
		}
		if !reflect.DeepEqual(spec.ValuesFiles, []string{"../../apps/office-bpm/values.yaml"}) || spec.ReleaseName != app.Name || !spec.UseValuesReplicas {
			t.Fatalf("takeover values/release not applied: %+v", spec)
		}
	}
}
