package integration

import (
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// 扫描 API 集成测试：真实 client-go clientset 打到假 K8s API，
// 验证 already_managed（标签/ArgoCD 同名）/owner_referenced/模板匹配。

func TestTakeoverScan(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-scan",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23"),
		tkJavaApp("another-app", "kr-local", "harbor.example.com:8443/dist/another-app-jdk17:1.0.0"),
		// ArgoCD 实例标签：已纳管
		tkDeployment("already-managed-app", "kr-local", "harbor.example.com:8443/dist/already-managed-app:1.0.0", func(d *appsv1.Deployment) {
			d.Labels["app.kubernetes.io/instance"] = "already-managed-app"
			d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "already-managed-app"}}
			d.Spec.Template.Labels = map[string]string{"app": "already-managed-app"}
		}),
		// ArgoCD 同名 Application（外部创建）：已纳管
		tkDeployment("argo-managed-app", "kr-local", "harbor.example.com:8443/dist/argo-managed:1.0.0", func(d *appsv1.Deployment) {
			d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "argo-managed-app"}}
			d.Spec.Template.Labels = map[string]string{"app": "argo-managed-app"}
		}),
		// ownerReferences：被其它资源管理
		tkDeployment("owned-app", "kr-local", "harbor.example.com:8443/dist/owned:1.0.0", func(d *appsv1.Deployment) {
			d.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "sts", UID: "uid-sts"}}
			d.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "owned-app"}}
			d.Spec.Template.Labels = map[string]string{"app": "owned-app"}
		}),
	)
	fx.argo.AddApp("argo-managed-app")

	t.Run("全局接管工作台拒绝普通 developer，仅允许 ops/admin/environments:manage", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/scan?env_id="+fx.envID, developerTok, nil), http.StatusForbidden, 40301)
		opsTok, err := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", "ops", 0)
		if err != nil {
			t.Fatalf("生成 ops Token 失败: %v", err)
		}
		requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/scan?env_id="+fx.envID, opsTok, nil), http.StatusOK, 0)
	})

	t.Run("扫描结果与纳管标记", func(t *testing.T) {
		byName := postScan(t, fx)
		if len(byName) != 5 {
			t.Fatalf("应扫到 5 个 Deployment，实际 %d：%v", len(byName), byName)
		}

		office := byName["office-bpm"]
		if office.AlreadyManaged || office.OwnerReferenced {
			t.Fatalf("office-bpm 应可接管: %+v", office)
		}
		if office.TargetContainer != "app" || len(office.Containers) != 1 {
			t.Fatalf("office-bpm 主容器识别不正确: %+v", office)
		}
		if office.Namespace != "kr-local" || office.Replicas != 2 || office.Status != "running" {
			t.Fatalf("office-bpm 基本字段不正确: %+v", office)
		}
		if office.Image != "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23" {
			t.Fatalf("office-bpm 镜像不正确: %+v", office)
		}

		if !byName["already-managed-app"].AlreadyManaged {
			t.Fatalf("实例标签 Deployment 应标记已纳管: %+v", byName["already-managed-app"])
		}
		if !byName["argo-managed-app"].AlreadyManaged {
			t.Fatalf("ArgoCD 同名 Application 的 Deployment 应标记已纳管: %+v", byName["argo-managed-app"])
		}
		if !byName["owned-app"].OwnerReferenced {
			t.Fatalf("ownerReferences Deployment 应标记被管理: %+v", byName["owned-app"])
		}
	})

	t.Run("无公共模板依赖直接提取容器元数据", func(t *testing.T) {
		byName := postScan(t, fx)
		if byName["owned-app"].TargetContainer == "" || len(byName["owned-app"].Containers) == 0 {
			t.Fatalf("扫描应直接提取目标主容器元数据: %+v", byName["owned-app"])
		}
	})

	t.Run("env_id 缺失返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/scan", adminTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("环境不存在返回错误", func(t *testing.T) {
		w := doRequest(t, fx.server, http.MethodGet, "/api/v1/takeover/scan?env_id=00000000-0000-0000-0000-00000000dead", adminTok, nil)
		if w.Code == http.StatusOK {
			t.Fatalf("不存在的环境不应返回 200: %s", w.Body.String())
		}
	})

	t.Run("空环境返回空列表", func(t *testing.T) {
		emptyFx := newTakeoverFixture(t, "tk-scan-empty")
		env := requireEnvelope(t, doRequest(t, emptyFx.server, http.MethodGet, "/api/v1/takeover/scan?env_id="+emptyFx.envID, adminTok, nil), http.StatusOK, 0)
		if !strings.Contains(string(env.Data), `"deployments":[]`) {
			t.Fatalf("空环境应返回 deployments:[] 而非 null: %s", env.Data)
		}
	})
}
