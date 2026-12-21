package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// createEnvWithProductionFlag 创建环境并显式指定 is_production（nil 表示交给服务端按名称推断）
func createEnvWithProductionFlag(t *testing.T, server *gin.Engine, name string, argocdURL string, isProduction *bool) model.Environment {
	t.Helper()
	body := map[string]any{
		"name":            name,
		"k8s_cluster_url": "https://k8s-" + name + ".example.com:6443",
		"kubeconfig":      fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":      argocdURL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
	}
	if isProduction != nil {
		body["is_production"] = *isProduction
	}
	resp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, body), http.StatusCreated, 0)
	var env model.Environment
	if err := json.Unmarshal(resp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}
	return env
}

// 场景：生产判定只认显式 is_production 标记（E-14）——
// 名称含 prod 不再推断为生产，production / staging-cn 等必须显式标记
func TestIsProductionFlag(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startFakeArgoCDForDeploy(t)
	appID, _ := createAppAndEnv(t, server, "prod-flag-svc", "staging-pf", argoSrv.URL)

	production := true
	notProduction := false

	t.Run("名称含 prod 未显式标记时按非生产创建", func(t *testing.T) {
		env := createEnvWithProductionFlag(t, server, "prod-pf-implicit", argoSrv.URL, nil)
		if env.IsProduction {
			t.Fatal("未显式标记 is_production 时不应按名称推断为生产")
		}
	})

	t.Run("名称含 prod 显式标记后 developer 部署受限", func(t *testing.T) {
		env := createEnvWithProductionFlag(t, server, "prod-pf-explicit", argoSrv.URL, &production)
		if !env.IsProduction {
			t.Fatal("显式 is_production=true 应生效")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": env.ID,
			"image_tag":      "v1.0.0",
		}), http.StatusForbidden, 40301)
	})

	t.Run("非 prod 命名的显式生产环境同样受限", func(t *testing.T) {
		envEU := createEnvWithProductionFlag(t, server, "production-eu", argoSrv.URL, &production)
		if !envEU.IsProduction {
			t.Fatal("显式 is_production=true 应生效")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envEU.ID,
			"image_tag":      "v1.0.0",
		}), http.StatusForbidden, 40301)

		envCN := createEnvWithProductionFlag(t, server, "staging-cn", argoSrv.URL, &production)
		if !envCN.IsProduction {
			t.Fatal("staging-cn 显式标记为生产后应生效")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envCN.ID,
			"image_tag":      "v1.0.0",
		}), http.StatusForbidden, 40301)
	})

	t.Run("非生产环境 developer 正常部署且标记可更新", func(t *testing.T) {
		env := createEnvWithProductionFlag(t, server, "staging-pf-free", argoSrv.URL, &notProduction)
		if env.IsProduction {
			t.Fatal("显式 is_production=false 应生效")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": env.ID,
			"image_tag":      "v1.0.0",
		}), http.StatusCreated, 0)

		// 等待首个部署到达终态，释放 app+env 在途互斥后再更新标记
		envResp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?application_id="+appID+"&environment_id="+env.ID, developerTok, nil), http.StatusOK, 0)
		var listResult struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(envResp.Data, &listResult); err != nil || len(listResult.Items) != 1 {
			t.Fatalf("查询首个部署失败: %v", err)
		}
		waitForDeploymentStatus(t, server, developerTok, listResult.Items[0].ID, model.DeploymentStatusSuccess)

		// 更新为生产后 developer 立即受限
		updated := requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/environments/"+env.ID, adminTok, map[string]any{
			"is_production": true,
		}), http.StatusOK, 0)
		var envAfter model.Environment
		if err := json.Unmarshal(updated.Data, &envAfter); err != nil {
			t.Fatalf("解析更新结果失败: %v", err)
		}
		if !envAfter.IsProduction {
			t.Fatal("更新后 is_production 应为 true")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": env.ID,
			"image_tag":      "v1.0.1",
		}), http.StatusForbidden, 40301)
	})
}
