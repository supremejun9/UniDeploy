package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func kubeconfigForTestServer(url string) []byte {
	return []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + url + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n")
}

func TestStatefulSetsAndCronJobsListGetAndTriggerOnce(t *testing.T) {
	longCronName := "super-long-production-nightly-reconciliation-cronjob-name-exceeding"
	var createdJob *batchv1.Job

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/statefulsets":
			_ = json.NewEncoder(w).Encode(appsv1.StatefulSetList{
				Items: []appsv1.StatefulSet{{ObjectMeta: metav1.ObjectMeta{Name: "redis-cluster", Namespace: "prod"}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/statefulsets/redis-cluster":
			_ = json.NewEncoder(w).Encode(appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "redis-cluster", Namespace: "prod"}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/prod/cronjobs":
			_ = json.NewEncoder(w).Encode(batchv1.CronJobList{
				Items: []batchv1.CronJob{{ObjectMeta: metav1.ObjectMeta{Name: longCronName, Namespace: "prod"}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/batch/v1/namespaces/prod/cronjobs/"+longCronName:
			_ = json.NewEncoder(w).Encode(batchv1.CronJob{
				ObjectMeta: metav1.ObjectMeta{
					Name:      longCronName,
					Namespace: "prod",
					UID:       types.UID("cj-uid-123"),
				},
				Spec: batchv1.CronJobSpec{
					Schedule: "0 2 * * *",
					JobTemplate: batchv1.JobTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{
							Labels:      map[string]string{"app": "reconcile"},
							Annotations: map[string]string{"existing": "yes"},
						},
						Spec: batchv1.JobSpec{
							Template: corev1.PodTemplateSpec{
								Spec: corev1.PodSpec{
									RestartPolicy: corev1.RestartPolicyOnFailure,
									Containers:    []corev1.Container{{Name: "job", Image: "busybox:1.36"}},
								},
							},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/prod/jobs":
			var job batchv1.Job
			if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			createdJob = &job
			_ = json.NewEncoder(w).Encode(job)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kc := kubeconfigForTestServer(srv.URL)
	ctx := context.Background()

	stsList, err := ListStatefulSets(ctx, kc, "prod")
	if err != nil || len(stsList) != 1 || stsList[0].Name != "redis-cluster" {
		t.Fatalf("ListStatefulSets = %+v, err=%v", stsList, err)
	}
	sts, err := GetStatefulSet(ctx, kc, "prod", "redis-cluster")
	if err != nil || sts.Name != "redis-cluster" {
		t.Fatalf("GetStatefulSet = %+v, err=%v", sts, err)
	}
	cjList, err := ListCronJobs(ctx, kc, "prod")
	if err != nil || len(cjList) != 1 || cjList[0].Name != longCronName {
		t.Fatalf("ListCronJobs = %+v, err=%v", cjList, err)
	}
	cj, err := GetCronJob(ctx, kc, "prod", longCronName)
	if err != nil || cj.Name != longCronName {
		t.Fatalf("GetCronJob = %+v, err=%v", cj, err)
	}

	job, err := TriggerCronJobOnce(ctx, kc, "prod", longCronName, "alice")
	if err != nil {
		t.Fatalf("TriggerCronJobOnce failed: %v", err)
	}
	if createdJob == nil {
		t.Fatal("expected Job POST to API server")
	}
	if len(job.Name) > 63 || !strings.Contains(job.Name, "-manual-") {
		t.Fatalf("invalid manual job name %q (len=%d)", job.Name, len(job.Name))
	}
	if job.Annotations["cronjob.kubernetes.io/instantiate"] != "manual" {
		t.Errorf("missing instantiate=manual annotation: %+v", job.Annotations)
	}
	if job.Annotations["unideploy.io/triggered-by"] != "alice" {
		t.Errorf("missing triggered-by=alice annotation: %+v", job.Annotations)
	}
	if job.Annotations["existing"] != "yes" || job.Labels["app"] != "reconcile" {
		t.Errorf("template metadata not preserved: labels=%+v annotations=%+v", job.Labels, job.Annotations)
	}
	if len(job.OwnerReferences) != 1 || job.OwnerReferences[0].Kind != "CronJob" || job.OwnerReferences[0].UID != types.UID("cj-uid-123") {
		t.Errorf("OwnerReference mismatch: %+v", job.OwnerReferences)
	}
}

func TestApplyAndDeleteCanaryDeployment(t *testing.T) {
	var mu sync.Mutex
	var stored *appsv1.Deployment
	createCount, updateCount, deleteCount := 0, 0, 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/order-canary":
			if stored == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
				return
			}
			_ = json.NewEncoder(w).Encode(stored)
		case r.Method == http.MethodPost && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments":
			var d appsv1.Deployment
			_ = json.NewDecoder(r.Body).Decode(&d)
			d.ResourceVersion = "10"
			stored = &d
			createCount++
			_ = json.NewEncoder(w).Encode(stored)
		case r.Method == http.MethodPut && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/order-canary":
			var d appsv1.Deployment
			_ = json.NewDecoder(r.Body).Decode(&d)
			if d.ResourceVersion != "10" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			d.ResourceVersion = "11"
			stored = &d
			updateCount++
			_ = json.NewEncoder(w).Encode(stored)
		case r.Method == http.MethodDelete && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/order-canary":
			deleteCount++
			if stored == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
				return
			}
			stored = nil
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Success"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kc := kubeconfigForTestServer(srv.URL)
	ctx := context.Background()

	canary := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "order-canary", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "repo/order:v2"}}},
			},
		},
	}

	// First Apply -> Create with default 1 replica
	created, err := ApplyCanaryDeployment(ctx, kc, canary)
	if err != nil {
		t.Fatalf("create canary failed: %v", err)
	}
	if created.Spec.Replicas == nil || *created.Spec.Replicas != 1 || createCount != 1 {
		t.Fatalf("expected 1 replica created once, got replicas=%v createCount=%d", created.Spec.Replicas, createCount)
	}

	// Second Apply -> Update reusing existing ResourceVersion
	canary.Spec.Template.Spec.Containers[0].Image = "repo/order:v3"
	updated, err := ApplyCanaryDeployment(ctx, kc, canary)
	if err != nil {
		t.Fatalf("update canary failed: %v", err)
	}
	if updated.ResourceVersion != "11" || updateCount != 1 {
		t.Fatalf("expected update RV=11 count=1, got RV=%s count=%d", updated.ResourceVersion, updateCount)
	}

	// Delete existing -> succeeds; Delete again (NotFound) -> idempotent nil
	if err := DeleteCanaryDeployment(ctx, kc, "prod", "order-canary"); err != nil {
		t.Fatalf("delete canary failed: %v", err)
	}
	if err := DeleteCanaryDeployment(ctx, kc, "prod", "order-canary"); err != nil {
		t.Fatalf("idempotent delete canary should ignore NotFound, got: %v", err)
	}
	if deleteCount != 2 {
		t.Fatalf("expected 2 delete calls, got %d", deleteCount)
	}
}

func TestCollectWorkloadPodHealthAndSelectorFallback(t *testing.T) {
	var seenSelector string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/prod/deployments/order-svc":
			_ = json.NewEncoder(w).Encode(appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "order-svc", Namespace: "prod"},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "order-svc"}},
				},
			})
		case "/apis/apps/v1/namespaces/prod/statefulsets/missing-sts":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
		case "/api/v1/namespaces/prod/pods":
			seenSelector = r.URL.Query().Get("labelSelector")
			_ = json.NewEncoder(w).Encode(corev1.PodList{
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "order-svc-abc", Namespace: "prod"},
						Status: corev1.PodStatus{
							ContainerStatuses: []corev1.ContainerStatus{
								{
									Name:         "app",
									RestartCount: 4,
									State: corev1.ContainerState{
										Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 40s restarting failed container"},
									},
									LastTerminationState: corev1.ContainerState{
										Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137},
									},
								},
								{
									Name: "sidecar",
									State: corev1.ContainerState{
										Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "manifest unknown"},
									},
								},
							},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	kc := kubeconfigForTestServer(srv.URL)
	ctx := context.Background()

	snaps, err := CollectWorkloadPodHealth(ctx, kc, "prod", "Deployment", "order-svc")
	if err != nil {
		t.Fatalf("CollectWorkloadPodHealth failed: %v", err)
	}
	if seenSelector != "app.kubernetes.io/name=order-svc" {
		t.Fatalf("expected Deployment selector, got %q", seenSelector)
	}
	if len(snaps) != 2 {
		t.Fatalf("len(snaps) = %d, want 2", len(snaps))
	}
	if !snaps[0].OOMKilled || !snaps[0].CrashLoop || snaps[0].Restarts != 4 || snaps[0].WaitingReason != "CrashLoopBackOff" {
		t.Fatalf("unexpected app snapshot: %+v", snaps[0])
	}
	if snaps[1].OOMKilled || snaps[1].CrashLoop || snaps[1].WaitingReason != "ImagePullBackOff" || snaps[1].LastMessage != "manifest unknown" {
		t.Fatalf("unexpected sidecar snapshot: %+v", snaps[1])
	}

	// Fallback to app=<name> when workload not found
	_, err = CollectWorkloadPodHealth(ctx, kc, "prod", "StatefulSet", "missing-sts")
	if err != nil {
		t.Fatalf("fallback CollectWorkloadPodHealth failed: %v", err)
	}
	if seenSelector != "app=missing-sts" {
		t.Fatalf("expected app=missing-sts fallback selector, got %q", seenSelector)
	}
}

func TestDiagnoseDeploymentFailureCategories(t *testing.T) {
	now := metav1.NewTime(time.Now())

	cases := []struct {
		name           string
		pods           []corev1.Pod
		events         []corev1.Event
		prevLog        string
		currLog        string
		wantCategory   string
		wantEvidenceIn string
	}{
		{
			name: "oom",
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: "prod"},
				Status: corev1.PodStatus{
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:         "api",
						RestartCount: 3,
						State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
						LastTerminationState: corev1.ContainerState{
							Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137},
						},
					}},
				},
			}},
			prevLog:        "fatal error: runtime: out of memory",
			wantCategory:   "oom",
			wantEvidenceIn: "out of memory",
		},
		{
			name: "image_pull",
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "api-2", Namespace: "prod"},
				Status: corev1.PodStatus{
					ContainerStatuses: []corev1.ContainerStatus{{
						Name: "api",
						State: corev1.ContainerState{
							Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off pulling image harbor/app:bad"},
						},
					}},
				},
			}},
			wantCategory:   "image_pull",
			wantEvidenceIn: "harbor/app:bad",
		},
		{
			name: "scheduling",
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "api-3", Namespace: "prod"},
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					Conditions: []corev1.PodCondition{{
						Type:    corev1.PodScheduled,
						Status:  corev1.ConditionFalse,
						Reason:  "Unschedulable",
						Message: "0/3 nodes are available: 3 Insufficient memory.",
					}},
				},
			}},
			wantCategory:   "scheduling",
			wantEvidenceIn: "Insufficient memory",
		},
		{
			name: "probe",
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "api-4", Namespace: "prod"},
				Status: corev1.PodStatus{
					Phase: corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:  "api",
						Ready: false,
						State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					}},
				},
			}},
			events: []corev1.Event{{
				Type:           corev1.EventTypeWarning,
				Reason:         "Unhealthy",
				Message:        "Readiness probe failed: HTTP probe failed with statuscode: 503",
				LastTimestamp:  now,
				InvolvedObject: corev1.ObjectReference{Name: "api-4"},
			}},
			currLog:        "db pool not ready",
			wantCategory:   "probe",
			wantEvidenceIn: "503",
		},
		{
			name: "crash_with_previous_log",
			pods: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "api-5", Namespace: "prod"},
				Status: corev1.PodStatus{
					ContainerStatuses: []corev1.ContainerStatus{{
						Name:         "api",
						RestartCount: 2,
						State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
						LastTerminationState: corev1.ContainerState{
							Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1},
						},
					}},
				},
			}},
			prevLog:        "panic: missing DATABASE_URL env",
			wantCategory:   "crash",
			wantEvidenceIn: "DATABASE_URL",
		},
		{
			name: "timeout",
			pods: []corev1.Pod{},
			events: []corev1.Event{{
				Type:           corev1.EventTypeWarning,
				Reason:         "ProgressDeadlineExceeded",
				Message:        "ReplicaSet api-abc has timed out progressing.",
				LastTimestamp:  now,
				InvolvedObject: corev1.ObjectReference{Name: "api"},
			}},
			wantCategory:   "timeout",
			wantEvidenceIn: "timed out",
		},
		{
			name:         "unknown",
			pods:         []corev1.Pod{},
			wantCategory: "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/api":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
				case r.URL.Path == "/api/v1/namespaces/prod/pods":
					_ = json.NewEncoder(w).Encode(corev1.PodList{Items: tc.pods})
				case r.URL.Path == "/api/v1/namespaces/prod/events":
					_ = json.NewEncoder(w).Encode(corev1.EventList{Items: tc.events})
				case strings.HasSuffix(r.URL.Path, "/log"):
					w.Header().Set("Content-Type", "text/plain")
					if r.URL.Query().Get("previous") == "true" {
						if tc.prevLog == "" {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						_, _ = w.Write([]byte(tc.prevLog))
						return
					}
					_, _ = w.Write([]byte(tc.currLog))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			diag, err := DiagnoseDeploymentFailure(context.Background(), kubeconfigForTestServer(srv.URL), "prod", "Deployment", "api", "api")
			if err != nil {
				t.Fatalf("DiagnoseDeploymentFailure failed: %v", err)
			}
			if diag.Category != tc.wantCategory {
				t.Fatalf("Category = %q, want %q (summary=%q evidence=%q)", diag.Category, tc.wantCategory, diag.Summary, diag.Evidence)
			}
			if diag.Summary == "" || diag.Suggestion == "" || diag.DiagnosedAt.IsZero() {
				t.Fatalf("incomplete diagnosis: %+v", diag)
			}
			if tc.wantEvidenceIn != "" && !strings.Contains(diag.Evidence, tc.wantEvidenceIn) {
				t.Fatalf("Evidence %q missing %q", diag.Evidence, tc.wantEvidenceIn)
			}
		})
	}
}
