package integration

import (
	"context"
	"net/http"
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

	// 回滚：只删 ArgoCD Application 与 Git 文件，集群 Deployment 保留
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil), http.StatusOK, 0)
	after := getTaskView(t, fx.server, taskID)

	office := after.Items[itemByName(t, after, "office-bpm")]
	if office.Status != "rolled_back" || office.Error != "" {
		t.Fatalf("office-bpm 应 rolled_back: %+v", office)
	}
	skipped := after.Items[itemByName(t, after, "already-managed-app")]
	if skipped.Status != "skipped" {
		t.Fatalf("skipped 项不应被回滚: %+v", skipped)
	}

	if fx.argo.Has("office-bpm-tk-task-rollback") {
		t.Fatal("回滚后 ArgoCD Application 应删除")
	}
	if fx.argo.deleteCount != 1 {
		t.Fatalf("回滚应删除 1 个 Application，实际 %d", fx.argo.deleteCount)
	}
	for path := range fx.gl.Files() {
		if strings.HasPrefix(path, "apps/"+fx.envName+"/office-bpm/") {
			t.Fatalf("回滚后模板仓三件套应删除，仍存在 %s", path)
		}
	}
	deps := fx.k8s.snapshot()
	if len(deps) != 2 {
		t.Fatalf("回滚不应删除集群 Deployment，数量 %d", len(deps))
	}
	for _, d := range deps {
		if d.Name == "office-bpm" &&
			(d.Spec.Replicas == nil || *d.Spec.Replicas != 2 ||
				d.Spec.Template.Spec.Containers[0].Image != "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0") {
			t.Fatalf("集群 Deployment 应原样保留: %+v", d)
		}
	}
}

// TestTakeoverTaskRollbackArgoHidden403 ArgoCD 对不存在的应用返回隐藏存在性的 403
// （而非 404）时，回滚应通过项目级存在性判定确认"已被外部清理"并继续清理 Git 与登记状态
func TestTakeoverTaskRollbackArgoHidden403(t *testing.T) {
	fx := newTakeoverFixtureWithMode(t, "tk-rollback-403", "hide403",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)
	if view.Items[itemByName(t, view, "office-bpm")].Status != "success" {
		t.Fatalf("接管应成功: %+v", view.Items)
	}

	// 模拟 Application 已被平台外部删除（如人工在 ArgoCD UI 清理）
	fx.argo.mu.Lock()
	delete(fx.argo.apps, "office-bpm-"+fx.envName)
	fx.argo.mu.Unlock()

	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil), http.StatusOK, 0)
	after := getTaskView(t, fx.server, taskID)
	office := after.Items[itemByName(t, after, "office-bpm")]
	if after.Task.Status != "success" || office.Status != "rolled_back" || office.Error != "" {
		t.Fatalf("403 隐藏存在性场景回滚应成功: task=%s item=%+v", after.Task.Status, office)
	}
	for path := range fx.gl.Files() {
		if strings.HasPrefix(path, "apps/"+fx.envName+"/office-bpm/") {
			t.Fatalf("回滚后模板仓三件套应删除，仍存在 %s", path)
		}
	}
	var app model.Application
	if err := testDB.Where("name = ?", "office-bpm").First(&app).Error; err != nil {
		t.Fatalf("接管登记应用应存在: %v", err)
	}
	if app.Takeover == nil || app.Takeover.Status != model.TakeoverBindingStatusRolledBack {
		t.Fatalf("登记状态应 rolled_back: %+v", app.Takeover)
	}
}

// TestTakeoverListNoStaleWriteSideEffect 读路径无写副作用（spec 4.16）：
// stale syncing 明细不再被 ListTasks/GetTask 隐式写收敛，仅 leader 周期扫描
// RecoverStaleItemSync（测试直接调 service 方法模拟）将其收敛为 failed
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
	markStaleSyncing := func() {
		t.Helper()
		res := testDB.Model(&model.TakeoverItem{}).
			Where("id = ?", itemID).
			Updates(map[string]any{
				"sync_status": "syncing", "sync_error": "",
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

	markStaleSyncing()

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
		if err := tkSvc.RecoverStaleItemSync(context.Background()); err != nil {
			t.Fatalf("leader 扫描 RecoverStaleItemSync 失败: %v", err)
		}
		if got := readItemSyncStatus(); got != "failed" {
			t.Fatalf("leader 扫描后 stale 明细应收敛 failed: %s", got)
		}
	})
}

// TestDeleteRegisteredTakeoverCleanup registered 接管应用勾选清理删除：
// 退出接管（删绑定 ArgoCD/模板仓文件、item 置 rolled_back）后软删应用
func TestDeleteRegisteredTakeoverCleanup(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-del-clean",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	waitTaskDone(t, fx.server, taskID)

	var app model.Application
	if err := testDB.Where("name = ?", "office-bpm").First(&app).Error; err != nil {
		t.Fatalf("读取接管应用失败: %v", err)
	}
	requireEnvelope(t, doRequest(t, fx.server, http.MethodDelete, "/api/v1/applications/"+app.ID, adminTok,
		map[string]any{"cleanup_argo": true}), http.StatusOK, 0)

	if fx.argo.Has("office-bpm-tk-del-clean") {
		t.Fatal("cleanup=true 应删除绑定 ArgoCD Application")
	}
	for path := range fx.gl.Files() {
		if strings.HasPrefix(path, "apps/"+fx.envName+"/office-bpm/") {
			t.Fatalf("cleanup=true 应删除模板仓接管文件，仍存在 %s", path)
		}
	}
	after := getTaskView(t, fx.server, taskID)
	item := after.Items[itemByName(t, after, "office-bpm")]
	if item.Status != "rolled_back" {
		t.Fatalf("删除后 item 应置 rolled_back 保批次留痕: %+v", item)
	}
	w := doRequest(t, fx.server, http.MethodDelete, "/api/v1/applications/"+app.ID, adminTok,
		map[string]any{"cleanup_argo": true})
	if w.Code == http.StatusOK {
		t.Fatalf("应用已删不应重复删除成功: %s", w.Body.String())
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

// TestRollbackTaskSkipsGraduated 整批回滚跳过已毕业项：
// 毕业应用的 ArgoCD/模板仓资源归应用生命周期管理，批量回滚不得触碰
func TestRollbackTaskSkipsGraduated(t *testing.T) {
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
	if err := testDB.Model(&model.TakeoverItem{}).Where("task_id = ?", taskID).
		Update("graduated_at", time.Now()).Error; err != nil {
		t.Fatalf("标记毕业失败: %v", err)
	}

	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/tasks/"+taskID+"/rollback", adminTok, nil), http.StatusOK, 0)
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
