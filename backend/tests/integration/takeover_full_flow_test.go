package integration

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
)

// 端到端集成测试：扫描 → 预览 → 接管 → 任务跟踪 全链路。
// 集群 3 个 Deployment（office-bpm / another-app / already-managed-app），
// 模板仓含 java-springboot，ArgoCD 初始无对应 Application。

func TestTakeoverFullFlow(t *testing.T) {
	managed := tkDeployment("already-managed-app", "kr-local", "harbor.example.com:8443/dist/already-managed-app:1.0.0", func(d *appsv1.Deployment) {
		d.Labels["app.kubernetes.io/instance"] = "already-managed-app"
		d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "already-managed-app"}}
		d.Spec.Template.Labels = map[string]string{"app": "already-managed-app"}
	})
	fx := newTakeoverFixture(t, "kr-local",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23"),
		tkJavaApp("another-app", "kr-local", "harbor.example.com:8443/dist/another-app-jdk17:1.0.0"),
		managed,
	)

	// 1. 扫描：3 个 Deployment，纳管标记正确
	scanResult := postScan(t, fx)
	if len(scanResult) != 3 {
		t.Fatalf("应扫到 3 个 Deployment，实际 %d", len(scanResult))
	}
	if !scanResult["already-managed-app"].AlreadyManaged {
		t.Fatalf("already-managed-app 应标记已纳管: %+v", scanResult["already-managed-app"])
	}
	if scanResult["office-bpm"].AlreadyManaged || scanResult["another-app"].AlreadyManaged {
		t.Fatalf("office-bpm/another-app 应可接管: %+v %+v", scanResult["office-bpm"], scanResult["another-app"])
	}

	// 2. 预览：两个可接管应用渲染一致
	previews := previewTakeover(t, fx, []string{"office-bpm", "another-app"})
	if len(previews) != 2 {
		t.Fatalf("应预览 2 个应用，实际 %d", len(previews))
	}
	for _, name := range []string{"office-bpm", "another-app"} {
		p := previewByName(previews, name)
		if p == nil || p["render_consistent"] != true {
			t.Fatalf("%s 应渲染一致: %v", name, p)
		}
	}

	// 3. 接管：全部 3 个（含 already-managed，执行中跳过）
	taskID := postExecute(t, fx, []string{"office-bpm", "another-app", "already-managed-app"}, false)

	// 4. 任务跟踪：轮询到终态
	view := waitTaskDone(t, fx.server, taskID)
	office := view.Items[itemByName(t, view, "office-bpm")]
	another := view.Items[itemByName(t, view, "another-app")]
	skipped := view.Items[itemByName(t, view, "already-managed-app")]

	if office.Status != "success" || another.Status != "success" {
		t.Fatalf("两个应用应接管成功: office=%+v another=%+v", office, another)
	}
	if view.Task.Completed != 2 || view.Task.Failed != 0 || view.Task.Status != "success" {
		t.Fatalf("任务应 success（completed=2）：status=%s completed=%d failed=%d",
			view.Task.Status, view.Task.Completed, view.Task.Failed)
	}
	if skipped.Status != "skipped" || !strings.Contains(skipped.Error, "纳管") {
		t.Fatalf("已纳管应用应跳过: %+v", skipped)
	}

	// 5. GitLab 断言：两个应用三件套齐全（按环境目录 apps/<env>/<app>/）
	files := fx.gl.Files()
	for _, app := range []string{"office-bpm", "another-app"} {
		for _, suffix := range []string{"Chart.yaml", "values.yaml", "meta.yaml"} {
			path := "apps/" + fx.envName + "/" + app + "/" + suffix
			if files[path] == "" {
				t.Fatalf("缺少 %s", path)
			}
		}
		if !strings.Contains(files["apps/"+fx.envName+"/"+app+"/meta.yaml"], "createdBy: admin-user") {
			t.Fatalf("%s meta.yaml 审计字段不正确", app)
		}
	}
	if files["apps/"+fx.envName+"/already-managed-app/values.yaml"] != "" {
		t.Fatal("已纳管应用不应写入模板仓")
	}

	// 6. ArgoCD 断言：Application 已创建，尚未同步。
	for _, appName := range []string{"office-bpm-kr-local", "another-app-kr-local"} {
		if !fx.argo.Has(appName) {
			t.Fatalf("ArgoCD 应存在 %s", appName)
		}
		if fx.argo.AutoSyncEnabled(appName) {
			t.Fatalf("%s 的 auto-sync 应关闭", appName)
		}
	}
	if n := fx.argo.SyncCount(); n != 0 {
		t.Fatalf("接管不应触发 ArgoCD Sync: %d", n)
	}

	// 7. 集群 Deployment 原样保留
	deps := fx.k8s.snapshot()
	if len(deps) != 3 {
		t.Fatalf("集群 Deployment 数量不应变化: %d", len(deps))
	}
	for _, d := range deps {
		if d.Name == "office-bpm" &&
			(d.Spec.Replicas == nil || *d.Spec.Replicas != 2 ||
				d.Spec.Template.Spec.Containers[0].Image != "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23") {
			t.Fatalf("office-bpm Deployment 被修改: %+v", d)
		}
	}
}

func registerLifecycleTakeover(t *testing.T, fx *takeoverFixture, names ...string) (string, map[string]model.Application) {
	t.Helper()
	taskID := postExecute(t, fx, names, false)
	t.Cleanup(func() {
		var ids []string
		if err := testDB.Model(&model.TakeoverItem{}).Where("task_id = ? AND application_id IS NOT NULL", taskID).Pluck("application_id", &ids).Error; err != nil {
			t.Errorf("读取待清理的登记 ID: %v", err)
			return
		}
		if err := testDB.Unscoped().Where("task_id = ?", taskID).Delete(&model.TakeoverItem{}).Error; err != nil {
			t.Errorf("清理接管条目: %v", err)
		}
		if err := testDB.Unscoped().Where("id = ?", taskID).Delete(&model.TakeoverTask{}).Error; err != nil {
			t.Errorf("清理接管任务: %v", err)
		}
		if len(ids) == 0 {
			return
		}
		if err := testDB.Where("aggregate_id IN ?", ids).Delete(&model.PlatformEvent{}).Error; err != nil {
			t.Errorf("清理应用事件: %v", err)
		}
		if err := testDB.Unscoped().Where("application_id IN ?", ids).Delete(&model.ApplicationMember{}).Error; err != nil {
			t.Errorf("清理应用成员: %v", err)
		}
		if err := testDB.Unscoped().Where("id IN ?", ids).Delete(&model.Application{}).Error; err != nil {
			t.Errorf("清理生命周期应用: %v", err)
		}
	})
	view := waitTaskDone(t, fx.server, taskID)
	apps := make(map[string]model.Application, len(names))
	for _, name := range names {
		item := view.Items[itemByName(t, view, name)]
		if item.Status != model.TakeoverStatusSuccess {
			t.Fatalf("接管未成功: %+v", item)
		}
		var app model.Application
		if err := testDB.Where("name = ? AND takeover->>'environment_id' = ?", name, fx.envID).Take(&app).Error; err != nil {
			t.Fatalf("读取接管应用 %s: %v", name, err)
		}
		apps[name] = app
	}
	return taskID, apps
}

func bindLifecycleRegistry(t *testing.T, fx *takeoverFixture, appIDs ...string) {
	t.Helper()
	response := requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/credentials", adminTok, map[string]any{
		"name": fx.envName + "-registry", "type": model.CredentialTypeHarbor,
		"registry_url": "https://harbor.example.com:8443", "username": "fixture-user", "secret": "fixture-secret",
	}), http.StatusCreated, 0)
	var credential model.RegistryCredential
	if err := json.Unmarshal(response.Data, &credential); err != nil || credential.ID == "" {
		t.Fatalf("无效的镜像凭证响应: %v", err)
	}
	t.Cleanup(func() {
		if err := testDB.Unscoped().Delete(&model.RegistryCredential{}, "id = ?", credential.ID).Error; err != nil {
			t.Errorf("清理镜像凭证: %v", err)
		}
	})
	for _, appID := range appIDs {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPut,
			"/api/v1/applications/"+appID+"/build-config?environment_id="+fx.envID, adminTok, map[string]any{
				"registry_type": model.CredentialTypeHarbor, "registry_credential_id": credential.ID, "registry_project": "dist",
			}), http.StatusOK, 0)
	}
}

func TestTakeoverManualGraduationPermissionsAndDeletion(t *testing.T) {
	const (
		ownerApp = "lifecycle-manual-owner"
		adminApp = "lifecycle-manual-admin"
		devID    = "00000000-0000-0000-0000-00000000a002"
		adminID  = "00000000-0000-0000-0000-00000000a001"
	)
	server := newTestServer(t, withDeployGitOpsServices())
	fx := newTakeoverFixtureForServer(t, server, "tk-lifecycle-manual", "ok",
		tkJavaApp(ownerApp, "kr-local", "harbor.example.com:8443/dist/"+ownerApp+":v1"),
		tkJavaApp(adminApp, "kr-local", "harbor.example.com:8443/dist/"+adminApp+":v1"))
	taskID, apps := registerLifecycleTakeover(t, fx, ownerApp, adminApp)
	ownerID, adminAppID := apps[ownerApp].ID, apps[adminApp].ID
	path := "/api/v1/applications/" + ownerID

	requireEnvelope(t, doRequest(t, server, http.MethodPost, path+"/graduate", adminTok, nil), http.StatusBadRequest, 40001)
	bindLifecycleRegistry(t, fx, ownerID, adminAppID)
	viewer := model.User{Username: "lifecycle-manual-viewer", Role: model.RoleDeveloper, AuthSource: model.AuthSourceLocal}
	role := model.Role{Name: "lifecycle-view-only", Permissions: model.StringList{model.PermApplicationsView}}
	if err := testDB.Create(&viewer).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testDB.Unscoped().Delete(&model.User{}, "id = ?", viewer.ID).Error; err != nil {
			t.Errorf("清理测试用户: %v", err)
		}
	})
	if err := testDB.Create(&role).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testDB.Delete(&model.UserRole{}, "user_id = ?", viewer.ID).Error; err != nil {
			t.Errorf("清理测试用户角色: %v", err)
		}
		if err := testDB.Unscoped().Delete(&model.Role{}, "id = ?", role.ID).Error; err != nil {
			t.Errorf("清理测试角色: %v", err)
		}
	})
	if err := testDB.Create(&model.UserRole{UserID: viewer.ID, RoleID: role.ID}).Error; err != nil {
		t.Fatal(err)
	}
	viewerTok, err := testJWT.Generate(viewer.ID, viewer.Username, viewer.Role, viewer.TokenVersion)
	if err != nil {
		t.Fatal(err)
	}
	addMemberAs(t, server, adminTok, ownerID, viewer.ID, model.AppMemberRoleOwner)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, path, viewerTok, nil), http.StatusOK, 0)
	addMemberAs(t, server, adminTok, ownerID, devID, model.AppMemberRoleMember)
	for _, tc := range []struct {
		name, token  string
		status, code int
	}{
		{"非成员不可见", newSecondDeveloperToken(t), http.StatusNotFound, 40401},
		{"普通成员不可毕业", developerTok, http.StatusForbidden, 40301},
		{"owner仍需编辑权限", viewerTok, http.StatusForbidden, 40301},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireEnvelope(t, doRequest(t, server, http.MethodPost, path+"/graduate", tc.token, nil), tc.status, tc.code)
		})
	}
	var registered model.Application
	if err := testDB.Take(&registered, "id = ?", ownerID).Error; err != nil {
		t.Fatal(err)
	}
	if registered.GitOps != nil || registered.Takeover == nil || !registered.Takeover.Equal(*apps[ownerApp].Takeover) {
		t.Fatal("拒绝毕业不得修改接管归属")
	}

	addMemberAs(t, server, adminTok, ownerID, devID, model.AppMemberRoleOwner)
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/applications/"+adminAppID+"/members/"+adminID, adminTok, nil), http.StatusOK, 0)
	beforeGit, beforeWorkloads := fx.gl.Files(), fx.k8s.snapshot()
	for _, tc := range []struct{ name, appName, token string }{
		{"有编辑权限的 owner", ownerApp, developerTok},
		{"无应用成员关系的 admin", adminApp, adminTok},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := apps[tc.appName]
			binding := *app.Takeover
			appPath := "/api/v1/applications/" + app.ID
			result := requireEnvelope(t, doRequest(t, server, http.MethodPost, appPath+"/graduate", tc.token, nil), http.StatusOK, 0)
			var graduated model.Application
			if err := json.Unmarshal(result.Data, &graduated); err != nil {
				t.Fatal(err)
			}
			if graduated.Takeover != nil || graduated.GitOps == nil || !graduated.GitOps.Equal(model.GitOpsBinding{
				EnvironmentID: binding.EnvironmentID, Namespace: binding.Namespace, ArgoCDApplication: binding.ArgoCDApplication,
				Project: binding.Project, RepoURL: binding.RepoURL, Revision: binding.Revision, ChartPath: binding.ChartPath, ValuesPath: binding.ValuesPath,
			}) {
				t.Fatalf("毕业应完整迁移原绑定: %+v", graduated.GitOps)
			}
			var item model.TakeoverItem
			if err := testDB.Take(&item, "task_id = ? AND application_id = ?", taskID, app.ID).Error; err != nil || item.GraduatedAt == nil {
				t.Fatalf("缺少原登记的毕业留痕: %v", err)
			}
			waitDeploymentEvent(t, app.ID, model.TopicTakeoverGraduated)
			var records int64
			if err := testDB.Model(&model.DeploymentRecord{}).Where("application_id = ?", app.ID).Count(&records).Error; err != nil || records != 0 {
				t.Fatalf("手动毕业不得生成发布记录: count=%d err=%v", records, err)
			}
			if fx.argo.AutoSyncEnabled(binding.ArgoCDApplication) {
				t.Fatal("手动毕业只转移归属，不应开启自动同步")
			}
		})
	}
	if creates, puts, patches := fx.argo.writeCounts(); creates != 2 || puts != 0 || patches != 0 || fx.argo.SyncCount() != 0 {
		t.Fatalf("手动毕业不应写入 ArgoCD: create=%d put=%d patch=%d sync=%d", creates, puts, patches, fx.argo.SyncCount())
	}
	preview := readApplicationDeletionPreview(t, fx, ownerID)
	argoName := apps[ownerApp].Takeover.ArgoCDApplication
	if preview.CleanupGitFiles || preview.InProgress || len(preview.Items) != 0 || preview.Confirmation != "" {
		t.Fatalf("毕业快照不得生成外部删除清单: %+v", preview)
	}
	assertReadOnlyTakeover(t, fx)
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, path, adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, path, adminTok, nil), http.StatusNotFound, 40401)
	if !fx.argo.Has(argoName) || !fx.argo.Has(apps[adminApp].Takeover.ArgoCDApplication) ||
		!maps.Equal(beforeGit, fx.gl.Files()) || !reflect.DeepEqual(beforeWorkloads, fx.k8s.snapshot()) {
		t.Fatal("手动毕业后只软删平台登记，保留全部 Argo 对象、Git 与工作负载")
	}
}

func TestTakeoverDeploymentGraduationLifecycle(t *testing.T) {
	const (
		name     = "lifecycle-auto-app"
		other    = "lifecycle-registered-app"
		env      = "tk-lifecycle-auto"
		ns       = "kr-local"
		repo     = "harbor.example.com:8443/dist/lifecycle-auto-app"
		oldImage = repo + ":v1.0.0"
		newTag   = "v2.0.0"
		newImage = repo + ":" + newTag
	)
	token := model.NewUUID()
	server := newTestServer(t, withDeployGitOpsServices(), withWebhookToken(token),
		withDeploySvcHook(func(svc *service.DeploymentService) { svc.SetPollingGate(func() bool { return false }) }))
	fx := newTakeoverFixtureForServer(t, server, env, "ok",
		tkJavaApp(name, ns, oldImage), tkJavaApp(other, ns, "harbor.example.com:8443/dist/lifecycle-registered-app:v1.0.0"))
	taskID, apps := registerLifecycleTakeover(t, fx, name, other)
	app := apps[name]
	bound := *app.Takeover
	bindLifecycleRegistry(t, fx, app.ID)
	argoName := bound.ArgoCDApplication
	originalArgo := fx.argo.Manifest(argoName)
	fx.argo.setObservation(t, argoName, "Healthy", "Synced", oldImage)

	created := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", adminTok, map[string]any{
		"application_id": app.ID, "environment_id": fx.envID, "image_tag": newTag,
	}), http.StatusCreated, 0)
	var accepted model.DeploymentRecord
	if err := json.Unmarshal(created.Data, &accepted); err != nil || accepted.ID == "" {
		t.Fatalf("无效的发布受理响应: %v", err)
	}
	cleanupDeploymentRecord(t, accepted.ID)
	applied := waitDeploymentApplied(t, accepted.ID)
	if applied.Target == nil || applied.Target.ArgoUID != originalArgo["metadata"].(map[string]any)["uid"] ||
		applied.Target.RepoURL != bound.RepoURL || applied.Target.Namespace != ns || applied.ArgoCDApplicationName != argoName {
		t.Fatalf("发布未复用原接管目标: %+v", applied.Target)
	}
	manifest := fx.argo.Manifest(argoName)
	// S5 纯 GitOps：部署优先提交 Git values.yaml，不再向 ArgoCD 写入 image.tag 参数覆盖
	if !fx.argo.AutoSyncEnabled(argoName) || argocd.HelmParameterValue(manifest, "image.tag") != "" ||
		argocd.HelmParameterValue(manifest, argocd.ImagePullSecretParamKeyAt(1)) != "unideploy-regcred-"+name {
		t.Fatal("发布未启用自动同步、残留 image.tag 覆盖或未注入拉取凭证")
	}
	if committed := fx.gl.Files()[bound.ValuesPath]; !strings.Contains(committed, "tag: "+newTag) {
		t.Fatalf("S5 纯 GitOps 应将新 tag=%s 写入 Git values.yaml，实际:\n%s", newTag, committed)
	}
	if argocd.HelmParameterValue(manifest, argocd.ImagePullSecretParamKey) != "" {
		t.Fatal("平台拉取凭证不得顶替 values 原有第一项 imagePullSecrets[0]")
	}
	if creates, puts, patches := fx.argo.writeCounts(); creates != 2 || puts != 0 || patches != 1 {
		t.Fatalf("应复用原 Argo 对象且仅 PATCH 一次: create=%d put=%d patch=%d", creates, puts, patches)
	}
	secret := fx.k8s.pullSecret(ns, "unideploy-regcred-"+name)
	if secret == nil || secret.Type != corev1.SecretTypeDockerConfigJson || !json.Valid(secret.Data[corev1.DockerConfigJsonKey]) {
		t.Fatal("未向原工作负载命名空间下发拉取凭证")
	}
	sendWebhook := func() {
		t.Helper()
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"type": "ApplicationStatusChanged",
			"application": map[string]any{
				"metadata": map[string]any{"name": argoName},
				"status":   map[string]any{"health": map[string]any{"status": "Healthy"}},
			},
		}, token)
		requireEnvelope(t, doRawRequest(t, server, req), http.StatusOK, 0)
	}
	loadApp := func() model.Application {
		t.Helper()
		var current model.Application
		if err := testDB.Take(&current, "id = ?", app.ID).Error; err != nil {
			t.Fatalf("读取应用归属: %v", err)
		}
		return current
	}
	sendWebhook()
	if rec := deploymentStatusByID(t, accepted.ID); rec.Status != model.DeploymentStatusRunning || rec.FinishedAt != nil {
		t.Fatalf("旧镜像仍为 Healthy/Synced，不应完成发布: %s", rec.Status)
	}
	if current := loadApp(); current.Takeover == nil || !current.Takeover.Equal(bound) || current.GitOps != nil {
		t.Fatal("观察到旧镜像时不得迁移应用归属")
	}

	mutateFakeDeployment(t, fx.k8s, name, func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = newImage })
	fx.argo.setObservation(t, argoName, "Healthy", "Synced", newImage)
	sendWebhook()
	if rec := deploymentStatusByID(t, accepted.ID); rec.Status != model.DeploymentStatusSuccess || rec.FinishedAt == nil {
		t.Fatalf("目标镜像已确认，应完成发布: %s", rec.Status)
	}
	graduated := loadApp()
	if graduated.Takeover != nil || graduated.GitOps == nil || !graduated.GitOps.Equal(model.GitOpsBinding{
		EnvironmentID: bound.EnvironmentID, Namespace: bound.Namespace, Project: bound.Project, ArgoCDApplication: argoName,
		RepoURL: bound.RepoURL, Revision: bound.Revision, ChartPath: bound.ChartPath, ValuesPath: bound.ValuesPath,
	}) {
		t.Fatalf("成功发布后应按原位置毕业: %+v", graduated.GitOps)
	}
	sendWebhook()
	waitDeploymentEvent(t, accepted.ID, model.TopicDeploymentSucceeded)
	waitDeploymentEvent(t, app.ID, model.TopicTakeoverGraduated)

	history := deploymentStatusByID(t, accepted.ID)
	assertRollbackRequiresOriginalUID(t, server, adminTok, history, func(uid string) {
		fx.argo.mu.Lock()
		defer fx.argo.mu.Unlock()
		fx.argo.apps[argoName].manifest["metadata"].(map[string]any)["uid"] = uid
	}, func() int {
		gitWrites, _ := fx.gl.readbackRequests()
		argoWrites, _ := fx.argo.readbackRequests()
		return gitWrites + argoWrites
	})
	const laterTag = "v3.0.0"
	later := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", adminTok, map[string]any{
		"application_id": app.ID, "environment_id": fx.envID, "image_tag": laterTag,
	}), http.StatusCreated, 0)
	var laterRecord model.DeploymentRecord
	if err := json.Unmarshal(later.Data, &laterRecord); err != nil || laterRecord.ID == "" {
		t.Fatalf("无效的后续发布受理响应: %v", err)
	}
	cleanupDeploymentRecord(t, laterRecord.ID)
	waitDeploymentApplied(t, laterRecord.ID)
	mutateFakeDeployment(t, fx.k8s, name, func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = repo + ":" + laterTag })
	fx.argo.setObservation(t, argoName, "Healthy", "Synced", repo+":"+laterTag)
	sendWebhook()
	if rec := deploymentStatusByID(t, laterRecord.ID); rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("后续发布应成功: %s", rec.Status)
	}
	rolled := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+history.ID+"/rollback", adminTok,
		map[string]any{"reason": "回滚已毕业应用到原对象上的已知镜像"}), http.StatusCreated, 0)
	var rollback model.DeploymentRecord
	if err := json.Unmarshal(rolled.Data, &rollback); err != nil || rollback.ID == "" {
		t.Fatalf("无效的回滚受理响应: %v", err)
	}
	cleanupDeploymentRecord(t, rollback.ID)
	rec := waitDeploymentApplied(t, rollback.ID)
	live := fx.argo.Manifest(argoName)
	if rec.Target == nil || rec.Target.ArgoUID != history.Target.ArgoUID || live["metadata"].(map[string]any)["uid"] != history.Target.ArgoUID ||
		argocd.HelmParameterValue(live, "image.tag") != "" || !strings.Contains(fx.gl.Files()[bound.ValuesPath], "tag: "+newTag) {
		t.Fatal("已毕业应用必须以纯 GitOps 回滚原 UID 上的镜像")
	}
	mutateFakeDeployment(t, fx.k8s, name, func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = newImage })
	fx.argo.setObservation(t, argoName, "Healthy", "Synced", newImage)
	sendWebhook()
	if rec := deploymentStatusByID(t, rollback.ID); rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("原对象镜像确认后，已毕业应用回滚应成功: %s", rec.Status)
	}

	beforeTask := getTaskView(t, server, taskID)
	beforeGit, beforeWorkloads := fx.gl.Files(), fx.k8s.snapshot()
	assertReadOnlyTakeover(t, fx)
	if w := doRequest(t, server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("废弃的整批回滚路由应已下线(404)，实际 %d", w.Code)
	}
	if !reflect.DeepEqual(beforeTask, getTaskView(t, server, taskID)) {
		t.Fatal("暂停整批外部回滚后，毕业项和仍登记项都应保持原状")
	}
	preview := readApplicationDeletionPreview(t, fx, app.ID)
	if preview.CleanupGitFiles || preview.InProgress || len(preview.Items) != 0 || preview.Confirmation != "" {
		t.Fatalf("成功发布及毕业不应生成外部删除清单: %+v", preview)
	}
	appPath := "/api/v1/applications/" + app.ID
	requireEnvelope(t, doRequest(t, server, http.MethodDelete, appPath, adminTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, appPath, adminTok, nil), http.StatusNotFound, 40401)
	if !fx.argo.Has(argoName) || !fx.argo.Has(apps[other].Takeover.ArgoCDApplication) ||
		!maps.Equal(beforeGit, fx.gl.Files()) || !reflect.DeepEqual(beforeWorkloads, fx.k8s.snapshot()) {
		t.Fatal("软删毕业应用应保留全部 Argo 对象、Git 文件和工作负载")
	}
	if rec := deploymentStatusByID(t, accepted.ID); rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("软删应用后应保留成功发布历史: %s", rec.Status)
	}
}
