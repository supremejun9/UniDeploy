package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
)

func TestImageRefTagPatternSupportsDigestAndRejectsInjection(t *testing.T) {
	valid := []string{
		"v1.2.3",
		"release-2026.12",
		"v1.2.3@sha256:" + strings.Repeat("a", 64),
		"latest@sha256:" + strings.Repeat("f", 64),
	}
	for _, tag := range valid {
		if !imageRefTagPattern(tag) {
			t.Fatalf("expected valid image tag/digest %q", tag)
		}
	}
	invalid := []string{
		"",
		"-leading-dash",
		".leading-dot",
		"v1; rm -rf /",
		"v1@sha256:short",
		"v1@md5:" + strings.Repeat("a", 64),
	}
	for _, tag := range invalid {
		if imageRefTagPattern(tag) {
			t.Fatalf("expected invalid image tag/digest %q to be rejected", tag)
		}
	}
}

func TestKustomizeLiveDeploymentSourceRejectsHelmAndPathDrift(t *testing.T) {
	spec := argocd.ApplicationSpec{
		Name:                 "orders-prod",
		Project:              "prod",
		RepoURL:              "https://git.example.com/ops/gitops.git",
		TargetRevision:       "main",
		Path:                 "envs/prod/orders",
		DestinationNamespace: "orders-prod",
		DestinationServer:    "https://kubernetes.default.svc",
		Kustomize:            true,
	}
	validLive := func() map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": "orders-prod", "uid": "u-1"},
			"spec": map[string]any{
				"project":     "prod",
				"destination": map[string]any{"namespace": "orders-prod", "server": "https://kubernetes.default.svc"},
				"source":      map[string]any{"repoURL": spec.RepoURL, "targetRevision": "main", "path": "envs/prod/orders"},
			},
		}
	}
	if _, err := liveDeploymentSource(validLive(), spec, true); err != nil {
		t.Fatalf("valid Kustomize live source rejected: %v", err)
	}
	withHelm := validLive()
	withHelm["spec"].(map[string]any)["source"].(map[string]any)["helm"] = map[string]any{"valueFiles": []any{"values.yaml"}}
	if _, err := liveDeploymentSource(withHelm, spec, true); err == nil {
		t.Fatal("Kustomize deployment source must reject unexpected helm block")
	}
	wrongPath := validLive()
	wrongPath["spec"].(map[string]any)["source"].(map[string]any)["path"] = "envs/staging/orders"
	if _, err := liveDeploymentSource(wrongPath, spec, true); err == nil {
		t.Fatal("Kustomize deployment source must reject path drift")
	}
}

func TestKustomizePatchImagePreservesReplicasAndSidecar(t *testing.T) {
	files, _, err := kustomize.BuildGreenfieldManifests(kustomize.GreenfieldInput{
		Header: kustomize.HeaderMeta{
			EnvName:      "prod",
			Namespace:    "orders",
			AppName:      "orders",
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: "orders",
		},
		WorkloadName:    "orders",
		TargetContainer: "orders",
		InitialImage:    "harbor.example.com/team/orders:v1",
		Replicas:        3,
		CPURequest:      "100m",
		CPULimit:        "500m",
	})
	if err != nil {
		t.Fatal(err)
	}
	newImage := "harbor.example.com/team/orders:v2@sha256:" + strings.Repeat("b", 64)
	nextKust, _, _, err := kustomize.ApplyPatchUpdate(files, kustomize.PatchUpdateRequest{
		Header: kustomize.HeaderMeta{
			EnvName:      "prod",
			Namespace:    "orders",
			AppName:      "orders",
			WorkloadKind: model.WorkloadKindDeployment,
			WorkloadName: "orders",
		},
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    "orders",
		TargetContainer: "orders",
		Image:           &newImage,
	})
	if err != nil {
		t.Fatal(err)
	}
	files["kustomization.yaml"] = nextKust
	sum, err := kustomize.InspectManifests(files, "orders", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Image != newImage || sum.Replicas != 3 {
		t.Fatalf("expected image=%q replicas=3, got image=%q replicas=%d", newImage, sum.Image, sum.Replicas)
	}
}
