package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
)

// TestV2ProductionConfigChangeApprovalFlow 验证 v2.0 生产/审批环境配置变更契约：
// developer owner 修改 Kustomize 部署配置（PUT /deployment-config）不再返回 403，
// 而是生成 pending_approval 配置变更单（批准前绝不修改 GitLab），审批通过后原子提交到 envs/<env>/<app>/kustomization.yaml。
func TestV2ProductionConfigChangeApprovalFlow(t *testing.T) {
	const (
		appName = "v2-prod-cfg-app"
		ns      = "kr-prod"
		devID   = "00000000-0000-0000-0000-00000000a002"
		opsID   = "00000000-0000-0000-0000-00000000a003"
	)
	envName := fmt.Sprintf("v2-prod-%d", time.Now().UnixNano()%1_000_000)
	opsTok, err := testJWT.Generate(opsID, "ops-user", model.RoleOps, 0)
	if err != nil {
		t.Fatal(err)
	}

	server := newTestServer(t, withDeployGitOpsServices(),
		withDeploySvcHook(func(svc *service.DeploymentService) { svc.SetPollingGate(func() bool { return false }) }))
	fx := newTakeoverFixtureForServer(t, server, envName, "ok",
		tkJavaApp(appName, ns, "harbor.example.com:8443/dist/"+appName+":v1.0.0"))

	// 先由 admin 完成存量 Kustomize 纳管（生成 envs/<env>/<app>/{deployment.yaml,kustomization.yaml}），
	// 再将环境升级为生产 + 审批开启（审批人 ops-user），并将 dev-user 设为应用 owner
	_, apps := registerLifecycleTakeover(t, fx, appName)
	app := apps[appName]
	addMemberAs(t, server, adminTok, app.ID, devID, model.AppMemberRoleOwner)
	addMemberAs(t, server, adminTok, app.ID, opsID, model.AppMemberRoleMember)

	requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/environments/"+fx.envID, adminTok, map[string]any{
		"is_production":     true,
		"require_approval":  true,
		"default_approvers": []string{"ops-user"},
	}), http.StatusOK, 0)

	// 1. 读取当前 Kustomize 配置与乐观锁版本令牌
	valEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet,
		"/api/v1/applications/"+app.ID+"/template-values?environment_id="+fx.envID, developerTok, nil), http.StatusOK, 0)
	var view struct {
		LastCommitID string `json:"last_commit_id"`
	}
	if err := json.Unmarshal(valEnv.Data, &view); err != nil || view.LastCommitID == "" {
		t.Fatalf("读取 Kustomize 版本令牌失败: %v (%s)", err, valEnv.Data)
	}
	kustPath := "envs/" + envName + "/" + appName + "/kustomization.yaml"
	beforeKust := fx.gl.Files()[kustPath]
	commitsBefore := fx.gl.CommitCount()

	// 2. developer owner 在生产环境提交配置变更 → 返回 200 + pending_approval 配置变更单（非 403）
	cfgEnv := requireEnvelope(t, doRequest(t, server, http.MethodPut,
		"/api/v1/applications/"+app.ID+"/deployment-config?environment_id="+fx.envID, developerTok, map[string]any{
			"replicas":        3,
			"cpu_request":     "100m",
			"cpu_limit":       "500m",
			"base_commit_sha": view.LastCommitID,
			"description":     "v2 生产扩容至 3 副本",
		}), http.StatusOK, 0)
	var cfgRes service.ConfigChangeResult
	if err := json.Unmarshal(cfgEnv.Data, &cfgRes); err != nil {
		t.Fatalf("解析配置变更结果失败: %v", err)
	}
	if !cfgRes.PendingApproval || cfgRes.DeploymentID == "" || cfgRes.RenderedDiff == "" {
		t.Fatalf("生产配置变更应生成含 diff 的待审批单: %+v", cfgRes)
	}
	cleanupDeploymentRecord(t, cfgRes.DeploymentID)
	t.Cleanup(func() {
		_ = testDB.Exec("DELETE FROM approval_steps WHERE approval_id IN (SELECT id FROM deployment_approvals WHERE deployment_id = ?)", cfgRes.DeploymentID).Error
		_ = testDB.Unscoped().Where("deployment_id = ?", cfgRes.DeploymentID).Delete(&model.DeploymentApproval{}).Error
	})

	// 批准前绝不修改 GitLab
	if fx.gl.CommitCount() != commitsBefore || fx.gl.Files()[kustPath] != beforeKust {
		t.Fatal("审批通过前不得向 GitLab 提交生产配置变更")
	}

	// 3. 发起人不能自批（403），ops-user 审批通过后异步提交到 GitLab envs/<env>/<app>/kustomization.yaml
	requireEnvelope(t, doRequest(t, server, http.MethodPost,
		"/api/v1/deployments/"+cfgRes.DeploymentID+"/approval/approve", developerTok,
		map[string]string{"comment": "self approve"}), http.StatusForbidden, 40301)

	requireEnvelope(t, doRequest(t, server, http.MethodPost,
		"/api/v1/deployments/"+cfgRes.DeploymentID+"/approval/approve", opsTok,
		map[string]string{"comment": "ops approve prod scale"}), http.StatusOK, 0)

	applied := waitDeploymentApplied(t, cfgRes.DeploymentID)
	if applied.ChangeType != model.DeploymentChangeTypeConfig || applied.GitCommitSHA == "" {
		t.Fatalf("配置变更单执行后应记录 change_type=config 与 git_commit_sha: %+v", applied)
	}
	afterKust := fx.gl.Files()[kustPath]
	if !strings.Contains(afterKust, "replicas: 3") || !strings.Contains(afterKust, "500m") {
		t.Fatalf("审批通过后应将新副本数与配额写入 %s，实际:\n%s", kustPath, afterKust)
	}
}

// TestV2ProductionPodLogsPermissionGate 验证 v2.0 生产 Pod 只读日志授权契约：
// 即使全局 ProdOperationsEnabled=false，持有 pods:logs 权限的应用成员仍可读取生产 Pod 日志（含 ?previous=true）；
// 无 pods:logs 权限的普通 developer 返回 403。
func TestV2ProductionPodLogsPermissionGate(t *testing.T) {
	const ns = "v2-prod-logs-ns"
	podName := ns + "-6b8d9-xyz"
	deployUID, rsUID := "dep-v2-logs-1", "rs-v2-logs-1"

	mux := http.NewServeMux()
	mux.HandleFunc("/apis/apps/v1/namespaces/"+ns+"/deployments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"items":[{"metadata":{"name":%q,"namespace":%q,"uid":%q},"spec":{"selector":{"matchLabels":{"app":%q}}}}]}`, ns, ns, deployUID, ns)
	})
	mux.HandleFunc("/apis/apps/v1/namespaces/"+ns+"/deployments/"+ns, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"metadata":{"name":%q,"namespace":%q,"uid":%q},"spec":{"selector":{"matchLabels":{"app":%q}}}}`, ns, ns, deployUID, ns)
	})
	mux.HandleFunc("/apis/apps/v1/namespaces/"+ns+"/replicasets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"items":[{"metadata":{"name":%q,"namespace":%q,"uid":%q,"labels":{"app":%q},"ownerReferences":[{"kind":"Deployment","name":%q,"uid":%q,"controller":true}]}}]}`, ns+"-6b8d9", ns, rsUID, ns, ns, deployUID)
	})
	podObj := fmt.Sprintf(`{"metadata":{"name":%q,"namespace":%q,"uid":"pod-v2-1","labels":{"app":%q},"ownerReferences":[{"kind":"ReplicaSet","name":%q,"uid":%q,"controller":true}]},"spec":{"containers":[{"name":"app","image":"example.com/app:v1"}]},"status":{"phase":"Running"}}`, podName, ns, ns, ns+"-6b8d9", rsUID)
	mux.HandleFunc("/api/v1/namespaces/"+ns+"/pods", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"items":[%s]}`, podObj)
	})
	mux.HandleFunc("/api/v1/namespaces/"+ns+"/pods/"+podName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(podObj))
	})
	mux.HandleFunc("/api/v1/namespaces/"+ns+"/pods/"+podName+"/log", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("previous") == "true" {
			_, _ = w.Write([]byte("PANIC: OOMKilled in previous container instance\n"))
			return
		}
		_, _ = w.Write([]byte("INFO: current container running\n"))
	})
	k8sSrv := httptest.NewServer(mux)
	t.Cleanup(k8sSrv.Close)

	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: mock
  cluster:
    server: %s
contexts:
- name: ctx
  context:
    cluster: mock
    user: mock
current-context: ctx
users:
- name: mock
  user: {}
`, k8sSrv.URL)

	// newTestServer 默认 ProdOperationsEnabled=false
	server := newTestServer(t)
	argoSrv := startFakeArgoCDForDeploy(t)
	envName := fmt.Sprintf("v2-prod-podlog-%d", time.Now().UnixNano()%1_000_000)

	appResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
		"name":     ns,
		"git_repo": "https://git.example.com/team/" + ns + ".git",
	}), http.StatusCreated, 0)
	var app model.Application
	if err := json.Unmarshal(appResp.Data, &app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = testDB.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{}).Error
		_ = testDB.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationMember{}).Error
		_ = testDB.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}).Error
	})

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":            envName,
		"k8s_cluster_url": k8sSrv.URL,
		"kubeconfig":      kubeconfig,
		"argocd_url":      argoSrv.URL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
		"is_production":   true,
	}), http.StatusCreated, 0)
	var prodEnv model.Environment
	if err := json.Unmarshal(envResp.Data, &prodEnv); err != nil {
		t.Fatal(err)
	}

	// 写入应用在生产环境的 GitOps 绑定（供 AppPodEnv 定位运行命名空间与工作负载）
	binding := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: prodEnv.ID,
		Namespace:     ns,
		KustomizePath: "envs/" + envName + "/" + ns,
		WorkloadKind:  model.WorkloadKindDeployment,
		WorkloadName:  ns,
	}
	if err := testDB.Create(binding).Error; err != nil {
		t.Fatal(err)
	}

	// 创建仅持有 applications:view + pods:logs 自定义角色的普通开发成员（非 ops/admin）
	logsUser := model.User{
		Username:   fmt.Sprintf("dev-podlogs-%d", time.Now().UnixNano()%1_000_000),
		Role:       model.RoleDeveloper,
		AuthSource: model.AuthSourceLocal,
	}
	logsRole := model.Role{
		Name:        fmt.Sprintf("prod-pod-logs-reader-%d", time.Now().UnixNano()%1_000_000),
		Permissions: model.StringList{model.PermApplicationsView, model.PermPodsLogs},
	}
	if err := testDB.Create(&logsUser).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Create(&logsRole).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Create(&model.UserRole{UserID: logsUser.ID, RoleID: logsRole.ID}).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = testDB.Delete(&model.UserRole{}, "user_id = ?", logsUser.ID).Error
		_ = testDB.Unscoped().Delete(&model.Role{}, "id = ?", logsRole.ID).Error
		_ = testDB.Unscoped().Delete(&model.User{}, "id = ?", logsUser.ID).Error
	})
	addMemberAs(t, server, adminTok, app.ID, logsUser.ID, model.AppMemberRoleMember)
	logsUserTok, err := testJWT.Generate(logsUser.ID, logsUser.Username, logsUser.Role, logsUser.TokenVersion)
	if err != nil {
		t.Fatal(err)
	}

	logURL := "/api/v1/applications/" + app.ID + "/pods/" + ns + "/" + podName + "/logs?environment=" + envName + "&container=app&previous=true"

	// 无 pods:logs 的普通 developer 被 403 拦截
	requireEnvelope(t, doRequest(t, server, http.MethodGet, logURL, developerTok, nil), http.StatusForbidden, 40301)

	// 持有 pods:logs 自定义角色的 developer 在 ProdOperationsEnabled=false 下仍获 200 放行并拿到崩溃前日志
	okEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, logURL, logsUserTok, nil), http.StatusOK, 0)
	if !strings.Contains(string(okEnv.Data), "OOMKilled in previous container instance") {
		t.Fatalf("应返回 previous 容器日志，实际: %s", okEnv.Data)
	}
}
