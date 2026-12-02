package k8s

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestPodPhaseKubectlStyleStatuses 校验 Pod 状态与 kubectl get pods STATUS 列对齐：
// 容器等待原因直出（CrashLoopBackOff/ImagePullBackOff/ContainerCreating），
// Terminating/Init:Error/Evicted 等不再被归并为 Running/Failed
func TestPodPhaseKubectlStyleStatuses(t *testing.T) {
	waiting := func(reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
	}
	pod := func(phase corev1.PodPhase, statuses ...corev1.ContainerStatus) corev1.Pod {
		return corev1.Pod{Status: corev1.PodStatus{Phase: phase, ContainerStatuses: statuses}}
	}
	cases := []struct {
		name       string
		pod        corev1.Pod
		wantStatus string
		wantReason string
	}{
		{"running", pod(corev1.PodRunning, corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}), "Running", ""},
		{"crashloop", pod(corev1.PodRunning, waiting("CrashLoopBackOff")), "CrashLoopBackOff", "CrashLoopBackOff"},
		{"imagepull", pod(corev1.PodPending, waiting("ImagePullBackOff")), "ImagePullBackOff", "ImagePullBackOff"},
		{"containercreating", pod(corev1.PodPending, waiting("ContainerCreating")), "ContainerCreating", "ContainerCreating"},
		{"pending-no-reason", pod(corev1.PodPending), "Pending", ""},
		{"failed", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed}}, "Failed", ""},
		{"evicted", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}}, "Evicted", ""},
		{"succeeded", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}, "Succeeded", ""},
		{"init-error", corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
			}}}}, "Init:Error", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStatus, gotReason := podPhase(tc.pod)
			if gotStatus != tc.wantStatus || gotReason != tc.wantReason {
				t.Fatalf("podPhase = (%q, %q), want (%q, %q)", gotStatus, gotReason, tc.wantStatus, tc.wantReason)
			}
		})
	}

	terminating := pod(corev1.PodRunning)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	if got, _ := podPhase(terminating); got != "Terminating" {
		t.Fatalf("deleting pod status = %q, want Terminating", got)
	}
}
