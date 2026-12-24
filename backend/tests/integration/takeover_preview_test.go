package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// 预览 API 集成测试：真实反推 + GitLab 拉取模板 + Helm 渲染 + 差异分级；
// 同时验证预览不产生任何写入（不修改 Deployment、不写 GitLab、不建 ArgoCD Application）。

func previewTakeover(t *testing.T, fx *takeoverFixture, apps []string) []map[string]any {
	t.Helper()
	body := map[string]any{"env_id": fx.envID, "deployments": apps}
	env := requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/preview", adminTok, body), http.StatusOK, 0)
	var out struct {
		Previews []map[string]any `json:"previews"`
	}
	if err := json.Unmarshal(env.Data, &out); err != nil {
		t.Fatalf("解析预览响应失败: %v", err)
	}
	return out.Previews
}

func previewByName(previews []map[string]any, app string) map[string]any {
	for _, p := range previews {
		if p["app"] == app {
			return p
		}
	}
	return nil
}

func TestTakeoverPreviewConsistent(t *testing.T) {
	fx := newTakeoverFixture(t, "tk-preview",
		tkJavaApp("office-bpm", "kr-local", "harbor.example.com:8443/dist/office-bpm-jdk11:RC_260916_01-23"),
		tkJavaApp("another-app", "kr-local", "harbor.example.com:8443/dist/another-app-jdk17:1.0.0"),
	)

	previews := previewTakeover(t, fx, []string{"office-bpm", "another-app"})
	if len(previews) != 2 {
		t.Fatalf("应返回 2 个预览，实际 %d", len(previews))
	}

	for _, name := range []string{"office-bpm", "another-app"} {
		p := previewByName(previews, name)
		if p == nil {
			t.Fatalf("缺少 %s 的预览", name)
		}
		if p["render_consistent"] != true {
			t.Fatalf("%s 应渲染一致: %v", name, p)
		}
		if p["severity"] != "none" {
			t.Fatalf("%s severity 应为 none: %v", name, p["severity"])
		}
		if p["template"] != "java-springboot" {
			t.Fatalf("%s 应匹配 java-springboot: %v", name, p["template"])
		}
		valuesYAML, _ := p["values_yaml"].(string)
		if !strings.Contains(valuesYAML, "name: "+name) {
			t.Fatalf("%s values.yaml 缺少应用名:\n%s", name, valuesYAML)
		}
		chartYAML, _ := p["chart_yaml"].(string)
		if !strings.Contains(chartYAML, "name: "+name) || !strings.Contains(chartYAML, "java-springboot") {
			t.Fatalf("%s Chart.yaml 内容不正确:\n%s", name, chartYAML)
		}
		metaYAML, _ := p["meta_yaml"].(string)
		if !strings.Contains(metaYAML, "sourceDeployment: "+name) || !strings.Contains(metaYAML, "createdBy: admin-user") {
			t.Fatalf("%s meta.yaml 内容不正确:\n%s", name, metaYAML)
		}
	}

	t.Run("预览不产生任何写入", func(t *testing.T) {
		for path := range fx.gl.Files() {
			if strings.HasPrefix(path, "apps/") {
				t.Fatalf("预览不应写入模板仓应用目录，发现 %s", path)
			}
		}
		if fx.gl.CommitCount() != 0 {
			t.Fatalf("预览不应产生 GitLab 提交，实际 %d 次", fx.gl.CommitCount())
		}
		if fx.argo.createCount != 0 {
			t.Fatalf("预览不应创建 ArgoCD Application，实际 %d 次", fx.argo.createCount)
		}
		if got := len(fx.k8s.snapshot()); got != 2 {
			t.Fatalf("预览不应修改集群 Deployment，数量变为 %d", got)
		}
	})

	t.Run("请求不存在的 Deployment 返回错误", func(t *testing.T) {
		w := doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/preview", adminTok,
			map[string]any{"env_id": fx.envID, "deployments": []string{"ghost-app"}})
		if w.Code == http.StatusOK {
			t.Fatalf("不存在的 Deployment 不应返回 200: %s", w.Body.String())
		}
	})

	t.Run("请求体校验", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/preview", adminTok,
			map[string]any{"env_id": fx.envID, "deployments": []string{}}), http.StatusBadRequest, 40001)
		requireEnvelope(t, doRequest(t, fx.server, http.MethodPost, "/api/v1/takeover/preview", adminTok,
			map[string]any{"deployments": []string{"office-bpm"}}), http.StatusBadRequest, 40001)
	})
}

func TestTakeoverPreviewDiffClassification(t *testing.T) {
	// major：静态 Helm Deployment 模板不应表达的临时调试容器（ephemeralContainers）
	majorDep := tkJavaApp("major-app", "kr-local", "harbor.example.com:8443/dist/major-app-jdk11:1.0.0")
	majorDep.Spec.Template.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug", Image: "busybox:1.36"},
	}}
	// 仅 Deployment 元数据 labels 差异（biz 只在元数据、不在 Pod 模板）：
	// extraMetaLabels 反推后渲染回元数据，差异被消化为 none（曾为 minor）
	minorDep := tkJavaApp("minor-app", "kr-local", "harbor.example.com:8443/dist/minor-app-jdk11:1.0.0")
	minorDep.Labels["biz"] = "office"

	fx := newTakeoverFixture(t, "tk-preview-diff", majorDep, minorDep)

	previews := previewTakeover(t, fx, []string{"major-app", "minor-app"})

	major := previewByName(previews, "major-app")
	if major == nil || major["render_consistent"] != false || major["severity"] != "major" {
		t.Fatalf("major-app 应判定 major: %v", major)
	}
	details, _ := major["diff_details"].([]any)
	if len(details) == 0 {
		t.Fatalf("major 差异应有 diff_details")
	}
	found := false
	for _, d := range details {
		dm, _ := d.(map[string]any)
		if path, _ := dm["path"].(string); strings.Contains(path, "ephemeralContainers") {
			found = true
		}
	}
	if !found {
		t.Fatalf("diff_details 应包含 ephemeralContainers 差异: %v", details)
	}
	if diff, _ := major["diff"].(string); diff == "" {
		t.Fatalf("major 差异应有 diff 文本")
	}

	metaOnly := previewByName(previews, "minor-app")
	if metaOnly == nil || metaOnly["render_consistent"] != true || metaOnly["severity"] != "none" {
		t.Fatalf("仅元数据标签差异应被 extraMetaLabels 消化为 none: %v", metaOnly)
	}
}
