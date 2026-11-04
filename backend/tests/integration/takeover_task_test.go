package integration

import (
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
		if strings.HasPrefix(path, "apps/office-bpm/") {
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
