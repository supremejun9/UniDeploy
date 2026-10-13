package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestApplicationRuntimeConfigs(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	seq := time.Now().UnixNano()
	deployedName, missingName := fmt.Sprintf("rt-live-%d", seq), fmt.Sprintf("rt-gone-%d", seq)
	replicas := int32(3)
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deployedName, Namespace: "rt-ns"},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
			}}}},
		}},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 2, AvailableReplicas: 2},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/apis/apps/v1/namespaces/rt-ns/deployments/"+deployedName {
			_ = json.NewEncoder(w).Encode(dep)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n", server.URL)
	env := model.Environment{Name: fmt.Sprintf("rt-env-%d", seq), K8sKubeconfig: kubeconfig, IsActive: true}
	if err := tx.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	// 接管应用:binding 即部署位置;缺失应用:404 → NotFound;普通应用无部署记录 → 空数组
	live := model.Application{Name: deployedName, CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "rt-ns"}}
	gone := model.Application{Name: missingName, CreatedBy: "admin", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: env.ID, Namespace: "rt-ns"}}
	plain := model.Application{Name: fmt.Sprintf("rt-plain-%d", seq), GitRepo: "https://git.example.com/x.git", CreatedBy: "admin"}
	for _, app := range []*model.Application{&live, &gone, &plain} {
		if err := tx.Create(app).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ApplicationService{apps: repository.NewApplicationRepository(tx), envs: repository.NewEnvironmentRepository(tx)}
	ctx := context.Background()

	items, err := svc.RuntimeConfigs(ctx, live.ID)
	if err != nil || len(items) != 1 {
		t.Fatalf("live runtime: %+v %v", items, err)
	}
	if items[0].DesiredReplicas != 3 || items[0].ReadyReplicas != 2 || items[0].NotFound || items[0].Error != "" ||
		len(items[0].Containers) != 1 || items[0].Containers[0].CPULimit != "250m" {
		t.Fatalf("wrong runtime summary: %+v", items[0])
	}

	items, err = svc.RuntimeConfigs(ctx, gone.ID)
	if err != nil || len(items) != 1 || !items[0].NotFound || items[0].Error != "" {
		t.Fatalf("missing deployment not marked: %+v %v", items, err)
	}

	items, err = svc.RuntimeConfigs(ctx, plain.ID)
	if err != nil || len(items) != 0 {
		t.Fatalf("undeployed app should have no locations: %+v %v", items, err)
	}

	// binding 指向软删环境 → 该位置返回 Error,不阻断也不误报 NotFound
	if err := tx.Delete(&model.Environment{}, "id = ?", env.ID).Error; err != nil {
		t.Fatal(err)
	}
	items, err = svc.RuntimeConfigs(ctx, live.ID)
	if err != nil || len(items) != 1 || items[0].Error != "环境不存在或已删除" || items[0].NotFound {
		t.Fatalf("soft-deleted env not reported: %+v %v", items, err)
	}
}
