package native

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func condition(t batchv1.JobConditionType, status corev1.ConditionStatus) batchv1.JobCondition {
	return batchv1.JobCondition{Type: t, Status: status}
}

func now() metav1.Time { return metav1.Time{Time: time.Now()} }

// 全部分支覆盖：删除中/Complete/Failed(含 DeadlineExceeded)/Suspend/排队/运行中
func TestMapJobStatus(t *testing.T) {
	cases := []struct {
		name string
		job  *batchv1.Job
		want string
	}{
		{
			name: "nil",
			job:  nil,
			want: "",
		},
		{
			name: "删除中→ABORTED",
			job: func() *batchv1.Job {
				deleting := now()
				return &batchv1.Job{
					ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleting},
					Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{condition(batchv1.JobComplete, corev1.ConditionTrue)}},
				}
			}(),
			want: BuildStatusAborted,
		},
		{
			name: "Complete→SUCCESS",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{condition(batchv1.JobComplete, corev1.ConditionTrue)}},
			},
			want: BuildStatusSuccess,
		},
		{
			name: "Failed→FAILURE",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{condition(batchv1.JobFailed, corev1.ConditionTrue)}},
			},
			want: BuildStatusFailure,
		},
		{
			name: "DeadlineExceeded经Failed条件→FAILURE",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
					Type:   batchv1.JobFailed,
					Status: corev1.ConditionTrue,
					Reason: "DeadlineExceeded",
				}}},
			},
			want: BuildStatusFailure,
		},
		{
			name: "Complete条件False不误判",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{condition(batchv1.JobComplete, corev1.ConditionFalse)}},
			},
			want: BuildStatusRunning,
		},
		{
			name: "Suspend→QUEUED",
			job: &batchv1.Job{
				Spec:   batchv1.JobSpec{Suspend: boolPtr(true)},
				Status: batchv1.JobStatus{},
			},
			want: BuildStatusQueued,
		},
		{
			name: "活跃Pod无Ready→QUEUED",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Active: 1},
			},
			want: BuildStatusQueued,
		},
		{
			name: "活跃Pod有Ready→RUNNING",
			job: &batchv1.Job{
				Status: batchv1.JobStatus{Active: 1, Ready: int32Ptr(1)},
			},
			want: BuildStatusRunning,
		},
		{
			name: "无条件→RUNNING",
			job:  &batchv1.Job{},
			want: BuildStatusRunning,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MapJobStatus(tc.job); got != tc.want {
				t.Fatalf("期望 %s，实际 %s", tc.want, got)
			}
		})
	}
}
