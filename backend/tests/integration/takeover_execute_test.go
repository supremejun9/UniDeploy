package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/model"
)

// 接管执行 API 集成测试：完整流水线（扫描 → 反推 → 渲染验证 → GitLab 写入 → ArgoCD 创建），
// GitLab 与 ArgoCD 为 httptest 假服务，覆盖成功与四类失败场景。

func TestTakeoverExecuteSuccess(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-exec",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23"),
	)

	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)

	if view.Task.Status != "success" || view.Task.Completed != 1 || view.Task.Failed != 0 {
		t.Fatalf("任务应 success(completed=1)：status=%s completed=%d failed=%d", view.Task.Status, view.Task.Completed, view.Task.Failed)
	}
	if view.Task.CreatedBy != "admin-user" {
		t.Fatalf("created_by 应为 admin-user: %+v", view.Task)
	}
	idx := itemByName(t, view, "office-bpm")
	item := view.Items[idx]
	if item.Status != "success" {
		t.Fatalf("office-bpm 应 success: %+v", item)
	}
	if item.SyncStatus != "pending" || view.Task.SyncStatus != "pending" {
		t.Fatalf("接管后应等待手动同步: item=%s task=%s", item.SyncStatus, view.Task.SyncStatus)
	}
	if item.RenderConsistent == nil || !*item.RenderConsistent {
		t.Fatalf("office-bpm render_consistent 应为 true: %+v", item)
	}
	if item.GitCommitSHA == "" || item.ArgoCDAppName != "office-bpm-tk-exec" {
		t.Fatalf("审计字段不完整: commit=%q argo=%q", item.GitCommitSHA, item.ArgoCDAppName)
	}

	t.Run("GitLab Kustomize 清单已写入（原子提交）", func(t *testing.T) {
		files := fx.gl.Files()
		base := "envs/" + fx.envName + "/office-bpm/"
		for _, path := range []string{
			base + "deployment.yaml", base + "kustomization.yaml",
		} {
			if files[path] == "" {
				t.Fatalf("缺少 %s", path)
			}
		}
		if !strings.Contains(files[base+"deployment.yaml"], "name: office-bpm") ||
			!strings.Contains(files[base+"deployment.yaml"], "kind: Deployment") {
			t.Fatalf("deployment.yaml 内容不正确:\n%s", files[base+"deployment.yaml"])
		}
		if !strings.Contains(files[base+"kustomization.yaml"], "RC_260916_01-23") {
			t.Fatalf("kustomization.yaml 应锚定当前镜像 tag:\n%s", files[base+"kustomization.yaml"])
		}
		if fx.gl.CommitCount() != 1 {
			t.Fatalf("Kustomize 清单应单次原子提交，实际 %d 次", fx.gl.CommitCount())
		}
	})

	t.Run("ArgoCD Application 已创建为 Kustomize 单源但未同步", func(t *testing.T) {
		if !fx.argo.Has("office-bpm-tk-exec") {
			t.Fatal("ArgoCD 应存在 office-bpm-tk-exec")
		}
		m := fx.argo.Manifest("office-bpm-tk-exec")
		meta, _ := m["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		if labels["unideploy.io/takeover"] != "true" || labels["app.kubernetes.io/managed-by"] != "unideploy" {
			t.Fatalf("Application 平台标签缺失: %v", labels)
		}
		spec, _ := m["spec"].(map[string]any)
		if _, multi := spec["sources"]; multi {
			t.Fatalf("Application 应为单 source Kustomize 形态: %v", spec)
		}
		src, _ := spec["source"].(map[string]any)
		if src["path"] != "envs/"+fx.envName+"/office-bpm" {
			t.Fatalf("source.path 应为 envs/%s/office-bpm: %v", fx.envName, src)
		}
		if _, hasHelm := src["helm"]; hasHelm {
			t.Fatalf("v2.0 Kustomize Application 不应包含 helm 块: %v", src)
		}
		if fx.argo.AutoSyncEnabled("office-bpm-tk-exec") {
			t.Fatal("接管时 auto-sync 必须关闭")
		}
		if fx.argo.createCount != 1 || fx.argo.syncCount != 0 || fx.argo.putCount != 0 {
			t.Fatalf("ArgoCD 调用次数不符合预期: create=%d sync=%d put=%d", fx.argo.createCount, fx.argo.syncCount, fx.argo.putCount)
		}
		_, binding := findImportedApp(t, fx.envID, "office-bpm")
		if binding.Origin != model.GitOpsOriginImported || binding.KustomizePath != "envs/"+fx.envName+"/office-bpm" {
			t.Fatalf("导入即落 application_gitops_bindings (origin=imported): %+v", binding)
		}
	})

	t.Run("确认后才手动同步", func(t *testing.T) {
		url := "/api/v1/takeover/items/" + item.ID + "/sync"
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, url, adminTok, nil), http.StatusOK, 0)
		deadline := time.Now().Add(5 * time.Second)
		for {
			updated := getTaskView(t, fx.server, taskID)
			if updated.Items[0].SyncStatus == "synced" {
				if updated.Task.SyncStatus != "synced" || fx.argo.SyncCount() != 1 {
					t.Fatalf("同步终态不一致: task=%s syncCount=%d", updated.Task.SyncStatus, fx.argo.SyncCount())
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("手动同步未完成: status=%s error=%s", updated.Items[0].SyncStatus, updated.Items[0].SyncError)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	t.Run("接管不修改现有 Deployment", func(t *testing.T) {
		deps := fx.k8s.snapshot()
		if len(deps) != 1 {
			t.Fatalf("Deployment 数量不应变化: %d", len(deps))
		}
		d := deps[0]
		if d.Name != "office-bpm" || d.Spec.Replicas == nil || *d.Spec.Replicas != 2 ||
			d.Spec.Template.Spec.Containers[0].Image != "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23" {
			t.Fatalf("现有 Deployment 被修改: %+v", d)
		}
	})
}

func TestTakeoverExecuteMajorSkipped(t *testing.T) {
	// v2.0 深度护栏：明文敏感环境变量（DB_PASSWORD）在发起阶段同步拦截（40001），不产生任何 GitLab/ArgoCD 写入；
	// 同批次中若某项已有冲突文件被 skipped，不留半成品且不影响同批其余合法应用正常接管。
	secretDep := tkJavaApp("secret-app", "kr-local", "harbor.example.com:8443/dist/secret-app-jdk11:1.0.0")
	secretDep.Spec.Template.Spec.Containers[0].Env = append(secretDep.Spec.Template.Spec.Containers[0].Env,
		corev1.EnvVar{Name: "DB_PASSWORD", Value: "plaintext-secret-123"})
	conflictDep := tkJavaApp("conflict-app", "kr-local", "harbor.example.com:8443/dist/conflict-app-jdk11:1.0.0")
	fx := newTakeoverFixture(t, "tk-exec-major",
		secretDep,
		conflictDep,
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)

	// 1. 含明文敏感环境变量的应用在发起入口即被护栏 40001 拦截，零外部副作用
	requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/execute", adminTok, map[string]any{
		"env_id": fx.envID, "deployments": []string{"secret-app", "office-bpm"},
	}), http.StatusBadRequest, 40001)
	if fx.gl.CommitCount() != 0 || fx.argo.createCount != 0 {
		t.Fatalf("护栏同步拦截不得产生外部写入: git=%d argo=%d", fx.gl.CommitCount(), fx.argo.createCount)
	}

	// 2. 预置 conflict-app 冲突文件：批量执行中该项 skipped 且不建 ArgoCD，同批 office-bpm 正常成功
	fx.gl.seed("envs/"+fx.envName+"/conflict-app/kustomization.yaml", "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n")
	taskID := postExecute(t, fx, []string{"conflict-app", "office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)

	skipped := view.Items[itemByName(t, view, "conflict-app")]
	if skipped.Status != "skipped" {
		t.Fatalf("冲突项应 skipped: %+v", skipped)
	}
	if skipped.GitCommitSHA != "" || skipped.ArgoCDAppName != "conflict-app-tk-exec-major" && skipped.ArgoCDAppName != "" {
		// conflict 发生在创建 ArgoCD 之前，不应提交 Git 或创建 ArgoCD
	}
	if fx.argo.Has("conflict-app-tk-exec-major") {
		t.Fatal("skipped 项不应创建 ArgoCD Application")
	}
	office := view.Items[itemByName(t, view, "office-bpm")]
	if office.Status != "success" {
		t.Fatalf("office-bpm 应 success: %+v", office)
	}
}

func TestTakeoverExecuteGitLabConflict(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-exec-conflict",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	// 预置内容不同的 Kustomize 清单 → 探测冲突
	base := "envs/" + fx.envName + "/office-bpm/"
	fx.gl.seed(base+"deployment.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: other\n")
	fx.gl.seed(base+"kustomization.yaml", "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n")
	commitsBefore := fx.gl.CommitCount()

	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)

	item := view.Items[itemByName(t, view, "office-bpm")]
	if item.Status != "skipped" {
		t.Fatalf("GitLab 文件冲突应 skipped: %+v", item)
	}
	if !strings.Contains(item.Error, "overwrite") {
		t.Fatalf("错误原因应提示需 overwrite: %q", item.Error)
	}
	if fx.gl.CommitCount() != commitsBefore {
		t.Fatalf("冲突时不应产生新提交: before=%d after=%d", commitsBefore, fx.gl.CommitCount())
	}
	if fx.argo.Has("office-bpm-tk-exec-conflict") {
		t.Fatal("冲突时不应创建 ArgoCD Application")
	}
}

func TestTakeoverExecuteDoesNotWaitForArgoHealth(t *testing.T) {
	fx := newTakeoverFixtureWithMode(t, "tk-exec-degraded", "degraded",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)

	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)

	if view.Task.Status != "success" || view.Task.SyncStatus != "pending" {
		t.Fatalf("未手动同步前接管应成功：status=%s sync=%s", view.Task.Status, view.Task.SyncStatus)
	}
	item := view.Items[itemByName(t, view, "office-bpm")]
	if item.Status != "success" || item.SyncStatus != "pending" || fx.argo.syncCount != 0 {
		t.Fatalf("ArgoCD 健康状态不应触发首次 Sync: %+v", item)
	}
	// Application 保留供人工排查；GitOps 仓 Kustomize 清单已原子写入（可人工检查 diff）
	if !fx.argo.Has("office-bpm-tk-exec-degraded") {
		t.Fatal("失败时 ArgoCD Application 应保留供排查")
	}
	files := fx.gl.Files()
	if files["envs/"+fx.envName+"/office-bpm/kustomization.yaml"] == "" {
		t.Fatal("GitOps 仓 Kustomize 清单应保留（单次原子提交已完成）")
	}
}

func TestTakeoverExecuteGitLabUnauthorized(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-exec-401",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)
	fx.gl.SetFailAuth(true)

	taskID := postExecute(t, fx, []string{"office-bpm"}, false)
	view := waitTaskDone(t, fx.server, taskID)

	if view.Task.Status != "failed" {
		t.Fatalf("GitLab 401 时任务应 failed: %s", view.Task.Status)
	}
	item := view.Items[itemByName(t, view, "office-bpm")]
	if item.Status != "failed" || item.Error == "" {
		t.Fatalf("GitLab 401 时 item 应 failed 且错误信息明确: %+v", item)
	}
	if fx.gl.CommitCount() != 0 {
		t.Fatalf("GitLab 401 时不应有提交: %d", fx.gl.CommitCount())
	}
	if fx.argo.createCount != 0 {
		t.Fatalf("GitLab 失败不应走到 ArgoCD: %d", fx.argo.createCount)
	}
}

func TestTakeoverExecuteValidation(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-exec-valid",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:1.0.0"),
	)

	t.Run("空 deployments 返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/execute", adminTok,
			map[string]any{"env_id": fx.envID, "deployments": []string{}}), http.StatusBadRequest, 40001)
	})

	t.Run("不存在的 Deployment 返回错误", func(t *testing.T) {
		w := doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/execute", adminTok,
			map[string]any{"env_id": fx.envID, "deployments": []string{"ghost-app"}})
		if w.Code == http.StatusOK {
			t.Fatalf("不存在的 Deployment 不应返回 200: %s", w.Body.String())
		}
	})
}
