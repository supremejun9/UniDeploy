package integration

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	if fx.argo.syncCount != 0 {
		t.Fatalf("接管不应触发 ArgoCD Sync: %d", fx.argo.syncCount)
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
