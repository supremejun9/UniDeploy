package k8s

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"testing"
)

func TestDeploymentImageReadiness(t *testing.T) {
	one := int32(1)
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app", Generation: 2}, Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "registry/app:v2"}, {Name: "sidecar", Image: "registry/sidecar:v1"}}}}}, Status: appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}}
	if !deploymentHasImage(d, "registry/app:v2", true) {
		t.Fatal("ready target image should match")
	}
	if deploymentHasImage(d, "registry/sidecar:v1", true) {
		t.Fatal("sidecar must not match primary image")
	}
	if deploymentHasImage(d, "registry/app:v1", true) {
		t.Fatal("old image matched")
	}
	d.Status.ObservedGeneration = 1
	if deploymentHasImage(d, "registry/app:v2", true) {
		t.Fatal("unobserved generation matched")
	}
	d.Status.ObservedGeneration = 2
	d.Status.UpdatedReplicas = 0
	if deploymentHasImage(d, "registry/app:v2", true) {
		t.Fatal("incomplete rollout matched")
	}
	if !deploymentHasImage(d, "registry/app:v2", false) {
		t.Fatal("image observation should allow detecting degradation")
	}
	zero := int32(0)
	d.Spec.Replicas = &zero
	d.Status.Replicas = 0
	d.Status.ReadyReplicas = 0
	d.Status.AvailableReplicas = 0
	if !deploymentHasImage(d, "registry/app:v2", true) {
		t.Fatal("scaled-to-zero deployment must be verifiable")
	}
}
