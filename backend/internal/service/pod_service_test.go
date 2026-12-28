package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"gorm.io/gorm"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func seedPodApp(t *testing.T, db *gorm.DB, name string, binding *model.TakeoverBinding) *model.Application {
	app := &model.Application{Name: name, GitRepo: "https://git.example.com/t/p.git"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	if binding != nil {
		if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: binding}).Error; err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func seedPodEnv(t *testing.T, db *gorm.DB, id string) *model.Environment {
	env := &model.Environment{ID: id, Name: "ut-pod-env", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: "https://argo.example.com", ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })
	return env
}

func newPodServiceWithBindings(db *gorm.DB) *PodService {
	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := &ApplicationService{apps: appsRepo, envs: envsRepo, gitopsBindings: bindingsRepo}
	svc := NewPodService(appsRepo, envsRepo, false)
	svc.SetApplicationService(appSvc)
	return svc
}

func TestAppScopedEnvAcceptsTakeoverNamespace(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	env := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e011")
	app := seedPodApp(t, db, "ut-pod-app", nil)
	row := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         "takeover-ns",
		ArgoCDApplication: "ut-pod-app-ut-pod-env",
		Origin:            model.GitOpsOriginImported,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(row) })
	svc := newPodServiceWithBindings(db)

	// 绑定应用:binding.namespace 可过
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "takeover-ns", env.Name); err != nil {
		t.Fatalf("绑定应用应允许 binding.namespace: %v", err)
	}
	// 应用名不再放行
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "ut-pod-app", env.Name); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("绑定应用传应用名 namespace 应 403,实际: %v", err)
	}
}

func TestAppScopedEnvPlainAppUnchanged(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	env := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e012")
	app := seedPodApp(t, db, "ut-pod-plain", nil)
	svc := NewPodService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db), false)

	if _, err := svc.appScopedEnv(context.Background(), app.ID, "ut-pod-plain", env.Name); err != nil {
		t.Fatalf("普通应用应用名 namespace 应放行: %v", err)
	}
	if _, err := svc.appScopedEnv(context.Background(), app.ID, "other-ns", env.Name); err == nil {
		t.Fatal("普通应用其他 namespace 应拒绝")
	}
}

// fakePodCluster 单应用双环境场景的假 K8s API：Deployment/RS/Pod 三段齐备，
// 返回一个名为 pod-<tag> 的 Running Pod，用于断言查询落到哪个集群
type fakePodCluster struct{ tag string }

func (f *fakePodCluster) handler() http.Handler {
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	dep := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Name: "unideploy", Namespace: "ut-ns", UID: types.UID("dep-" + f.tag),
		}, Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "unideploy"}}}})
	}
	rs := func(w http.ResponseWriter, _ *http.Request) {
		list := &appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{{ObjectMeta: metav1.ObjectMeta{
			Name: "rs-" + f.tag, Namespace: "ut-ns", UID: types.UID("rs-" + f.tag), Labels: map[string]string{"app": "unideploy"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "unideploy", UID: types.UID("dep-" + f.tag), Controller: boolPtr(true)}},
		}}}}
		writeJSON(w, list)
	}
	pods := func(w http.ResponseWriter, _ *http.Request) {
		list := &corev1.PodList{Items: []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{
			Name: "pod-" + f.tag, Namespace: "ut-ns", Labels: map[string]string{"app": "unideploy"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "rs-" + f.tag, UID: types.UID("rs-" + f.tag), Controller: boolPtr(true)}},
		}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}}}
		writeJSON(w, list)
	}
	mux.HandleFunc("/apis/apps/v1/namespaces/ut-ns/deployments/", dep)
	mux.HandleFunc("/apis/apps/v1/namespaces/ut-ns/replicasets", rs)
	mux.HandleFunc("/api/v1/namespaces/ut-ns/pods", pods)
	return mux
}

func kubeconfigFor(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	return fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: %s
    insecure-skip-tls-verify: true
users:
- name: u
  user:
    token: ut-token
contexts:
- name: ctx
  context:
    cluster: c
    user: u
current-context: ctx
`, ts.URL)
}

// GitOps 应用绑定环境后 Pod 视图只查绑定环境；未绑定应用保持全环境遍历
func TestListForApplicationGitOpsBoundEnvScoped(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	tsA := httptest.NewTLSServer((&fakePodCluster{tag: "bound"}).handler())
	t.Cleanup(tsA.Close)
	tsB := httptest.NewTLSServer((&fakePodCluster{tag: "other"}).handler())
	t.Cleanup(tsB.Close)

	envA := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e021")
	envA.Name = "ut-env-a"
	envA.K8sKubeconfig = kubeconfigFor(t, tsA)
	if err := db.Model(envA).Select("name", "k8s_kubeconfig").Updates(envA).Error; err != nil {
		t.Fatal(err)
	}
	envB := seedPodEnv(t, db, "00000000-0000-0000-0000-00000000e022")
	envB.Name = "ut-env-b"
	envB.K8sKubeconfig = kubeconfigFor(t, tsB)
	if err := db.Model(envB).Select("name", "k8s_kubeconfig").Updates(envB).Error; err != nil {
		t.Fatal(err)
	}

	svc := newPodServiceWithBindings(db)

	app := seedPodApp(t, db, "unideploy", nil)
	rowA := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: envA.ID,
		Namespace:     "ut-ns",
		RepoURL:       "https://git.example.com/t/p.git",
	}
	if err := db.Create(rowA).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rowA) })

	pods, err := svc.ListForApplication(context.Background(), app.ID, "all", "")
	if err != nil {
		t.Fatalf("绑定环境查询失败: %v", err)
	}
	if len(pods) != 1 || pods[0].Name != "pod-bound" || pods[0].Environment != "ut-env-a" {
		t.Fatalf("绑定环境应只返回 bound 集群 Pod,实际: %+v", pods)
	}
	// 显式传其它环境名 → 空结果而非越权查询
	pods, err = svc.ListForApplication(context.Background(), app.ID, "ut-env-b", "")
	if err != nil {
		t.Fatalf("过滤查询失败: %v", err)
	}
	if len(pods) != 0 {
		t.Fatalf("传非绑定环境名应返回空,实际: %+v", pods)
	}

	// 未绑定任何环境且应用名即 namespace（ut-ns）时保持全启用环境遍历
	legacy := seedPodApp(t, db, "ut-ns", nil)
	pods, err = svc.ListForApplication(context.Background(), legacy.ID, "all", "")
	if err != nil {
		t.Fatalf("未绑定应用查询失败: %v", err)
	}
	if len(pods) < 2 {
		t.Fatalf("未绑定应用应保持全环境遍历(>=2 个 Pod),实际: %+v", pods)
	}
}

// GitOps 应用按部署位置聚合：历史部署过的环境全部可见（不只当前绑定环境），
// 指定环境名过滤、软删环境跳过且不阻断其余位置
func TestListForApplicationGitOpsAggregatesDeploymentLocations(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	tsA := httptest.NewTLSServer((&fakePodCluster{tag: "bound"}).handler())
	t.Cleanup(tsA.Close)
	tsB := httptest.NewTLSServer((&fakePodCluster{tag: "hist"}).handler())
	t.Cleanup(tsB.Close)

	mkEnv := func(id, name string, ts *httptest.Server) *model.Environment {
		env := seedPodEnv(t, db, id)
		env.Name = name
		env.K8sKubeconfig = kubeconfigFor(t, ts)
		if err := db.Model(env).Select("name", "k8s_kubeconfig").Updates(env).Error; err != nil {
			t.Fatal(err)
		}
		return env
	}
	envA := mkEnv("00000000-0000-0000-0000-00000000e031", "ut-loc-a", tsA)
	envB := mkEnv("00000000-0000-0000-0000-00000000e032", "ut-loc-b", tsB)
	envGone := mkEnv("00000000-0000-0000-0000-00000000e033", "ut-loc-gone", tsB)

	svc := newPodServiceWithBindings(db)
	app := seedPodApp(t, db, "unideploy", nil)
	rowA := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: envA.ID,
		Namespace:     "ut-ns",
		RepoURL:       "https://git.example.com/t/p.git",
	}
	if err := db.Create(rowA).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rowA) })
	mkRec := func(envID, tag string) {
		rec := &model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: envID, Namespace: "ut-ns", ImageTag: tag, Status: model.DeploymentStatusSuccess, Operator: "ut"}
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(rec) })
	}
	// 历史位置：绑定环境 A 两条（同位置去重）+ 旧环境 B 一条 + 已删环境一条
	mkRec(envA.ID, "1.0")
	mkRec(envA.ID, "1.1")
	mkRec(envB.ID, "0.9")
	mkRec(envGone.ID, "0.1")
	if err := db.Delete(envGone).Error; err != nil {
		t.Fatal(err)
	}

	pods, err := svc.ListForApplication(context.Background(), app.ID, "all", "")
	if err != nil {
		t.Fatalf("多位置聚合查询失败: %v", err)
	}
	if len(pods) != 2 {
		t.Fatalf("应聚合 A/B 两个位置各 1 个 Pod（软删环境跳过、同位置去重）,实际: %+v", pods)
	}
	byEnv := map[string]string{}
	for _, p := range pods {
		byEnv[p.Environment] = p.Name
	}
	if byEnv["ut-loc-a"] != "pod-bound" || byEnv["ut-loc-b"] != "pod-hist" {
		t.Fatalf("各位置应命中各自集群,实际: %+v", pods)
	}

	// 指定旧环境名 → 只返回该位置
	pods, err = svc.ListForApplication(context.Background(), app.ID, "ut-loc-b", "")
	if err != nil {
		t.Fatalf("指定环境查询失败: %v", err)
	}
	if len(pods) != 1 || pods[0].Name != "pod-hist" {
		t.Fatalf("指定旧环境应只返回 hist Pod,实际: %+v", pods)
	}
	// 指定无部署位置的环境名 → 空结果
	pods, err = svc.ListForApplication(context.Background(), app.ID, "ut-loc-gone", "")
	if err != nil {
		t.Fatalf("软删环境过滤查询不应报错: %v", err)
	}
	if len(pods) != 0 {
		t.Fatalf("软删环境位置应跳过,实际: %+v", pods)
	}
}

// 跨环境接管应用：接管环境 + 毕业绑定环境按部署位置聚合 Pod（与 GitOps 应用同源）。
// 回归点：旧单环境路径只返回接管环境 Pod，毕业环境页签的 Pods/对比卡拿不到集群
// 实际（实际镜像显示 '-'）
func TestListForApplicationTakeoverAggregatesBindingLocations(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	tsTake := httptest.NewTLSServer((&fakePodCluster{tag: "take"}).handler())
	t.Cleanup(tsTake.Close)
	tsBound := httptest.NewTLSServer((&fakePodCluster{tag: "bound"}).handler())
	t.Cleanup(tsBound.Close)

	mkEnv := func(id, name string, ts *httptest.Server) *model.Environment {
		env := seedPodEnv(t, db, id)
		env.Name = name
		env.K8sKubeconfig = kubeconfigFor(t, ts)
		if err := db.Model(env).Select("name", "k8s_kubeconfig").Updates(env).Error; err != nil {
			t.Fatal(err)
		}
		return env
	}
	envTake := mkEnv("00000000-0000-0000-0000-00000000e041", "ut-take-env", tsTake)
	envBound := mkEnv("00000000-0000-0000-0000-00000000e042", "ut-bound-env", tsBound)

	svc := newPodServiceWithBindings(db)
	app := seedPodApp(t, db, "unideploy", nil)
	rowTake := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     envTake.ID,
		Namespace:         "ut-ns",
		ArgoCDApplication: "unideploy-take",
		RepoURL:           "https://git.example.com/t/p.git",
		Origin:            model.GitOpsOriginImported,
	}
	if err := db.Create(rowTake).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rowTake) })
	row := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: envBound.ID,
		Namespace:     "ut-ns",
		RepoURL:       "https://git.example.com/t/p.git",
		Origin:        model.GitOpsOriginCreated,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(row) })

	pods, err := svc.ListForApplication(context.Background(), app.ID, "all", "")
	if err != nil {
		t.Fatalf("跨环境接管聚合查询失败: %v", err)
	}
	if len(pods) != 2 {
		t.Fatalf("应聚合接管环境与毕业绑定环境各 1 个 Pod，实际: %+v", pods)
	}
	byEnv := map[string]string{}
	for _, p := range pods {
		byEnv[p.Environment] = p.Name
	}
	if byEnv["ut-take-env"] != "pod-take" || byEnv["ut-bound-env"] != "pod-bound" {
		t.Fatalf("各环境应命中各自集群 Pod，实际: %+v", pods)
	}

	// 指定毕业环境 → 只返回该环境 Pod（旧路径在此返回空）
	pods, err = svc.ListForApplication(context.Background(), app.ID, "ut-bound-env", "")
	if err != nil {
		t.Fatalf("指定毕业环境查询失败: %v", err)
	}
	if len(pods) != 1 || pods[0].Name != "pod-bound" {
		t.Fatalf("指定毕业环境应只返回该环境 Pod，实际: %+v", pods)
	}
}

// TestPodServiceInitContainersAndSafeDeletePod 验证异名 WorkloadName 绑定下：
// 1) Pod 列表透传 init_containers；
// 2) DeletePod 严格核验 Deployment Selector + ReplicaSet OwnerReference，同 Namespace 他应用 Pod 返回 403 且零 DELETE 调用；
// 3) 归属本应用 EffectiveWorkloadName 的 Pod 允许安全删除重建。
func TestPodServiceInitContainersAndSafeDeletePod(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	ctx := context.Background()
	ctrl := true
	const (
		ns           = "shared-ns"
		workloadName = "custom-orders"
		ownRSName    = "custom-orders-7f8b"
		ownPodName   = "custom-orders-7f8b-abc"
		otherRSName  = "billing-9c1d"
		otherPodName = "billing-9c1d-xyz"
	)

	ownDep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: workloadName, Namespace: ns, UID: "dep-orders-uid"},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": workloadName}}},
	}
	ownRS := appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: ownRSName, Namespace: ns, UID: "rs-orders-uid",
			Labels:          map[string]string{"app": workloadName},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: workloadName, UID: "dep-orders-uid", Controller: &ctrl}},
		},
	}
	otherRS := appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: otherRSName, Namespace: ns, UID: "rs-billing-uid",
			Labels:          map[string]string{"app": "billing"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "billing", UID: "dep-billing-uid", Controller: &ctrl}},
		},
	}
	ownPod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: ownPodName, Namespace: ns,
			Labels:          map[string]string{"app": workloadName},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: ownRSName, UID: "rs-orders-uid", Controller: &ctrl}},
		},
		Spec: corev1.PodSpec{
			NodeName:       "node-a",
			InitContainers: []corev1.Container{{Name: "init-migrate", Image: "busybox:1.36"}},
			Containers:     []corev1.Container{{Name: "orders", Image: "harbor.local/team/orders:v2"}},
		},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "init-migrate", Image: "busybox:1.36", Ready: true}},
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "orders", Image: "harbor.local/team/orders:v2", Ready: true}},
		},
	}
	otherPod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: otherPodName, Namespace: ns,
			Labels:          map[string]string{"app": "billing"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: otherRSName, UID: "rs-billing-uid", Controller: &ctrl}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "billing", Image: "harbor.local/team/billing:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	deletedPods := make([]string, 0)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/deployments/"+workloadName:
			_ = json.NewEncoder(w).Encode(ownDep)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/replicasets":
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{ownRS, otherRS}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/replicasets/"+ownRSName:
			_ = json.NewEncoder(w).Encode(ownRS)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/replicasets/"+otherRSName:
			_ = json.NewEncoder(w).Encode(otherRS)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods":
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: []corev1.Pod{ownPod, otherPod}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+ownPodName:
			_ = json.NewEncoder(w).Encode(ownPod)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+otherPodName:
			_ = json.NewEncoder(w).Encode(otherPod)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+ownPodName:
			deletedPods = append(deletedPods, ownPodName)
			_ = json.NewEncoder(w).Encode(ownPod)
		case r.Method == http.MethodDelete:
			t.Errorf("unexpected DELETE on K8s API: %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)

	env := seedPodEnv(t, db, model.NewUUID())
	env.Name = "ut-pod-del-" + model.NewUUID()[:6]
	env.IsActive = true
	env.K8sKubeconfig = kubeconfigFor(t, ts)
	if err := db.Save(env).Error; err != nil {
		t.Fatal(err)
	}

	app := seedPodApp(t, db, "orders-"+model.NewUUID()[:6], nil)
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       ns,
		RepoURL:         "https://git.example.com/ops/gitops.git",
		Revision:        "main",
		KustomizePath:   "envs/" + env.Name + "/" + app.Name,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    workloadName,
		TargetContainer: "orders",
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(binding) })

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := &ApplicationService{apps: appsRepo, envs: envsRepo, gitopsBindings: bindingsRepo}

	svc := NewPodService(appsRepo, envsRepo, false)
	svc.SetApplicationService(appSvc)

	// 1. Pod 列表按异名 EffectiveWorkloadName 查询并透传 init_containers
	pods, err := svc.ListForApplication(ctx, app.ID, env.Name, "")
	if err != nil {
		t.Fatalf("ListForApplication failed: %v", err)
	}
	if len(pods) != 1 || pods[0].Name != ownPodName {
		t.Fatalf("expected only %s, got %+v", ownPodName, pods)
	}
	if len(pods[0].InitContainers) != 1 || pods[0].InitContainers[0].Name != "init-migrate" {
		t.Fatalf("expected init_containers passed through, got %+v", pods[0].InitContainers)
	}

	// 2. 尝试删除同 Namespace 其他 Deployment 的 Pod：必须 403 拒绝且零 DELETE 请求
	err = svc.DeletePod(ctx, app.ID, env.Name, ns, otherPodName)
	if errx.Code(err) != 40301 || len(deletedPods) != 0 {
		t.Fatalf("expected 40301 Forbidden without K8s DELETE for foreign pod, got err=%v deleted=%v", err, deletedPods)
	}

	// 3. 删除本应用 EffectiveWorkloadName 归属的 Pod：校验通过并调用 K8s Delete
	if err := svc.DeletePod(ctx, app.ID, env.Name, ns, ownPodName); err != nil {
		t.Fatalf("DeletePod for owned pod failed: %v", err)
	}
	if len(deletedPods) != 1 || deletedPods[0] != ownPodName {
		t.Fatalf("expected K8s DELETE on %s, got %v", ownPodName, deletedPods)
	}
}
