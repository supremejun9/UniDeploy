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
