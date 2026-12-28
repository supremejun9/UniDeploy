package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestTakeoverPodsUseBoundWorkload(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}, &model.Application{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	name := fmt.Sprintf("runtime-%d", time.Now().UnixNano())
	// 确保缺省环境不能误选最早创建的启用环境。
	unrelated := model.Environment{Name: name + "-unrelated", IsActive: true, CreatedAt: time.Now().Add(-time.Hour)}
	mustCreate(t, tx, &unrelated)
	controller := true
	owner := func(kind string, uid types.UID) []metav1.OwnerReference {
		return []metav1.OwnerReference{{Kind: kind, UID: uid, Controller: &controller}}
	}
	dep := appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kr-local", UID: "dep-own"},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name},
			MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "team", Operator: metav1.LabelSelectorOpIn, Values: []string{"office"}}}}}}
	rs := func(uid, depUID types.UID) appsv1.ReplicaSet {
		return appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{UID: uid, OwnerReferences: owner("Deployment", depUID)}}
	}
	pod := func(name string, rsUID types.UID, phase corev1.PodPhase) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kr-local", Labels: map[string]string{"app": dep.Name, "team": "office"}, OwnerReferences: owner("ReplicaSet", rsUID)},
			Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "main", Image: "example:v1"}}}, Status: corev1.PodStatus{Phase: phase}}
	}
	pods := []corev1.Pod{pod("own-running", "rs-own", corev1.PodRunning), pod("own-pending", "rs-old", corev1.PodPending), pod("foreign", "rs-foreign", corev1.PodRunning), pod("orphan", "no-rs", corev1.PodRunning)}
	wrongLabels := pod("wrong-labels", "rs-own", corev1.PodRunning)
	wrongLabels.Labels["team"] = "other"
	pods = append(pods, wrongLabels)
	fail := false
	logCalls, k8sCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k8sCalls++
		if r.Method != http.MethodGet {
			t.Errorf("unexpected cluster mutation: %s", r.Method)
		}
		if fail {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apps/v1/namespaces/kr-local/deployments/" + name:
			_ = json.NewEncoder(w).Encode(dep)
		case "/apis/apps/v1/namespaces/kr-local/replicasets":
			if !strings.Contains(r.URL.Query().Get("labelSelector"), "team in (office)") {
				t.Error("Deployment selector expressions were not used")
			}
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{rs("rs-own", "dep-own"), rs("rs-old", "dep-own"), rs("rs-foreign", "dep-foreign")}})
		case "/api/v1/namespaces/kr-local/pods":
			if r.URL.Query().Get("labelSelector") == "" {
				t.Error("shared namespace was queried without a selector")
			}
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: pods})
		case "/apis/metrics.k8s.io/v1beta1/namespaces/kr-local/pods":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v1/namespaces/kr-local/pods/own-running/log":
			logCalls++
			w.Header().Set("Content-Type", "text/plain")
			if r.URL.Query().Get("previous") == "true" {
				_, _ = w.Write([]byte("previous crash log"))
			} else {
				_, _ = w.Write([]byte("application log"))
			}
		default:
			t.Errorf("unexpected cluster request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user: {}\n", server.URL)
	env := model.Environment{Name: name, K8sKubeconfig: kubeconfig, IsActive: true}
	mustCreate(t, tx, &env)
	app := model.Application{Name: name, CreatedBy: "admin"}
	mustCreate(t, tx, &app)
	bindingRow := model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   env.ID,
		Namespace:       "kr-local",
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    name,
		TargetContainer: "main",
		Origin:          model.GitOpsOriginImported,
	}
	mustCreate(t, tx, &bindingRow)
	appsRepo := repository.NewApplicationRepository(tx)
	envsRepo := repository.NewEnvironmentRepository(tx)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(tx)
	appSvc := &ApplicationService{apps: appsRepo, envs: envsRepo, gitopsBindings: bindingsRepo}
	svc := NewPodService(appsRepo, envsRepo, false)
	svc.SetApplicationService(appSvc)
	ctx := context.Background()
	items, err := svc.ListForApplication(ctx, app.ID, "all", "")
	if err != nil || len(items) != 2 || items[0].Namespace != "kr-local" || items[0].Environment != env.Name || items[0].Containers[0].Image != "example:v1" {
		t.Fatalf("wrong workload Pods: %+v %v", items, err)
	}
	filtered, err := svc.ListForApplication(ctx, app.ID, env.Name, "running")
	if err != nil || len(filtered) != 1 || filtered[0].Name != "own-running" {
		t.Fatalf("status filtering failed: %+v %v", filtered, err)
	}
	before := k8sCalls
	if items, err := svc.ListForApplication(ctx, app.ID, "other", ""); err != nil || len(items) != 0 || k8sCalls != before {
		t.Fatalf("queried another environment: %+v %v", items, err)
	}
	log, err := svc.AppPodLog(ctx, app.ID, "kr-local", "own-running", "main", env.Name, 50, 0, false)
	if err != nil || log.Log != "application log" || logCalls != 1 {
		t.Fatalf("bound application log failed: %+v %v", log, err)
	}
	if target, err := svc.ResolveAppExecTarget(ctx, app.ID, "kr-local", "own-running", "main", env.Name); err != nil || target.Namespace != "kr-local" || target.EnvName != env.Name {
		t.Fatalf("bound exec target failed: %+v %v", target, err)
	}
	for _, tc := range []struct{ namespace, pod, environment string }{
		{name, "own-running", env.Name}, {"kr-local", "own-running", "other"},
		{"kr-local", "own-running", unrelated.Name},
		{"kr-local", "foreign", env.Name}, {"kr-local", "orphan", env.Name}, {"kr-local", "wrong-labels", env.Name},
	} {
		if _, err := svc.AppPodLog(ctx, app.ID, tc.namespace, tc.pod, "main", tc.environment, 50, 0, false); err == nil {
			t.Fatalf("accepted foreign log: %+v", tc)
		}
		if _, err := svc.ResolveAppExecTarget(ctx, app.ID, tc.namespace, tc.pod, "main", tc.environment); err == nil {
			t.Fatalf("accepted foreign exec: %+v", tc)
		}
	}
	if logCalls != 1 {
		t.Fatal("foreign Pod log endpoint was accessed")
	}
	fail = true
	if _, err := svc.ListForApplication(ctx, app.ID, "all", ""); err == nil {
		t.Fatal("cluster error was presented as empty success")
	}
	fail = false
	if err := tx.Model(&model.Environment{}).Where("id = ?", env.ID).Update("is_production", true).Error; err != nil {
		t.Fatal(err)
	}
	// v2.0：生产环境只读日志已解绑 prodOpsEnabled（支持 previous=true 读取前序容器崩溃日志）
	prodLog, err := svc.AppPodLog(ctx, app.ID, "kr-local", "own-running", "main", env.Name, 50, 0, true)
	if err != nil || prodLog.Log != "previous crash log" {
		t.Fatalf("production read-only --previous log should be unbound from prodOpsEnabled: %+v %v", prodLog, err)
	}
	// 生产交互式终端仍受 allow_pod_exec / prodOpsEnabled 保护
	if _, err := svc.ResolveAppExecTarget(ctx, app.ID, "kr-local", "own-running", "main", env.Name); errx.Code(err) != 40301 {
		t.Fatalf("production exec guard was bypassed: %v", err)
	}
	if err := tx.Model(&model.Environment{}).Where("id = ?", env.ID).Update("allow_pod_exec", true).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResolveAppExecTarget(ctx, app.ID, "kr-local", "own-running", "main", env.Name); err != nil {
		t.Fatalf("allow_pod_exec=true should permit production exec target: %v", err)
	}
	if _, err := svc.ListForApplication(ctx, app.ID, "all", ""); err != nil {
		t.Fatalf("read-only production listing was blocked: %v", err)
	}
	// 回滚解除导入绑定后不再从 kr-local 绑定工作负载返回 Pod
	if err := repository.NewTakeoverRepository(tx).MarkRegistrationRolledBack(ctx, app.ID, env.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AppPodLog(ctx, app.ID, "kr-local", "own-running", "main", env.Name, 50, 0, false); err == nil {
		t.Fatal("rolled-back binding namespace should no longer be accepted")
	}
}

func TestTakeoverPipelineConfigurationAndBuild(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineRun{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	app := model.Application{Name: fmt.Sprintf("takeover-ci-%d", time.Now().UnixNano()), CreatedBy: "admin"}
	mustCreate(t, tx, &app)
	bindingRow := model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: model.NewUUID(),
		Namespace:     "kr-local",
		Origin:        model.GitOpsOriginImported,
	}
	mustCreate(t, tx, &bindingRow)
	provider := newFakePipelineProvider()
	svc := NewPipelineService(repository.NewApplicationRepository(tx), repository.NewPipelineRepository(tx), provider)
	pipeline, created, err := svc.UpsertForApplication(context.Background(), app.ID, UpsertPipelineInput{JenkinsJob: "team/existing-job", JenkinsParams: model.ParamMap{"BRANCH": "main"}})
	if err != nil || !created {
		t.Fatalf("takeover pipeline configuration rejected: %v", err)
	}
	run, err := svc.TriggerBuild(context.Background(), pipeline.ID, model.ParamMap{"BRANCH": "release/v1"}, "admin")
	if err != nil || run.JenkinsBuildID == 0 || provider.lastParams["BRANCH"] != "release/v1" {
		t.Fatalf("takeover build rejected: %+v %v", run, err)
	}
	svc.pollers.Drain(context.Background())
	if _, _, err := svc.UpsertForApplication(context.Background(), app.ID, UpsertPipelineInput{JenkinsJob: ""}); err == nil {
		t.Fatal("empty Job accepted")
	}
	if _, err := svc.TriggerBuild(context.Background(), pipeline.ID, model.ParamMap{"BRANCH": "main; id"}, "admin"); err == nil {
		t.Fatal("invalid branch override accepted")
	}
	saved, err := repository.NewApplicationRepository(tx).FindByID(context.Background(), app.ID)
	stillBound, berr := repository.NewApplicationGitOpsBindingRepository(tx).Find(context.Background(), app.ID, bindingRow.EnvironmentID)
	if err != nil || berr != nil || stillBound == nil || stillBound.Namespace != "kr-local" || saved.GitRepo != "" {
		t.Fatal("pipeline configuration changed the GitOps or source binding")
	}
}
