package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testKubeconfig(serverURL string) []byte {
	return []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + serverURL + "\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n")
}

func TestCheckDeploymentExists(t *testing.T) {
	now := metav1.NewTime(time.Now())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/kr-local/deployments/office-bpm":
			_ = json.NewEncoder(w).Encode(appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "kr-local"},
			})
		case "/apis/apps/v1/namespaces/kr-local/deployments/deleting-app":
			_ = json.NewEncoder(w).Encode(appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "deleting-app", Namespace: "kr-local", DeletionTimestamp: &now},
			})
		case "/apis/apps/v1/namespaces/kr-local/deployments/err-app":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Message: "boom", Code: 500})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
		}
	}))
	defer server.Close()
	cfg := testKubeconfig(server.URL)

	exists, err := CheckDeploymentExists(context.Background(), cfg, "kr-local", "office-bpm")
	if err != nil || !exists {
		t.Fatalf("existing deployment: got exists=%v err=%v", exists, err)
	}
	exists, err = CheckDeploymentExists(context.Background(), cfg, "kr-local", "absent-app")
	if err != nil || exists {
		t.Fatalf("absent deployment: got exists=%v err=%v", exists, err)
	}
	exists, err = CheckDeploymentExists(context.Background(), cfg, "kr-local", "deleting-app")
	if err != nil || exists {
		t.Fatalf("deleting deployment should be treated as absent: got exists=%v err=%v", exists, err)
	}
	if _, err := CheckDeploymentExists(context.Background(), cfg, "kr-local", "err-app"); err == nil {
		t.Fatal("500 response should propagate error for fail-closed handling")
	}
}

func TestFindDeploymentsByName(t *testing.T) {
	now := metav1.NewTime(time.Now())
	r2 := int32(2)
	list := appsv1.DeploymentList{
		Items: []appsv1.Deployment{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "z-biz"},
				Spec: appsv1.DeploymentSpec{
					Replicas: &r2,
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "office-bpm", Image: "harbor.example.com/dist/office-bpm:1.0"}}},
					},
				},
				Status: appsv1.DeploymentStatus{ReadyReplicas: 2},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: "office-bpm", Namespace: "a-biz",
					Labels: map[string]string{stdInstanceLabel: "office-bpm-dev"},
				},
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "office-bpm", Image: "harbor.example.com/dist/office-bpm:2.0"}}},
					},
				},
				Status: appsv1.DeploymentStatus{ReadyReplicas: 1},
			},
			// 系统命名空间应忽略
			{ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "kube-system"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "argocd"}},
			// 删除中应忽略
			{ObjectMeta: metav1.ObjectMeta{Name: "office-bpm", Namespace: "del-ns", DeletionTimestamp: &now}},
			// 异名应忽略
			{ObjectMeta: metav1.ObjectMeta{Name: "other-app", Namespace: "a-biz"}},
		},
	}
	var gotSelector string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSelector = r.URL.Query().Get("fieldSelector")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer server.Close()

	found, err := FindDeploymentsByName(context.Background(), testKubeconfig(server.URL), "office-bpm")
	if err != nil {
		t.Fatal(err)
	}
	if gotSelector != "metadata.name=office-bpm" {
		t.Fatalf("unexpected fieldSelector: %q", gotSelector)
	}
	if len(found) != 2 {
		t.Fatalf("expected 2 business deployments, got %+v", found)
	}
	if found[0].Namespace != "a-biz" || !found[0].AlreadyManaged || found[0].Replicas != 1 || found[0].ReadyReplicas != 1 {
		t.Fatalf("unexpected first deployment: %+v", found[0])
	}
	if found[1].Namespace != "z-biz" || found[1].AlreadyManaged || found[1].Replicas != 2 || found[1].Image != "harbor.example.com/dist/office-bpm:1.0" {
		t.Fatalf("unexpected second deployment: %+v", found[1])
	}
}
