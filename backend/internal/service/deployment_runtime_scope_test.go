package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/k8s"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// 部署单运行时接口（resources/events/pod-logs）只放行本应用 Deployment 归属的
// 对象：共享命名空间里其他应用的 Deployment/Pod/事件/日志一律不可见
func TestDeploymentRuntimeScopedToApplication(t *testing.T) {
	db := testServiceDB(t)
	seq := time.Now().UnixNano()
	appName := fmt.Sprintf("scope-app-%d", seq)
	otherName := fmt.Sprintf("scope-other-%d", seq)
	const ns = "shared-ns"
	controlled := true
	owner := func(kind, name, uid string) metav1.OwnerReference {
		return metav1.OwnerReference{Kind: kind, Name: name, UID: types.UID(uid), Controller: &controlled}
	}
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: appName, Namespace: ns, UID: "uid-app"},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": appName}}},
	}
	otherDep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: otherName, Namespace: ns, UID: "uid-other"},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": otherName}}},
	}
	rs := appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: appName + "-rs", Namespace: ns, UID: "rs-app",
		OwnerReferences: []metav1.OwnerReference{owner("Deployment", appName, "uid-app")}}}
	otherRS := appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: otherName + "-rs", Namespace: ns, UID: "rs-other",
		OwnerReferences: []metav1.OwnerReference{owner("Deployment", otherName, "uid-other")}}}
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: appName + "-pod", Namespace: ns,
		Labels: map[string]string{"app": appName}, OwnerReferences: []metav1.OwnerReference{owner("ReplicaSet", rs.Name, "rs-app")}}}
	otherPod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: otherName + "-pod", Namespace: ns,
		Labels: map[string]string{"app": otherName}, OwnerReferences: []metav1.OwnerReference{owner("ReplicaSet", otherRS.Name, "rs-other")}}}
	event := func(kind, name string) corev1.Event {
		return corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: kind + "-" + name, Namespace: ns},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Name: name}, Type: "Normal", Reason: "Test", LastTimestamp: metav1.Now()}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/" + ns + "/deployments":
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{Items: []appsv1.Deployment{dep, otherDep}})
		case "/apis/apps/v1/namespaces/" + ns + "/deployments/" + appName:
			_ = json.NewEncoder(w).Encode(dep)
		case "/apis/apps/v1/namespaces/" + ns + "/replicasets":
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{rs, otherRS}})
		case "/api/v1/namespaces/" + ns + "/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: []corev1.Pod{pod, otherPod}})
		case "/api/v1/namespaces/" + ns + "/events":
			_ = json.NewEncoder(w).Encode(corev1.EventList{Items: []corev1.Event{
				event("Pod", pod.Name), event("Pod", otherPod.Name),
				event("Deployment", appName), event("Deployment", otherName),
			}})
		case "/api/v1/namespaces/" + ns + "/pods/" + pod.Name + "/log":
			_, _ = w.Write([]byte("app-log"))
		case "/api/v1/namespaces/" + ns + "/pods/" + otherPod.Name + "/log":
			t.Error("跨应用 Pod 日志不得被读取")
			_, _ = w.Write([]byte("other-log"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n", server.URL)
	env := model.Environment{Name: fmt.Sprintf("scope-env-%d", seq), K8sKubeconfig: kubeconfig, IsActive: true}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	app := model.Application{Name: appName, CreatedBy: "admin"}
	if err := db.Create(&app).Error; err != nil {
		t.Fatal(err)
	}
	record := model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: env.ID, Status: model.DeploymentStatusSuccess, Namespace: ns, ImageTag: "v1"}
	if err := db.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	ctx := context.Background()

	treeAny, err := svc.LoadWorkloadTree(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	tree := treeAny.([]k8s.WorkloadDeployment)
	if len(tree) != 1 || tree[0].Name != appName || len(tree[0].Pods) != 1 || tree[0].Pods[0].Name != pod.Name {
		t.Fatalf("资源树应只含本应用 Deployment 与其 Pod: %+v", tree)
	}

	devUser := middleware.CurrentUser{ID: model.NewUUID(), Username: "dev", Role: model.RoleDeveloper}
	eventsAny, err := svc.LoadPodEvents(ctx, record.ID, "", devUser)
	if err != nil {
		t.Fatal(err)
	}
	events := eventsAny.([]k8s.PodEvent)
	if len(events) != 2 {
		t.Fatalf("事件应只保留本应用 Pod 与 Deployment 自身事件: %+v", events)
	}
	for _, e := range events {
		if e.ObjectName != pod.Name && e.ObjectName != appName {
			t.Fatalf("泄漏其他应用事件: %+v", e)
		}
	}
	if _, err := svc.LoadPodEvents(ctx, record.ID, otherPod.Name, devUser); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("其他应用 Pod 的事件过滤应 404: %v", err)
	}

	log, err := svc.LoadPodLog(ctx, record.ID, pod.Name, "", 100, false, devUser)
	if err != nil || log != "app-log" {
		t.Fatalf("本应用 Pod 日志应可读: %q %v", log, err)
	}
	if _, err := svc.LoadPodLog(ctx, record.ID, otherPod.Name, "", 100, false, devUser); err == nil || errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("其他应用 Pod 日志应 404: %v", err)
	}
}
