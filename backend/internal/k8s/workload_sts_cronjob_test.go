package k8s

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func boolRef(v bool) *bool    { return &v }
func int32Ref(v int32) *int32 { return &v }

func TestListAndDeleteStatefulSetPods(t *testing.T) {
	ctx := context.Background()
	stsUID := types.UID("sts-uid-1")
	cs := fake.NewSimpleClientset(
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "ledger", Namespace: "fin", UID: stsUID},
			Spec: appsv1.StatefulSetSpec{
				Replicas: int32Ref(2),
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "ledger"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "ledger"}},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name:  "ledger",
						Image: "harbor.local/fin/ledger:v1",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
						},
					}}},
				},
			},
			Status: appsv1.StatefulSetStatus{Replicas: 2, ReadyReplicas: 2},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ledger-0",
				Namespace: "fin",
				Labels:    map[string]string{"app": "ledger"},
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "StatefulSet", Name: "ledger", UID: stsUID, Controller: boolRef(true),
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "rogue-pod",
				Namespace: "fin",
				Labels:    map[string]string{"app": "ledger"},
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "StatefulSet", Name: "other", UID: types.UID("other-uid"), Controller: boolRef(true),
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)

	pods, err := ListWorkloadPodsWithClient(ctx, cs, "fin", "StatefulSet", "ledger")
	if err != nil {
		t.Fatalf("ListWorkloadPodsWithClient(StatefulSet): %v", err)
	}
	if len(pods) != 1 || pods[0].Name != "ledger-0" {
		t.Fatalf("expected only ledger-0, got %+v", pods)
	}

	if err := DeleteWorkloadPodWithClient(ctx, cs, "fin", "StatefulSet", "ledger", "rogue-pod"); !errors.Is(err, ErrPodNotOwnedByDeployment) {
		t.Fatalf("expected ErrPodNotOwnedByDeployment for rogue pod, got %v", err)
	}
	if err := DeleteWorkloadPodWithClient(ctx, cs, "fin", "StatefulSet", "ledger", "ledger-0"); err != nil {
		t.Fatalf("DeleteWorkloadPodWithClient(StatefulSet): %v", err)
	}

	sum, err := GetWorkloadSummaryWithClient(ctx, cs, "fin", "StatefulSet", "ledger")
	if err != nil {
		t.Fatalf("GetWorkloadSummaryWithClient(StatefulSet): %v", err)
	}
	if sum.Desired != 2 || sum.Ready != 2 || len(sum.Containers) != 1 || sum.Containers[0].CPULimit != "500m" {
		t.Fatalf("unexpected StatefulSet summary: %+v", sum)
	}
}

func TestListAndDeleteCronJobPods(t *testing.T) {
	ctx := context.Background()
	cjUID := types.UID("cj-uid-1")
	jobUID := types.UID("job-uid-1")
	otherJobUID := types.UID("job-uid-other")
	cs := fake.NewSimpleClientset(
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "nightly-report", Namespace: "ops", UID: cjUID},
			Spec: batchv1.CronJobSpec{
				Schedule: "0 2 * * *",
				Suspend:  boolRef(false),
				JobTemplate: batchv1.JobTemplateSpec{
					Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{Containers: []corev1.Container{{
								Name:  "runner",
								Image: "harbor.local/ops/report:v1",
								Resources: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							}}},
						},
					},
				},
			},
			Status: batchv1.CronJobStatus{Active: []corev1.ObjectReference{{Name: "nightly-report-1"}}},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "nightly-report-1",
				Namespace: "ops",
				UID:       jobUID,
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "CronJob", Name: "nightly-report", UID: cjUID, Controller: boolRef(true),
				}},
			},
		},
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-job-1",
				Namespace: "ops",
				UID:       otherJobUID,
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "nightly-report-1-abc",
				Namespace: "ops",
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "Job", Name: "nightly-report-1", UID: jobUID, Controller: boolRef(true),
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-job-1-xyz",
				Namespace: "ops",
				OwnerReferences: []metav1.OwnerReference{{
					Kind: "Job", Name: "other-job-1", UID: otherJobUID, Controller: boolRef(true),
				}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	)

	pods, err := ListWorkloadPodsWithClient(ctx, cs, "ops", "CronJob", "nightly-report")
	if err != nil {
		t.Fatalf("ListWorkloadPodsWithClient(CronJob): %v", err)
	}
	if len(pods) != 1 || pods[0].Name != "nightly-report-1-abc" {
		t.Fatalf("expected only nightly-report-1-abc, got %+v", pods)
	}

	if err := DeleteWorkloadPodWithClient(ctx, cs, "ops", "CronJob", "nightly-report", "other-job-1-xyz"); !errors.Is(err, ErrPodNotOwnedByDeployment) {
		t.Fatalf("expected ErrPodNotOwnedByDeployment for unrelated job pod, got %v", err)
	}
	if err := DeleteWorkloadPodWithClient(ctx, cs, "ops", "CronJob", "nightly-report", "nightly-report-1-abc"); err != nil {
		t.Fatalf("DeleteWorkloadPodWithClient(CronJob): %v", err)
	}

	sum, err := GetWorkloadSummaryWithClient(ctx, cs, "ops", "CronJob", "nightly-report")
	if err != nil {
		t.Fatalf("GetWorkloadSummaryWithClient(CronJob): %v", err)
	}
	if sum.Desired != 1 || sum.Ready != 1 || sum.Suspended || len(sum.Containers) != 1 || sum.Containers[0].MemoryLimit != "256Mi" {
		t.Fatalf("unexpected CronJob summary: %+v", sum)
	}
}
