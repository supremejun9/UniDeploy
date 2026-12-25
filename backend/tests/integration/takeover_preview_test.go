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
		if p["kustomize_path"] != "envs/"+fx.envName+"/"+name {
			t.Fatalf("%s kustomize_path 应为 envs/%s/%s: %v", name, fx.envName, name, p["kustomize_path"])
		}
		if p["workload_name"] != name || p["target_container"] != "app" {
			t.Fatalf("%s workload_name/target_container 不正确: %v", name, p)
		}
		deploymentYAML, _ := p["deployment_yaml"].(string)
		if !strings.Contains(deploymentYAML, "kind: Deployment") || !strings.Contains(deploymentYAML, "name: "+name) {
			t.Fatalf("%s deployment.yaml 内容不正确:\n%s", name, deploymentYAML)
		}
		kustomizationYAML, _ := p["kustomization_yaml"].(string)
		if !strings.Contains(kustomizationYAML, "kind: Kustomization") || !strings.Contains(kustomizationYAML, "deployment.yaml") {
			t.Fatalf("%s kustomization.yaml 内容不正确:\n%s", name, kustomizationYAML)
		}
		renderedYAML, _ := p["rendered_yaml"].(string)
		if !strings.Contains(renderedYAML, "kind: Deployment") {
			t.Fatalf("%s rendered_yaml 内容不正确:\n%s", name, renderedYAML)
		}
	}

	t.Run("预览不产生任何写入", func(t *testing.T) {
		for path := range fx.gl.Files() {
			if strings.HasPrefix(path, "envs/") || strings.HasPrefix(path, "apps/") {
				t.Fatalf("预览不应写入 GitOps 仓目录，发现 %s", path)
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
	// v2.0 原生 Kustomize Brownfield 导入原样保留 spec.template（含 ephemeralContainers / sidecar）
	// 与自定义顶层元数据标签（biz=office），krusty 渲染零 Pod 模板差异（不再因静态 Helm 模板丢失字段）
	complexDep := tkJavaApp("complex-app", "kr-local", "harbor.example.com:8443/dist/complex-app-jdk11:1.0.0")
	complexDep.Spec.Template.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug", Image: "busybox:1.36"},
	}}
	metaDep := tkJavaApp("meta-app", "kr-local", "harbor.example.com:8443/dist/meta-app-jdk11:1.0.0")
	metaDep.Labels["biz"] = "office"

	fx := newTakeoverFixture(t, "tk-preview-diff", complexDep, metaDep)

	previews := previewTakeover(t, fx, []string{"complex-app", "meta-app"})

	complexPreview := previewByName(previews, "complex-app")
	if complexPreview == nil || complexPreview["render_consistent"] != true || complexPreview["severity"] != "none" {
		t.Fatalf("v2.0 Kustomize 原样保留 spec.template，complex-app 应零差异一致: %v", complexPreview)
	}
	depYAML, _ := complexPreview["deployment_yaml"].(string)
	if !strings.Contains(depYAML, "ephemeralContainers") {
		t.Fatalf("deployment.yaml 应完整保留 ephemeralContainers:\n%s", depYAML)
	}

	metaOnly := previewByName(previews, "meta-app")
	if metaOnly == nil || metaOnly["render_consistent"] != true || metaOnly["severity"] != "none" {
		t.Fatalf("自定义元数据标签应完整保留且零差异一致: %v", metaOnly)
	}
}
