package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
)

type staticPermChecker struct {
	grants map[string]map[string]bool
}

func (s *staticPermChecker) HasPermission(_ context.Context, userID, perm string) (bool, error) {
	if s.grants == nil {
		return false, nil
	}
	return s.grants[userID][perm], nil
}

// TestPodHandlerProdLogsUnboundPreviousAllowPodExecAndDelete 验证 v2.0 PodHandler 生产环境授权契约：
// 1) AppLogs（支持 ?previous=true）与 AppPodEvents 解绑 prodOpsEnabled，成员具备 PermPodsLogs（或 ops/admin）即放行；
// 2) AppExec 与 AppNetworkTest 在生产环境要求 (env.AllowPodExec || prodOpsEnabled) 且具备 PermPodsExec；
// 3) DeleteAppPod 在生产环境校验 PermPodsExec 且仅允许删除归属该应用 Deployment 的 Pod。
func TestPodHandlerProdLogsUnboundPreviousAllowPodExecAndDelete(t *testing.T) {
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		t.Fatal(err)
	}
	db, err := testdb.Open("ut_handler_pod", nil)
	if err != nil {
		if testdb.IsMigrateError(err) {
			t.Fatal(err)
		}
		t.Skipf("跳过数据库测试（TEST_DB_URL 不可达）: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.Application{}, &model.ApplicationMember{},
		&model.Environment{}, &model.ApplicationGitOpsBinding{}, &model.DeploymentRecord{}, &model.Pipeline{}); err != nil {
		t.Fatal(err)
	}

	ctrl := true
	const (
		ns           = "prod-ns"
		workloadName = "pay-core"
		rsName       = "pay-core-6d4f"
		ownPodName   = "pay-core-6d4f-p1"
		otherPodName = "risk-8a2b-p9"
	)
	dep := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: workloadName, Namespace: ns, UID: "dep-pay"},
		Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": workloadName}}},
	}
	rs := appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: rsName, Namespace: ns, UID: "rs-pay",
			Labels:          map[string]string{"app": workloadName},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: workloadName, UID: "dep-pay", Controller: &ctrl}},
		},
	}
	ownPod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: ownPodName, Namespace: ns,
			Labels:          map[string]string{"app": workloadName},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rsName, UID: "rs-pay", Controller: &ctrl}},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "pay", Image: "harbor.local/prod/pay:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	otherPod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: otherPodName, Namespace: ns,
			Labels: map[string]string{"app": "risk"},
		},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "risk", Image: "harbor.local/prod/risk:v1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	var deletedCount int
	k8sSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/deployments/"+workloadName:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(dep)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/replicasets":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(appsv1.ReplicaSetList{Items: []appsv1.ReplicaSet{rs}})
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/"+ns+"/replicasets/"+rsName:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(rs)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.PodList{Items: []corev1.Pod{ownPod, otherPod}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+ownPodName:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ownPod)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+otherPodName:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(otherPod)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+ownPodName+"/log":
			w.Header().Set("Content-Type", "text/plain")
			if r.URL.Query().Get("previous") == "true" {
				_, _ = w.Write([]byte("panic: previous crash trace"))
			} else {
				_, _ = w.Write([]byte("ready: serving traffic"))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/"+ns+"/events":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.EventList{})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/"+ns+"/pods/"+ownPodName:
			deletedCount++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ownPod)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(k8sSrv.Close)

	kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\n    insecure-skip-tls-verify: true\nusers:\n- name: u\n  user:\n    token: t\ncontexts:\n- name: ctx\n  context:\n    cluster: c\n    user: u\ncurrent-context: ctx\n", k8sSrv.URL)
	suffix := model.NewUUID()[:6]
	prodEnv := &model.Environment{
		Name:          "prod-" + suffix,
		IsActive:      true,
		IsProduction:  true,
		AllowPodExec:  false,
		K8sClusterURL: k8sSrv.URL,
		K8sKubeconfig: kubeconfig,
	}
	app := &model.Application{Name: "pay-" + suffix, CreatedBy: "admin"}
	devNoPerm := &model.User{Username: "dev-noperm-" + suffix, Email: "d1-" + suffix + "@test.local", Role: model.RoleDeveloper}
	devLogsPerm := &model.User{Username: "dev-logs-" + suffix, Email: "d2-" + suffix + "@test.local", Role: model.RoleDeveloper}
	opsUser := &model.User{Username: "ops-" + suffix, Email: "ops-" + suffix + "@test.local", Role: model.RoleOps}
	for _, row := range []any{prodEnv, app, devNoPerm, devLogsPerm, opsUser} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []*model.User{devNoPerm, devLogsPerm, opsUser} {
		if err := db.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: u.ID, Role: model.AppMemberRoleMember}).Error; err != nil {
			t.Fatal(err)
		}
	}
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID:   app.ID,
		EnvironmentID:   prodEnv.ID,
		Namespace:       ns,
		RepoURL:         "https://git.example.com/ops/gitops.git",
		Revision:        "main",
		KustomizePath:   "envs/" + prodEnv.Name + "/" + app.Name,
		WorkloadKind:    model.WorkloadKindDeployment,
		WorkloadName:    workloadName,
		TargetContainer: "pay",
	}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	appsRepo := repository.NewApplicationRepository(db)
	envsRepo := repository.NewEnvironmentRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appSvc := service.NewApplicationService(appsRepo, nil, nil, envsRepo, nil, nil, nil)
	appSvc.SetGitOpsBindingRepo(bindingsRepo)

	// prodOpsEnabled = false！验证生产只读日志已完全解绑该开关
	podSvc := service.NewPodService(appsRepo, envsRepo, false)
	podSvc.SetApplicationService(appSvc)

	memberSvc := service.NewApplicationMemberService(
		repository.NewApplicationMemberRepository(db),
		appsRepo,
		repository.NewDeploymentRepository(db),
		repository.NewPipelineRepository(db),
		repository.NewUserRepository(db),
	)
	guard := middleware.NewPermissionGuard(&staticPermChecker{
		grants: map[string]map[string]bool{
			devLogsPerm.ID: {model.PermPodsLogs: true},
			opsUser.ID:     {model.PermPodsLogs: true, model.PermPodsExec: true},
		},
	})
	podHandler := NewPodHandler(podSvc, guard, memberSvc, nil, false)

	callAs := func(u *model.User, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(middleware.CtxUserID, u.ID)
			c.Set(middleware.CtxUsername, u.Username)
			c.Set(middleware.CtxUserRole, u.Role)
			c.Set(middleware.CtxUserRoles, []string{u.Role})
			c.Next()
		})
		r.GET("/api/v1/applications/:id/pods/:namespace/:name/logs", podHandler.AppLogs)
		r.GET("/api/v1/applications/:id/pods/:namespace/:name/events", podHandler.AppPodEvents)
		r.GET("/api/v1/applications/:id/pods/:namespace/:name/exec", podHandler.AppExec)
		r.POST("/api/v1/applications/:id/pods/:namespace/:name/network-test", podHandler.AppNetworkTest)
		r.DELETE("/api/v1/applications/:id/pods/:namespace/:name", podHandler.DeleteAppPod)

		var reader *bytes.Reader
		if body != "" {
			reader = bytes.NewReader([]byte(body))
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// 1. 生产 AppLogs & AppPodEvents：无 PermPodsLogs 返 403；有 PermPodsLogs 即使 prodOpsEnabled=false 也 200 放行，且 ?previous=true 生效
	basePodURL := "/api/v1/applications/" + app.ID + "/pods/" + ns + "/" + ownPodName
	if w := callAs(devNoPerm, http.MethodGet, basePodURL+"/logs?environment="+prodEnv.Name, ""); w.Code != http.StatusForbidden {
		t.Fatalf("dev without PermPodsLogs must get 403 in prod, got %d: %s", w.Code, w.Body.String())
	}
	wPrev := callAs(devLogsPerm, http.MethodGet, basePodURL+"/logs?environment="+prodEnv.Name+"&previous=true", "")
	if wPrev.Code != http.StatusOK || !strings.Contains(wPrev.Body.String(), "previous crash trace") {
		t.Fatalf("dev with PermPodsLogs should read prod --previous logs with prodOpsEnabled=false, got %d: %s", wPrev.Code, wPrev.Body.String())
	}
	if wEv := callAs(devLogsPerm, http.MethodGet, basePodURL+"/events?environment="+prodEnv.Name, ""); wEv.Code != http.StatusOK {
		t.Fatalf("dev with PermPodsLogs should read prod pod events with prodOpsEnabled=false, got %d: %s", wEv.Code, wEv.Body.String())
	}

	// 2. 生产 AppExec / AppNetworkTest：AllowPodExec=false 且 prodOpsEnabled=false 时连 ops 都 403；开启 AllowPodExec=true 后要求 PermPodsExec
	if w := callAs(opsUser, http.MethodGet, basePodURL+"/exec?environment="+prodEnv.Name, ""); w.Code != http.StatusForbidden {
		t.Fatalf("AppExec must return 403 when AllowPodExec=false and prodOpsEnabled=false, got %d", w.Code)
	}
	if err := db.Model(prodEnv).Update("allow_pod_exec", true).Error; err != nil {
		t.Fatal(err)
	}
	if w := callAs(devLogsPerm, http.MethodPost, basePodURL+"/network-test", `{"host":"10.0.0.1","port":80,"environment":"`+prodEnv.Name+`"}`); w.Code != http.StatusForbidden {
		t.Fatalf("AppNetworkTest in prod with AllowPodExec=true still requires PermPodsExec, got %d", w.Code)
	}

	// 3. DeleteAppPod：生产环境无 PermPodsExec 返 403；有 PermPodsExec 时拒绝跨应用 Pod（403）并成功删除归属 Pod（200）
	if w := callAs(devLogsPerm, http.MethodDelete, basePodURL+"?environment="+prodEnv.Name, ""); w.Code != http.StatusForbidden {
		t.Fatalf("DeleteAppPod in prod without PermPodsExec must return 403, got %d", w.Code)
	}
	foreignURL := "/api/v1/applications/" + app.ID + "/pods/" + ns + "/" + otherPodName + "?environment=" + prodEnv.Name
	if w := callAs(opsUser, http.MethodDelete, foreignURL, ""); w.Code != http.StatusForbidden || deletedCount != 0 {
		t.Fatalf("DeleteAppPod must reject foreign pod in same namespace with 403, got %d deleted=%d", w.Code, deletedCount)
	}
	if w := callAs(opsUser, http.MethodDelete, basePodURL+"?environment="+prodEnv.Name, ""); w.Code != http.StatusOK || deletedCount != 1 {
		t.Fatalf("DeleteAppPod for owned pod should succeed with 200, got %d deleted=%d: %s", w.Code, deletedCount, w.Body.String())
	}

	// 4. P1-10：AllowedDeployRoles 非空时，具备 PermPodsExec 的非 admin/ops 成员（如 qa）应放行，
	//    此前因传入 nil perms 导致 CanOperateAppInEnv 在生产环境误拒；角色不在白名单内则被拒。
	qaExecUser := &model.User{Username: "qa-exec-" + suffix, Email: "qa-exec-" + suffix + "@test.local", Role: model.RoleQA}
	if err := db.Create(qaExecUser).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ApplicationMember{ApplicationID: app.ID, UserID: qaExecUser.ID, Role: model.AppMemberRoleMember}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(prodEnv).Update("allowed_deploy_roles", model.StringList{model.RoleQA, model.RoleOps}).Error; err != nil {
		t.Fatal(err)
	}
	guardWithQAExec := middleware.NewPermissionGuard(&staticPermChecker{
		grants: map[string]map[string]bool{
			qaExecUser.ID:  {model.PermPodsLogs: true, model.PermPodsExec: true},
			devLogsPerm.ID: {model.PermPodsLogs: true},
		},
	})
	podHandler.guard = guardWithQAExec
	if w := callAs(qaExecUser, http.MethodDelete, basePodURL+"?environment="+prodEnv.Name, ""); w.Code != http.StatusOK || deletedCount != 2 {
		t.Fatalf("P1-10: qa with PermPodsExec and allowed role must succeed in DeleteAppPod, got %d deleted=%d: %s", w.Code, deletedCount, w.Body.String())
	}
	if w := callAs(devLogsPerm, http.MethodDelete, basePodURL+"?environment="+prodEnv.Name, ""); w.Code != http.StatusForbidden {
		t.Fatalf("P1-10: developer outside AllowedDeployRoles must be rejected with 403, got %d", w.Code)
	}
}
