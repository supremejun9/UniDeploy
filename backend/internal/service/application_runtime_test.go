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
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.ApplicationGitOpsBinding{}); err != nil {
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
	// 绑定应用:binding 即部署位置;缺失应用:404 → NotFound;普通应用无部署记录 → 空数组
	live := model.Application{Name: deployedName, CreatedBy: "admin"}
	gone := model.Application{Name: missingName, CreatedBy: "admin"}
	plain := model.Application{Name: fmt.Sprintf("rt-plain-%d", seq), GitRepo: "https://git.example.com/x.git", CreatedBy: "admin"}
	for _, app := range []*model.Application{&live, &gone, &plain} {
		if err := tx.Create(app).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, app := range []*model.Application{&live, &gone} {
		row := model.ApplicationGitOpsBinding{
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			Namespace:     "rt-ns",
			Origin:        model.GitOpsOriginImported,
		}
		if err := tx.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(tx),
		envs:           repository.NewEnvironmentRepository(tx),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(tx),
	}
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

// List with_runtime 路径：全量装配运行状态、聚合健康计数、status 过滤与内存分页
func TestApplicationListWithRuntime(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	seq := time.Now().UnixNano()
	badName, okName := fmt.Sprintf("rt-lst-bad-%d", seq), fmt.Sprintf("rt-lst-ok-%d", seq)
	// List 走 SWR 快照装配,缺失时异步补齐 goroutine 查库,须用连接池而非单连接 tx
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/apis/apps/v1/namespaces/rt-ns/deployments" {
			bad := appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: badName, Namespace: "rt-ns"},
				Spec:   appsv1.DeploymentSpec{Replicas: &[]int32{1}[0]},
				Status: appsv1.DeploymentStatus{ReadyReplicas: 0}}
			_ = json.NewEncoder(w).Encode(appsv1.DeploymentList{Items: []appsv1.Deployment{bad}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n", server.URL)
	env := model.Environment{Name: fmt.Sprintf("rt-lst-env-%d", seq), K8sKubeconfig: kubeconfig, IsActive: true}
	if err := db.Create(&env).Error; err != nil {
		t.Fatal(err)
	}
	bad := model.Application{Name: badName, CreatedBy: "admin"}
	ok := model.Application{Name: okName, CreatedBy: "admin"}
	for _, a := range []*model.Application{&bad, &ok} {
		if err := db.Create(a).Error; err != nil {
			t.Fatal(err)
		}
		row := model.ApplicationGitOpsBinding{
			ApplicationID: a.ID,
			EnvironmentID: env.ID,
			Namespace:     "rt-ns",
			Origin:        model.GitOpsOriginImported,
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id IN ?", []string{bad.ID, ok.ID}).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id IN ?", []string{bad.ID, ok.ID}).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})
	svc := &ApplicationService{
		apps:           repository.NewApplicationRepository(db),
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: repository.NewApplicationGitOpsBindingRepository(db),
	}
	ctx := context.Background()

	// 测试库为多用例共享：用名称前缀过滤隔离本用例数据（q 命中 name ILIKE）
	filter := repository.ApplicationListFilter{Query: "rt-lst-", Page: 1, PageSize: 10}
	res, err := svc.List(ctx, filter, ApplicationListOptions{WithRuntime: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCounts == nil || res.StatusCounts.Total != 2 || res.StatusCounts.Healthy != 1 || res.StatusCounts.Unhealthy != 1 {
		t.Fatalf("wrong status counts: %+v", res.StatusCounts)
	}
	byName := map[string]*model.Application{}
	for i := range res.Items {
		byName[res.Items[i].Name] = &res.Items[i]
	}
	if rs := byName[badName].RuntimeStatus; rs == nil || rs.Status != model.RuntimeUnhealthy ||
		rs.ReadyReplicas != 0 || rs.DesiredReplicas != 1 {
		t.Fatalf("bad app runtime status: %+v", rs)
	}
	if rs := byName[okName].RuntimeStatus; rs == nil || rs.Status != model.RuntimeHealthy || !rs.Locations[0].NotFound {
		t.Fatalf("ok app runtime status: %+v", rs)
	}

	// status=unhealthy 过滤：内存分页仅返回异常应用，计数仍统计全量
	res, err = svc.List(ctx, filter, ApplicationListOptions{WithRuntime: true, Status: model.RuntimeUnhealthy})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].Name != badName {
		t.Fatalf("unhealthy filter result: total=%d items=%+v", res.Total, res.Items)
	}
	if res.StatusCounts == nil || res.StatusCounts.Total != 2 || res.StatusCounts.Healthy != 1 {
		t.Fatalf("filtered result should keep full counts: %+v", res.StatusCounts)
	}

	// 非法 status 参数拒绝
	if _, err = svc.List(ctx, repository.ApplicationListFilter{}, ApplicationListOptions{WithRuntime: true, Status: "bogus"}); err == nil {
		t.Fatal("bogus status should be rejected")
	}
}
