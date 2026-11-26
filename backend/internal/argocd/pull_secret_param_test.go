package argocd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRenderApplicationManifestInjectsImagePullSecret(t *testing.T) {
	manifest, err := RenderApplicationManifest(ApplicationSpec{
		Name: "app", Project: "dev", RepoURL: "https://git.example/repo.git",
		TargetRevision: "master", Path: "templates/generic",
		DestinationNamespace: "default", DestinationServer: "https://k8s.example",
		ImageTag: "v1", ImagePullSecret: "unideploy-regcred-app",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	text := string(manifest)
	if !strings.Contains(text, "name: \"imagePullSecrets[0].name\"") || !strings.Contains(text, "value: \"unideploy-regcred-app\"") {
		t.Fatalf("应渲染 imagePullSecrets 参数: %s", text)
	}
}

func TestRenderApplicationManifestOmitsEmptyImagePullSecret(t *testing.T) {
	manifest, err := RenderApplicationManifest(ApplicationSpec{
		Name: "app", Project: "dev", RepoURL: "https://git.example/repo.git",
		TargetRevision: "master", Path: "templates/generic",
		DestinationNamespace: "default", DestinationServer: "https://k8s.example",
		ImageTag: "v1",
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(string(manifest), "imagePullSecrets") {
		t.Fatalf("未绑定凭证时不应渲染 imagePullSecrets 参数: %s", string(manifest))
	}
}

func TestRenderApplicationManifestPullSecretAtIndex(t *testing.T) {
	manifest, err := RenderApplicationManifest(ApplicationSpec{
		Name: "app", Project: "dev", RepoURL: "https://git.example/repo.git",
		TargetRevision: "master", Path: "templates/generic",
		DestinationNamespace: "default", DestinationServer: "https://k8s.example",
		ImageTag: "v1", ImagePullSecret: "unideploy-regcred-app", ImagePullSecretIndex: 2,
	})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(string(manifest), `name: "imagePullSecrets[2].name"`) {
		t.Fatalf("应按索引渲染追加参数: %s", manifest)
	}
}

func patchSourceWithParams(params ...map[string]any) map[string]any {
	list := make([]any, 0, len(params))
	for _, p := range params {
		list = append(list, p)
	}
	return map[string]any{"helm": map[string]any{"parameters": list}}
}

func TestPatchDeploymentImageAppendsAtIndex(t *testing.T) {
	source := patchSourceWithParams(map[string]any{"name": "image.tag", "value": "v0"})
	changed, err := PatchDeploymentImage(source, "v1", "unideploy-regcred-app", 1)
	if err != nil || !changed {
		t.Fatalf("patch: changed=%v err=%v", changed, err)
	}
	manifest := map[string]any{"spec": map[string]any{"source": source}}
	if HelmParameterValue(manifest, ImagePullSecretParamKeyAt(1)) != "unideploy-regcred-app" {
		t.Fatal("凭证应注入索引 1（追加），不得顶替 [0]")
	}
	if HelmParameterValue(manifest, ImagePullSecretParamKey) != "" {
		t.Fatal("不应写入 imagePullSecrets[0].name")
	}
}

func TestPatchDeploymentImageCleansStrayIndices(t *testing.T) {
	source := patchSourceWithParams(
		map[string]any{"name": "image.tag", "value": "v1"},
		map[string]any{"name": "imagePullSecrets[2].name", "value": "unideploy-regcred-app"},
	)
	changed, err := PatchDeploymentImage(source, "v1", "unideploy-regcred-app", 1)
	if err != nil || !changed {
		t.Fatalf("values 列表缩短后应清理旧索引参数: changed=%v err=%v", changed, err)
	}
	manifest := map[string]any{"spec": map[string]any{"source": source}}
	if HelmParameterValue(manifest, ImagePullSecretParamKeyAt(2)) != "" {
		t.Fatal("旧索引参数应被清除，避免顶替 values 原有凭证")
	}
	if HelmParameterValue(manifest, ImagePullSecretParamKeyAt(1)) != "unideploy-regcred-app" {
		t.Fatal("新索引参数应就位")
	}
}

func TestPatchDeploymentImageUnbindRemovesAllIndices(t *testing.T) {
	source := patchSourceWithParams(
		map[string]any{"name": "image.tag", "value": "v1"},
		map[string]any{"name": "imagePullSecrets[0].name", "value": "unideploy-regcred-app"},
		map[string]any{"name": "imagePullSecrets[3].name", "value": "unideploy-regcred-app"},
	)
	changed, err := PatchDeploymentImage(source, "v1", "", 0)
	if err != nil || !changed {
		t.Fatalf("解绑应清除全部索引: changed=%v err=%v", changed, err)
	}
	raw, _ := json.Marshal(source)
	if strings.Contains(string(raw), "imagePullSecrets") {
		t.Fatalf("解绑后不应残留任何拉取凭证参数: %s", raw)
	}
}

func TestPatchDeploymentImageIdempotentAtIndex(t *testing.T) {
	source := patchSourceWithParams(
		map[string]any{"name": "image.tag", "value": "v1"},
		map[string]any{"name": "imagePullSecrets[1].name", "value": "unideploy-regcred-app"},
	)
	changed, err := PatchDeploymentImage(source, "v1", "unideploy-regcred-app", 1)
	if err != nil || changed {
		t.Fatalf("目标已达成应 no-op: changed=%v err=%v", changed, err)
	}
}

func TestSetHelmParameterUpsertsValue(t *testing.T) {
	var putBody map[string]any
	handler := updateParamHandler(t, func() string {
		return `{"metadata": {"name": "user-service-dev"}, "spec": {"source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1"}]}}}}`
	}, func(updated map[string]any) { putBody = updated })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := NewClient(server.URL, "test-token")
	if err := client.SetHelmParameters(context.Background(), "user-service-dev", map[string]string{ImagePullSecretParamKey: "unideploy-regcred-app"}); err != nil {
		t.Fatalf("set helm parameter: %v", err)
	}
	if got := extractParam(t, putBody, ImagePullSecretParamKey); got != "unideploy-regcred-app" {
		t.Fatalf("参数应 upsert 为 unideploy-regcred-app，实际 %q", got)
	}
	if got := extractParam(t, putBody, "image.tag"); got != "v1" {
		t.Fatalf("其他参数不应被修改，image.tag=%s", got)
	}
}

func TestSetHelmParameterEmptyValueRemoves(t *testing.T) {
	var putBody map[string]any
	putCount := 0
	handler := updateParamHandler(t, func() string {
		return `{"metadata": {"name": "user-service-dev"}, "spec": {"source": {"helm": {"parameters": [
			{"name": "image.tag", "value": "v1"},
			{"name": "imagePullSecrets[0].name", "value": "unideploy-regcred-app"}
		]}}}}`
	}, func(updated map[string]any) { putBody = updated; putCount++ })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := NewClient(server.URL, "test-token")
	if err := client.SetHelmParameters(context.Background(), "user-service-dev", map[string]string{ImagePullSecretParamKey: ""}); err != nil {
		t.Fatalf("set helm parameter empty: %v", err)
	}
	if putCount == 0 {
		t.Fatal("删除参数应触发 PUT 写回")
	}
	raw, _ := json.Marshal(putBody)
	if strings.Contains(string(raw), ImagePullSecretParamKey) {
		t.Fatalf("参数应被删除: %s", raw)
	}
	if got := extractParam(t, putBody, "image.tag"); got != "v1" {
		t.Fatalf("其他参数不应被修改，image.tag=%s", got)
	}
}

func TestSetHelmParameterRemoveMissingIsNoop(t *testing.T) {
	putCount := 0
	handler := updateParamHandler(t, func() string {
		return `{"metadata": {"name": "user-service-dev"}, "spec": {"source": {"helm": {"parameters": [{"name": "image.tag", "value": "v1"}]}}}}`
	}, func(updated map[string]any) { putCount++ })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := NewClient(server.URL, "test-token")
	if err := client.SetHelmParameters(context.Background(), "user-service-dev", map[string]string{ImagePullSecretParamKey: ""}); err != nil {
		t.Fatalf("移除不存在的参数应视为已达标: %v", err)
	}
	if putCount != 0 {
		t.Fatal("参数本就不存在时不应 PUT")
	}
}

func TestSetHelmParameterRequiresHelmSource(t *testing.T) {
	handler := updateParamHandler(t, func() string {
		return `{"metadata": {"name": "user-service-dev"}, "spec": {}}`
	}, nil)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	client := NewClient(server.URL, "test-token")
	if _, err := io.ReadAll(http.NoBody); err != nil {
		t.Fatal(err)
	}
	if err := client.SetHelmParameters(context.Background(), "user-service-dev", map[string]string{ImagePullSecretParamKey: "x"}); err == nil {
		t.Fatal("无 helm source 应报 ErrMissingHelmSource")
	}
}
