package service

import (
	"testing"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
)

func TestGitOpsFirstDeploymentDestination(t *testing.T) {
	app := &model.Application{Name: "unideploy", GitOps: &model.GitOpsBinding{
		Namespace:     "kr-local",
		RepoURL:       "https://git.example/gitops-configs.git",
		Revision:      "master",
		KustomizePath: "envs/dev/unideploy",
		ValuesPath:    "envs/dev/unideploy/kustomization.yaml",
		AutoSync:      true,
		SelfHeal:      true,
	}}
	env := &model.Environment{Name: "dev", ArgoCDProject: "dev", K8sClusterURL: "https://10.80.8.5:6443", IsActive: true}
	target, err := resolveDeploymentTarget(app, env, "", "", app.GitOps)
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
	if source["repoURL"] != app.GitOps.RepoURL || source["targetRevision"] != "master" || source["path"] != "envs/dev/unideploy" {
		t.Fatalf("wrong Kustomize GitOps source: %+v", source)
	}
	if _, hasHelm := source["helm"]; hasHelm {
		t.Fatalf("v2.0 Kustomize Application must not emit helm source block: %+v", source["helm"])
	}
	if !liveHasAutomatedSync(manifest) {
		t.Fatal("first creation with AutoSync=true must enable automatic sync")
	}
}

// 接管应用由 resolveDeploymentTarget 取绑定配置仓 envs/<env>/<app> 填充；
// legacy（无绑定）保持源码仓部署形态
func TestGitOpsDestinationPreservesTakeoverAndLegacySpecs(t *testing.T) {
	env := &model.Environment{ID: "00000000-0000-0000-0000-00000000e041", Name: "dev", K8sClusterURL: "https://10.80.8.5:6443", IsActive: true}
	legacy := &model.Application{Name: "legacy", GitRepo: "https://git.example/legacy.git"}
	target, err := resolveDeploymentTarget(legacy, env, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := deploymentSpec(target, legacy, "current")
	if spec.RepoURL != legacy.GitRepo || spec.DestinationServer != env.K8sClusterURL || spec.Kustomize {
		t.Fatalf("changed legacy spec: %+v", spec)
	}
	for _, app := range []*model.Application{
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, ArgoCDApplication: "office-bpm-dev", Namespace: "kr-local", RepoURL: "https://git.example/configs.git", Revision: "master", ChartPath: "envs/dev/office-bpm", ValuesPath: "envs/dev/office-bpm/kustomization.yaml"}},
		{Name: "office-bpm", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, ArgoCDApplication: "office-bpm-dev", Namespace: "kr-local", RepoURL: "https://git.example/configs.git", Revision: "master", ChartPath: "envs/dev/office-bpm", ValuesPath: "envs/dev/office-bpm/kustomization.yaml"}, GitOps: &model.GitOpsBinding{RepoURL: "must-not-be-used"}},
	} {
		target, err := resolveDeploymentTarget(app, env, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := deploymentSpec(target, app, "current")
		if spec.RepoURL != "https://git.example/configs.git" || spec.TargetRevision != "master" || spec.Path != "envs/dev/office-bpm" || !spec.Kustomize {
			t.Fatalf("takeover Kustomize binding not applied for %s: %+v", app.Name, spec)
		}
		if spec.DestinationServer != "https://kubernetes.default.svc" || spec.DestinationNamespace != "kr-local" {
			t.Fatalf("takeover destination must be in-cluster binding namespace: %+v", spec)
		}
	}
}
