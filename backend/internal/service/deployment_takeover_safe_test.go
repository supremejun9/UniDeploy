package service

import (
	"testing"

	"github.com/unideploy/unideploy/internal/takeover"
)

func d(path string, existing, rendered any) takeover.DiffDetail {
	return takeover.DiffDetail{Path: path, Existing: existing, Rendered: rendered}
}

func TestHasUnexpectedWorkloadChange(t *testing.T) {
	const targetImage = "example.com/app:v2"
	cases := []struct {
		name     string
		details  []takeover.DiffDetail
		expected bool
	}{
		{"user image upgrade", []takeover.DiffDetail{d("spec.template.spec.containers[0].image", "example.com/app:v1", targetImage)}, false},
		{"image to other than requested", []takeover.DiffDetail{d("spec.template.spec.containers[0].image", "example.com/app:v1", "example.com/app:drifted")}, true},
		{"sidecar image drift", []takeover.DiffDetail{d("spec.template.spec.containers[1].image", "example.com/sidecar:1", "example.com/sidecar:2")}, true},
		{"replicas drift", []takeover.DiffDetail{d("spec.replicas", float64(3), float64(1))}, true},
		{"env drift", []takeover.DiffDetail{d("spec.template.spec.containers[0].env[0].value", "a", "b")}, true},
		{"resources drift", []takeover.DiffDetail{d("spec.template.spec.containers[0].resources.limits.cpu", "500m", "1")}, true},
		{"volumes drift", []takeover.DiffDetail{d("spec.template.spec.volumes[0].name", "a", "b")}, true},
		{"nodeSelector drift", []takeover.DiffDetail{d("spec.template.spec.nodeSelector", nil, map[string]any{"disk": "ssd"})}, true},
		{"tolerations drift", []takeover.DiffDetail{d("spec.template.spec.tolerations[0]", nil, map[string]any{"key": "x"})}, true},
		{"initContainers drift", []takeover.DiffDetail{d("spec.template.spec.initContainers[0].image", "a:1", "a:2")}, true},
		{"strategy drift", []takeover.DiffDetail{d("spec.strategy", nil, map[string]any{"type": "Recreate"})}, true},
		{"metadata only", []takeover.DiffDetail{d("metadata.labels.team", nil, "biz")}, false},
		{"image upgrade plus replicas drift", []takeover.DiffDetail{
			d("spec.template.spec.containers[0].image", "example.com/app:v1", targetImage),
			d("spec.replicas", float64(3), float64(1)),
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := len(hasUnexpectedWorkloadChange(tc.details, targetImage)) > 0; got != tc.expected {
				t.Fatalf("unexpected=%v want %v: %+v", got, tc.expected, hasUnexpectedWorkloadChange(tc.details, targetImage))
			}
		})
	}
	if got := hasUnexpectedWorkloadChange(nil, targetImage); len(got) != 0 {
		t.Fatalf("empty diff must pass: %+v", got)
	}
}

func TestLiveHasImageTagParameter(t *testing.T) {
	withTag := func(sourceKey string) map[string]any {
		helm := map[string]any{"parameters": []any{map[string]any{"name": "image.tag", "value": "v1"}}}
		spec := map[string]any{}
		if sourceKey == "source" {
			spec["source"] = map[string]any{"helm": helm}
		} else {
			spec["sources"] = []any{map[string]any{"helm": helm}}
		}
		return map[string]any{"spec": spec}
	}
	for name, live := range map[string]map[string]any{
		"single source": withTag("source"),
		"dual source":   withTag("sources"),
	} {
		if !liveHasImageTagParameter(live) {
			t.Fatalf("%s with image.tag not detected", name)
		}
	}
	without := map[string]any{"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valueFiles": []any{"../../apps/x/values.yaml"}}}}}
	if liveHasImageTagParameter(without) {
		t.Fatal("false positive on parameter-less live")
	}
	if liveHasImageTagParameter(map[string]any{}) {
		t.Fatal("false positive on empty live")
	}
}
