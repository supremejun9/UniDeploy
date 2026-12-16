package integration

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// 任务进度查询、重试、回滚 API 集成测试。

func TestTakeoverTaskGuards(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-task-guard",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	var taskID string

	t.Run("查询不存在的任务返回错误", func(t *testing.T) {
		w := doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/tasks/00000000-0000-0000-0000-00000000dead", adminTok, nil)
		if w.Code == http.StatusOK {
			t.Fatalf("不存在的任务不应返回 200: %s", w.Body.String())
		}
	})

	t.Run("任务列表包含创建的任务", func(t *testing.T) {
		taskID = postExecute(t, fx, []string{"office-bpm"}, false)
		waitTaskDone(t, fx.server, taskID)
		env := requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/tasks?page=1&page_size=50", adminTok, nil), http.StatusOK, 0)
		if !strings.Contains(string(env.Data), `"items"`) || !strings.Contains(string(env.Data), `"total"`) {
			t.Fatalf("任务列表应使用统一分页信封(items/total): %s", env.Data)
		}
		if !strings.Contains(string(env.Data), taskID) {
			t.Fatalf("任务列表应包含 %s: %s", taskID, env.Data)
		}
	})

	t.Run("无失败项时重试返回错误", func(t *testing.T) {
		if taskID == "" {
			t.Fatal("前置接管任务未创建")
		}
		w := doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/retry", adminTok, nil)
		if w.Code == http.StatusOK {
			t.Fatalf("无失败项不应重试成功: %s", w.Body.String())
		}
	})

	t.Run("成功接管后禁止重复接管", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/execute", adminTok, map[string]any{
			"env_id": fx.envID, "deployments": []string{"office-bpm"},
		}), http.StatusConflict, 40901)
	})
}

func TestTakeoverTaskRetryFailedItems(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-task-retry",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	// 第一轮：GitLab 401 → item failed（无任何写入残留）
	fx.gl.SetFailAuth(true)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)
	if view.Task.Status != "failed" {
		t.Fatalf("401 场景任务应 failed: %s", view.Task.Status)
	}

	// 恢复 GitLab 后重试失败应用
	fx.gl.SetFailAuth(false)
	env := requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/retry", adminTok, nil), http.StatusOK, 0)
	if !strings.Contains(string(env.Data), `"status":"running"`) {
		t.Fatalf("重试后任务应回到 running: %s", env.Data)
	}
	view = waitTaskDone(t, fx.server, taskID)
	if view.Task.Status != "success" || view.Task.Completed != 1 {
		t.Fatalf("重试后任务应 success: status=%s completed=%d", view.Task.Status, view.Task.Completed)
	}
	item := view.Items[itemByName(t, view, "office-bpm")]
	if item.Status != "success" {
		t.Fatalf("重试后 item 应 success: %+v", item)
	}
	if !fx.argo.Has("office-bpm-tk-task-retry") {
		t.Fatal("重试后 ArgoCD Application 应已创建")
	}
}

func TestTakeoverTaskRollback(t *testing.T) {
	// already-managed-app：instance 标签 → 执行中被跳过，不参与回滚
	managed := tkDeployment("already-managed-app", "kr-local", "harbor.example.com:8443/dist/already-managed:1.0.0", func(d *appsv1.Deployment) {
		d.Labels["app.kubernetes.io/instance"] = "already-managed-app"
		d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "already-managed-app"}}
		d.Spec.Template.Labels = map[string]string{"app": "already-managed-app"}
	})
	fx := newTakeoverFixture(t, "tk-task-rollback",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
		managed,
	)

	taskID := postExecute(t, fx, []string{"office-bpm", "already-managed-app"}, false)
	view := waitTaskDone(t, fx.server, taskID)
	if view.Items[itemByName(t, view, "office-bpm")].Status != "success" {
		t.Fatalf("接管应成功: %+v", view.Items)
	}

	beforeFiles, beforeWorkloads := fx.gl.Files(), fx.k8s.snapshot()
	assertReadOnlyTakeover(t, fx)
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil), http.StatusConflict, 40901)
	after := getTaskView(t, fx.server, taskID)
	if !reflect.DeepEqual(after, view) || !fx.argo.Has("office-bpm-tk-task-rollback") ||
		!maps.Equal(beforeFiles, fx.gl.Files()) || !reflect.DeepEqual(beforeWorkloads, fx.k8s.snapshot()) {
		t.Fatal("整批外部回滚被暂停，任务、Git、ArgoCD 和工作负载都应保持原样")
	}
}

func assertReadOnlyTakeover(t *testing.T, fx *takeoverFixture) {
	t.Helper()
	gitWrites, _ := fx.gl.readbackRequests()
	argoWrites, _ := fx.argo.readbackRequests()
	t.Cleanup(func() {
		gotGit, _ := fx.gl.readbackRequests()
		gotArgo, _ := fx.argo.readbackRequests()
		if gotGit != gitWrites || gotArgo != argoWrites {
			t.Errorf("外部核验不得发写请求：GitLab %d→%d，ArgoCD %d→%d", gitWrites, gotGit, argoWrites, gotArgo)
		}
	})
}

func loadCleanupItem(t *testing.T, id string) model.TakeoverItem {
	t.Helper()
	var item model.TakeoverItem
	if err := testDB.Take(&item, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	return item
}

func seedCleanupReceipt(t *testing.T, fx *takeoverFixture, itemID, state string) model.TakeoverItem {
	t.Helper()
	item := loadCleanupItem(t, itemID)
	files := map[string]string{}
	dir := strings.TrimSuffix(item.ValuesPath, "values.yaml")
	fx.gl.mu.Lock()
	for _, file := range []string{"values.yaml", "Chart.yaml", "meta.yaml"} {
		files[dir+file] = fx.gl.versions[dir+file]
	}
	fx.gl.mu.Unlock()
	for path, version := range files {
		if version == "" {
			t.Fatalf("测试缺少原文件快照：%s", path)
		}
	}
	item.CleanupTarget = &model.TakeoverCleanupTarget{
		Binding: repository.TakeoverItemBinding(&item), ArgoUID: item.ArgoUID, ArgoURL: item.ArgoURL, FileVersions: files,
	}
	item.CleanupArgoDeleteState = state
	if err := testDB.Model(&item).Select("CleanupTarget", "CleanupArgoDeleteState").Updates(&item).Error; err != nil {
		t.Fatal(err)
	}
	return item
}

const cleanupTestHead = "fakesha-cleanup-head"

func simulateCompletedGitCleanup(fx *takeoverFixture, item model.TakeoverItem) {
	fx.gl.mu.Lock()
	defer fx.gl.mu.Unlock()
	for file := range item.CleanupTarget.FileVersions {
		delete(fx.gl.files, file)
		delete(fx.gl.versions, file)
	}
	fx.gl.readbackHead = cleanupTestHead
}

func confirmCleanupRequest(t *testing.T, fx *takeoverFixture, itemID string, status, code int) {
	t.Helper()
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/items/"+itemID+"/confirm-cleanup", adminTok,
		map[string]any{"reason": "原 Git 分支和原 ArgoCD 对象清理核验"}), status, code)
}

func TestTakeoverCleanupRetainsUnverifiedTargets(t *testing.T) {
	for _, scenario := range []string{"no-dispatch", "changed-uid", "changed-project", "hidden-403", "missing-commit", "head-moved", "file-on-later-page"} {
		t.Run(scenario, func(t *testing.T) {
			fx := newTakeoverFixture(t, "tk-"+scenario, tkJavaApp("office-bpm", "kr-local", "harbor.example.com/dist/office-bpm:1.0.0"))
			taskID, apps := registerLifecycleTakeover(t, fx, "office-bpm")
			state := model.TakeoverArgoDeleteSent
			if scenario == "no-dispatch" {
				state = ""
			}
			item := seedCleanupReceipt(t, fx, getTaskView(t, fx.server, taskID).Items[0].ID, state)
			simulateCompletedGitCleanup(fx, item)
			var wantReads []string
			fx.argo.mu.Lock()
			switch scenario {
			case "changed-uid":
				fx.argo.apps[item.ArgoCDAppName].manifest["metadata"].(map[string]any)["uid"] = "replacement-uid"
				wantReads = []string{item.ArgoProject}
			case "changed-project":
				fx.argo.apps[item.ArgoCDAppName].manifest["spec"].(map[string]any)["project"] = "different-project"
				wantReads = []string{item.ArgoProject, ""}
			case "hidden-403":
				fx.argo.mode = "hide403"
				delete(fx.argo.apps, item.ArgoCDAppName)
				wantReads = []string{item.ArgoProject, ""}
			default:
				delete(fx.argo.apps, item.ArgoCDAppName)
			}
			fx.argo.mu.Unlock()
			fx.gl.mu.Lock()
			switch scenario {
			case "missing-commit":
				delete(fx.gl.committedSHAs, item.GitCommitSHA)
			case "head-moved":
				fx.gl.branchHeads = []string{cleanupTestHead, "newer-head"}
			case "file-on-later-page":
				fx.gl.treePageSize = 1
			}
			fx.gl.mu.Unlock()
			if scenario == "file-on-later-page" {
				fx.gl.seed(strings.TrimSuffix(item.ValuesPath, "values.yaml")+"README", "unrelated")
				fx.gl.seed(item.ValuesPath, "replacement values")
			}

			assertReadOnlyTakeover(t, fx)
			_, beforeReads := fx.argo.readbackRequests()
			before := getTaskView(t, fx.server, taskID)
			files := fx.gl.Files()
			confirmCleanupRequest(t, fx, item.ID, http.StatusConflict, 40901)
			_, afterReads := fx.argo.readbackRequests()
			if !slices.Equal(afterReads[len(beforeReads):], wantReads) {
				t.Fatalf("ArgoCD 限项目和不限项目读取不符：%v", afterReads[len(beforeReads):])
			}
			if scenario == "file-on-later-page" {
				_, queries := fx.gl.readbackRequests()
				if !slices.ContainsFunc(queries, func(q string) bool {
					return strings.Contains(q, "page=2&path=apps%2Ftk-file-on-later-page%2Foffice-bpm&")
				}) {
					t.Fatalf("未读到目标目录第二页：%v", queries)
				}
			}
			var app model.Application
			if err := testDB.Take(&app, "id = ?", apps["office-bpm"].ID).Error; err != nil {
				t.Fatal(err)
			}
			got := loadCleanupItem(t, item.ID)
			var audits int64
			if err := testDB.Model(&model.AuditLog{}).Where("action = ? AND resource_id = ?", model.AuditTakeoverConfirmCleanup, item.ID).Count(&audits).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, getTaskView(t, fx.server, taskID)) || !maps.Equal(files, fx.gl.Files()) ||
				got.CleanupArgoDeleteState != state || !reflect.DeepEqual(got.CleanupTarget, item.CleanupTarget) ||
				app.Takeover == nil || !app.Takeover.Equal(item.CleanupTarget.Binding) || audits != 0 {
				t.Fatal("核验失败必须保留原任务、快照和应用绑定，且不写成功审计")
			}
		})
	}
}

func simulateCompletedArgoCleanup(fx *takeoverFixture, item model.TakeoverItem) {
	fx.argo.mu.Lock()
	defer fx.argo.mu.Unlock()
	delete(fx.argo.apps, item.ArgoCDAppName)
}

// TestTakeoverListNoStaleWriteSideEffect 读路径无写副作用（spec 4.16）：
// 只有 leader 扫描可收敛过期同步；缺少发送证据的旧记录不能自动重试。
func TestTakeoverListNoStaleWriteSideEffect(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-task-stale",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)
	itemID := view.Items[itemByName(t, view, "office-bpm")].ID
	if itemID == "" {
		t.Fatalf("接管明细缺少 id: %+v", view.Items)
	}

	// 构造 stale syncing 明细：同步进程 6 分钟 deadline，超 10 分钟未更新即进程中断
	markStaleSyncing := func(requestID string, dispatchedAt *time.Time) {
		t.Helper()
		res := testDB.Model(&model.TakeoverItem{}).
			Where("id = ?", itemID).
			Updates(map[string]any{
				"sync_status": "syncing", "sync_error": "",
				"sync_request_id": requestID, "sync_dispatched_at": dispatchedAt,
				"updated_at": time.Now().Add(-11 * time.Minute),
			})
		if res.Error != nil || res.RowsAffected != 1 {
			t.Fatalf("构造 stale syncing 明细失败: rows=%d err=%v", res.RowsAffected, res.Error)
		}
	}
	readItemSyncStatus := func() string {
		t.Helper()
		var got string
		if err := testDB.Model(&model.TakeoverItem{}).
			Select("sync_status").Where("id = ?", itemID).
			Scan(&got).Error; err != nil {
			t.Fatalf("读取明细 sync_status 失败: %v", err)
		}
		return got
	}

	markStaleSyncing("", nil)

	t.Run("ListTasks 无写副作用", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/tasks?page=1&page_size=50", adminTok, nil), http.StatusOK, 0)
		if got := readItemSyncStatus(); got != "syncing" {
			t.Fatalf("任务列表读后 stale 明细状态不应被写，仍应 syncing: %s", got)
		}
	})

	t.Run("GetTask 无写副作用", func(t *testing.T) {
		after := getTaskView(t, fx.server, taskID)
		item := after.Items[itemByName(t, after, "office-bpm")]
		if item.SyncStatus != "syncing" {
			t.Fatalf("任务详情读后 stale 明细状态不应被写，仍应 syncing: %+v", item)
		}
		if got := readItemSyncStatus(); got != "syncing" {
			t.Fatalf("任务详情读后 stale 明细状态不应被写，仍应 syncing: %s", got)
		}
	})

	t.Run("leader 扫描收敛 stale 明细", func(t *testing.T) {
		tkSvc := service.NewTakeoverService(
			repository.NewEnvironmentRepository(testDB),
			repository.NewGitLabRepoRepository(testDB),
			repository.NewTakeoverRepository(testDB),
		)
		at := time.Now().Add(-11 * time.Minute)
		for _, tc := range []struct {
			name, request, want string
			dispatched          *time.Time
		}{
			{"旧协议", "", model.TakeoverSyncUnknown, nil},
			{"新协议未发送", model.NewUUID(), model.TakeoverSyncFailed, nil},
			{"新协议已发送", model.NewUUID(), model.TakeoverSyncUnknown, &at},
		} {
			t.Run(tc.name, func(t *testing.T) {
				markStaleSyncing(tc.request, tc.dispatched)
				if err := tkSvc.RecoverStaleItemSync(context.Background()); err != nil {
					t.Fatal(err)
				}
				if got := readItemSyncStatus(); got != tc.want || fx.argo.SyncCount() != 0 {
					t.Fatalf("want %s without resending, got %s (POSTs=%d)", tc.want, got, fx.argo.SyncCount())
				}
			})
		}
	})
}

func TestTakeoverSyncTimeoutProbesOnlyMatchingRequest(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-sync-unknown",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	item := waitTaskDone(t, fx.server, taskID).Items[0]
	fx.argo.mu.Lock()
	fx.argo.syncUncertain = true
	fx.argo.apps[item.ArgoCDAppName].operationInfo = []map[string]string{{"name": "unideploy.sync-request", "value": "other-request"}}
	fx.argo.mu.Unlock()

	url := "/api/v1/takeover/items/" + item.ID + "/sync"
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, url, adminTok, nil), http.StatusOK, 0)
	for deadline := time.Now().Add(5 * time.Second); ; {
		view := getTaskView(t, fx.server, taskID)
		if view.Task.SyncStatus == model.TakeoverSyncUnknown && view.Items[0].SyncStatus == model.TakeoverSyncUnknown {
			break
		}
		if view.Items[0].SyncStatus == model.TakeoverSyncDone || time.Now().After(deadline) {
			t.Fatalf("不能将其他操作的成功认作本次结果: %+v", view.Items[0])
		}
		time.Sleep(25 * time.Millisecond)
	}
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, url, adminTok, nil), http.StatusConflict, 40901)
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil), http.StatusConflict, 40901)
	if fx.argo.DeleteCount() != 0 || fx.gl.CommitCount() != 1 {
		t.Fatal("同步结果未确认时不能清理 ArgoCD 或 Git")
	}

	tkSvc := service.NewTakeoverService(repository.NewEnvironmentRepository(testDB), repository.NewGitLabRepoRepository(testDB), repository.NewTakeoverRepository(testDB))
	probe := func(want string) {
		t.Helper()
		if err := testDB.Model(&model.TakeoverItem{}).Where("id = ?", item.ID).UpdateColumn("updated_at", time.Now().Add(-time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
		if err := tkSvc.RecoverStaleItemSync(context.Background()); err != nil {
			t.Fatal(err)
		}
		view := getTaskView(t, fx.server, taskID)
		if view.Task.SyncStatus != want || view.Items[0].SyncStatus != want || fx.argo.SyncCount() != 1 {
			t.Fatalf("want %s without resending: task=%s item=%+v POSTs=%d", want, view.Task.SyncStatus, view.Items[0], fx.argo.SyncCount())
		}
	}
	probe(model.TakeoverSyncUnknown)
	fx.argo.mu.Lock()
	live := fx.argo.apps[item.ArgoCDAppName]
	live.operationInfo = live.pendingInfo
	fx.argo.mu.Unlock()
	probe(model.TakeoverSyncDone)
}

func readApplicationDeletionPreview(t *testing.T, fx *takeoverFixture, id string) service.ApplicationDeletionPreview {
	t.Helper()
	response := requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/applications/"+id+"/managed-argo-apps", adminTok, nil), http.StatusOK, 0)
	var preview service.ApplicationDeletionPreview
	if err := json.Unmarshal(response.Data, &preview); err != nil {
		t.Fatalf("删除清单无效: %s (%v)", response.Data, err)
	}
	return preview
}

func TestDeleteRegisteredTakeoverCleanup(t *testing.T) {
	const name = "office-bpm"
	fx := newTakeoverFixture(t, "tk-del-clean", tkJavaApp(name, "kr-local", "harbor.example.com/dist/office-bpm:v1"))
	taskID, apps := registerLifecycleTakeover(t, fx, name)
	app := apps[name]
	item := seedCleanupReceipt(t, fx, getTaskView(t, fx.server, taskID).Items[0].ID, model.TakeoverArgoDeleteAcknowledged)
	target := model.ApplicationDeletionTarget{EnvironmentID: item.EnvironmentID, TakeoverItemID: item.ID, State: model.ApplicationDeleteDone,
		Target: model.DeploymentTarget{ArgoURL: item.ArgoURL, ArgoUID: item.ArgoUID, Name: item.ArgoCDAppName,
			Project: item.ArgoProject, Namespace: item.Namespace, RepoURL: item.RepoURL, Revision: item.Revision,
			Path: item.ChartPath, ValuesPath: item.ValuesPath, Server: "https://kubernetes.default.svc", ReleaseName: item.AppName}}
	app.DeletionPlan = []model.ApplicationDeletionTarget{target}
	if err := testDB.Model(&app).Select("DeletionPlan").Updates(&app).Error; err != nil {
		t.Fatal(err)
	}
	assertReadOnlyTakeover(t, fx)
	path := "/api/v1/applications/" + app.ID
	preview := readApplicationDeletionPreview(t, fx, app.ID)
	if !preview.InProgress || !preview.CleanupGitFiles || preview.Confirmation == "" || len(preview.Items) != 1 || preview.Items[0].Name != item.ArgoCDAppName {
		t.Fatalf("需核验的原接管清单不符：%+v", preview)
	}
	body := map[string]any{"cleanup_argo": true, "confirmation": preview.Confirmation, "reason": "完成原删除请求"}
	requireEnvelope(t, doRequest(t, fx.server, http.MethodDelete, path, adminTok, nil), http.StatusConflict, 40901)
	requireEnvelope(t, doRequest(t, fx.server, http.MethodDelete, path, adminTok, body), http.StatusConflict, 40901)
	simulateCompletedGitCleanup(fx, item)
	simulateCompletedArgoCleanup(fx, item)
	beforeFiles, beforeWorkloads := fx.gl.Files(), fx.k8s.snapshot()
	_, beforeReads := fx.argo.readbackRequests()
	confirmCleanupRequest(t, fx, item.ID, http.StatusOK, 0)
	confirmCleanupRequest(t, fx, item.ID, http.StatusConflict, 40901)
	audit := waitForAuditLog(t, model.AuditTakeoverConfirmCleanup, item.ID)
	if audit.Detail["original_commit"] != item.GitCommitSHA || audit.Detail["verified_git_head"] != cleanupTestHead ||
		audit.Detail["argo_uid"] != item.ArgoUID || audit.Detail["prior_state"] != model.TakeoverArgoDeleteAcknowledged {
		t.Fatalf("核验审计未保留原目标及验证证据：%+v", audit.Detail)
	}
	got := loadCleanupItem(t, item.ID)
	if got.Status != model.TakeoverStatusRolledBack || got.CleanupArgoDeleteState != model.TakeoverArgoDeleteVerified ||
		!reflect.DeepEqual(got.CleanupTarget, item.CleanupTarget) {
		t.Fatalf("只应收敛原明细：%+v", got)
	}
	ready := readApplicationDeletionPreview(t, fx, app.ID)
	if ready.CleanupGitFiles || !ready.InProgress || ready.Confirmation != preview.Confirmation {
		t.Fatalf("应解除原明细核验阻塞，保留同一删除清单：%+v", ready)
	}
	requireEnvelope(t, doRequest(t, fx.server, http.MethodDelete, path, adminTok, body), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, path, adminTok, nil), http.StatusNotFound, 40401)
	waitForAuditLog(t, model.AuditApplicationResumeDelete, app.ID)
	_, reads := fx.argo.readbackRequests()
	if !slices.Equal(reads[len(beforeReads):], []string{item.ArgoProject, "", item.ArgoProject, ""}) ||
		!maps.Equal(beforeFiles, fx.gl.Files()) || !reflect.DeepEqual(beforeWorkloads, fx.k8s.snapshot()) {
		t.Fatal("单项核验及本地删除须各做限项目和不限项目回读，并保留外部资源")
	}
}

func TestTakeoverCleanupUsesOriginalRepositoryAndDirectory(t *testing.T) {
	const name = "original-repo-app"
	ctx := context.Background()
	fx := newTakeoverFixture(t, "tk-original-repo", tkJavaApp(name, "kr-local", "harbor.example.com:8443/dist/"+name+":v1"))
	taskID, apps := registerLifecycleTakeover(t, fx, name)
	binding := apps[name].Takeover
	if binding == nil || binding.ValuesPath != "apps/"+fx.envName+"/"+name+"/values.yaml" {
		t.Fatalf("登记未落环境目录绑定: %+v", binding)
	}
	gitRepos := repository.NewGitLabRepoRepository(testDB)
	original, err := gitRepos.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil || original.URL != binding.RepoURL {
		t.Fatalf("登记时默认仓未匹配: %v", err)
	}

	other := startFakeGitLab(t)
	next := &model.GitLabRepo{
		ID: "00000000-0000-0000-0000-000000000001", Name: "tk-new-default-templates",
		URL: other.server.URL + "/devops/deploy-templates.git", Purpose: model.GitLabRepoPurposeTemplate,
	}
	if err := gitRepos.Create(ctx, next); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testDB.Unscoped().Delete(next).Error })
	selected, err := gitRepos.FindFirstByPurpose(ctx, model.GitLabRepoPurposeTemplate)
	if err != nil || selected.ID != next.ID {
		t.Fatalf("默认模板仓未实际切换: %v", err)
	}
	if err := testDB.Model(original).UpdateColumn("default_branch", "next").Error; err != nil {
		t.Fatal(err)
	}

	dir := strings.TrimSuffix(binding.ValuesPath, "values.yaml")
	for _, file := range []string{"Chart.yaml", "values.yaml", "meta.yaml"} {
		legacy := "apps/" + name + "/" + file
		fx.gl.seed(legacy, "preserve the legacy directory")
		other.seed(legacy, "preserve the new repository legacy directory")
		other.seed(dir+file, "preserve the new repository environment directory")
	}
	view := getTaskView(t, fx.server, taskID)
	item := seedCleanupReceipt(t, fx, view.Items[itemByName(t, view, name)].ID, model.TakeoverArgoDeleteSent)
	assertReadOnlyTakeover(t, fx)
	simulateCompletedArgoCleanup(fx, item)
	confirmCleanupRequest(t, fx, item.ID, http.StatusConflict, 40901)
	simulateCompletedGitCleanup(fx, item)
	wantOriginal, wantOther := fx.gl.Files(), other.Files()
	confirmCleanupRequest(t, fx, item.ID, http.StatusOK, 0)
	got := loadCleanupItem(t, item.ID)
	if got.Status != model.TakeoverStatusRolledBack || got.CleanupArgoDeleteState != model.TakeoverArgoDeleteVerified {
		t.Fatal("原登记未完成只读核验")
	}
	if !maps.Equal(fx.gl.Files(), wantOriginal) || !maps.Equal(other.Files(), wantOther) {
		t.Fatal("核验必须保留原仓旧目录和新默认仓文件")
	}
	if writes, reads := other.readbackRequests(); writes != 0 || len(reads) != 0 {
		t.Fatal("不得在新默认仓取证或写入")
	}
	_, reads := fx.gl.readbackRequests()
	if !slices.Contains(reads, "/api/v4/projects/41/repository/branches/main") ||
		!slices.Contains(reads, "/api/v4/projects/41/repository/commits/"+item.GitCommitSHA) {
		t.Fatalf("必须读取原仓、原分支及原提交：%v", reads)
	}
}

// TestDeleteRegisteredTakeoverKeepOrphan registered 不勾清理删除：
// 与普通应用同语义软删，ArgoCD/模板仓资源留孤儿（前端弹窗明示）
func TestDeleteRegisteredTakeoverKeepOrphan(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-del-keep",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	waitTaskDone(t, fx.server, taskID)

	var app model.Application
	if err := testDB.Where("name = ?", "office-bpm").First(&app).Error; err != nil {
		t.Fatalf("读取接管应用失败: %v", err)
	}
	requireEnvelope(t, doRequest(t, fx.server, http.MethodDelete, "/api/v1/applications/"+app.ID, adminTok,
		map[string]any{"cleanup_argo": false}), http.StatusOK, 0)

	if !fx.argo.Has("office-bpm-tk-del-keep") {
		t.Fatal("cleanup=false 不应删除 ArgoCD Application")
	}
	found := false
	for path := range fx.gl.Files() {
		if strings.HasPrefix(path, "apps/"+fx.envName+"/office-bpm/") {
			found = true
		}
	}
	if !found {
		t.Fatal("cleanup=false 不应删除模板仓接管文件")
	}
}

func TestTakeoverCleanupRejectsGraduated(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-grad-skip",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	waitTaskDone(t, fx.server, taskID)

	// 模拟毕业（批次 A 执行器结果）：绑定迁 GitOps、清 takeover、item 置 graduated_at
	var app model.Application
	if err := testDB.Where("name = ?", "office-bpm").First(&app).Error; err != nil {
		t.Fatalf("读取接管应用失败: %v", err)
	}
	app.GitOps = &model.GitOpsBinding{
		EnvironmentID:     app.Takeover.EnvironmentID,
		Namespace:         app.Takeover.Namespace,
		RepoURL:           app.Takeover.RepoURL,
		Revision:          app.Takeover.Revision,
		ChartPath:         app.Takeover.ChartPath,
		ValuesPath:        app.Takeover.ValuesPath,
		ArgoCDApplication: app.Takeover.ArgoCDApplication,
	}
	app.Takeover = nil
	if err := testDB.Model(&app).Select("GitOps", "Takeover").Updates(app).Error; err != nil {
		t.Fatalf("模拟毕业失败: %v", err)
	}
	itemID := getTaskView(t, fx.server, taskID).Items[0].ID
	seedCleanupReceipt(t, fx, itemID, model.TakeoverArgoDeleteSent)
	if err := testDB.Model(&model.TakeoverItem{}).Where("id = ?", itemID).
		Update("graduated_at", time.Now()).Error; err != nil {
		t.Fatalf("标记毕业失败: %v", err)
	}

	assertReadOnlyTakeover(t, fx)
	confirmCleanupRequest(t, fx, itemID, http.StatusConflict, 40901)
	after := getTaskView(t, fx.server, taskID)
	item := after.Items[itemByName(t, after, "office-bpm")]
	if item.Status != "success" {
		t.Fatalf("已毕业项应保持 success 不被回滚: %+v", item)
	}
	if !fx.argo.Has("office-bpm-tk-grad-skip") {
		t.Fatal("已毕业应用的 ArgoCD Application 应保留")
	}
	found := false
	for path := range fx.gl.Files() {
		if strings.HasPrefix(path, "apps/"+fx.envName+"/office-bpm/") {
			found = true
		}
	}
	if !found {
		t.Fatal("已毕业应用的模板仓文件应保留")
	}
}
