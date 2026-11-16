package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/model"
)

// startFakeArgoCDForDeploy 模拟真实 ArgoCD：POST upsert / PUT 提交的 manifest
// 成为 live 状态，GET 返回的 spec（含 image.tag）反映已应用值——部署轮询以
// GET spec 的 image.tag 与记录目标镜像比对收敛 success（T2 语义）
func startFakeArgoCDForDeploy(t *testing.T) *httptest.Server {
	t.Helper()
	var statusCalls atomic.Int64
	store := newFakeArgoAppStore()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var manifest map[string]any
		_ = json.NewDecoder(r.Body).Decode(&manifest)
		store.put(manifest)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/api/v1/applications/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		parts := strings.Split(rest, "/")
		name := parts[0]
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case action == "sync" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"status":"Synced"}`))
		case action == "resource-tree" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"nodes":[{"resourceRef":{"group":"apps","kind":"Deployment","namespace":"ns","name":"` + name + `"},"health":{"status":"Healthy"}}]}`))
		case action == "" && r.Method == http.MethodGet:
			health, syncStatus := "Healthy", "Synced"
			if statusCalls.Add(1) <= 2 {
				health, syncStatus = "Progressing", "OutOfSync"
			}
			status := map[string]any{
				"health": map[string]string{"status": health},
				"sync":   map[string]string{"status": syncStatus},
			}
			_ = json.NewEncoder(w).Encode(store.response(name, status))
		case action == "" && r.Method == http.MethodPut:
			var manifest map[string]any
			_ = json.NewDecoder(r.Body).Decode(&manifest)
			if store.putNamed(name, manifest) == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"metadata":{"name":"` + name + `"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func createAppAndEnv(t *testing.T, server *gin.Engine, appName string, envName string, argocdURL string) (appID string, envID string) {
	t.Helper()
	appEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
		"name":     appName,
		"git_repo": "https://git.example.com/team/" + appName + ".git",
	}), http.StatusCreated, 0)
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appEnv.Data, &app)
	appID = app.ID

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":            envName,
		"k8s_cluster_url": "https://k8s-" + envName + ".example.com:6443",
		"kubeconfig":      fakeKubeconfig("https://unused.example.com"),
		"argocd_url":      argocdURL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
		// 生产判定只认显式标记（E-14）：测试夹具按用例意图显式给出
		"is_production": strings.Contains(strings.ToLower(envName), "prod"),
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(envResp.Data, &env)
	envID = env.ID
	return appID, envID
}

func TestDeploymentFlow(t *testing.T) {
	server := newTestServer(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID, envID := createAppAndEnv(t, server, "orders-service", "staging", argocdSrv.URL)

	var deploymentID string

	t.Run("发起部署", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v2.0.0",
			"description":    "集成测试部署",
		}), http.StatusCreated, 0)
		var record struct {
			ID                    string `json:"id"`
			Status                string `json:"status"`
			ArgocdApplicationName string `json:"argocd_application_name"`
			Operator              string `json:"operator"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析部署记录失败: %v", err)
		}
		deploymentID = record.ID
		if record.Status != "pending" {
			t.Fatalf("初始状态应为 pending，实际 %s", record.Status)
		}
		if record.ArgocdApplicationName != "orders-service-staging" {
			t.Fatalf("ArgoCD 应用命名不正确: %s", record.ArgocdApplicationName)
		}
		if record.Operator != "dev-user" {
			t.Fatalf("操作人不正确: %s", record.Operator)
		}
	})

	t.Run("状态包含实时健康与资源树", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Argocd *struct {
				Health string `json:"health"`
				Sync   string `json:"sync"`
			} `json:"argocd"`
			Resources []struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"resources"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		if result.Argocd == nil || result.Argocd.Health == "" {
			t.Fatal("应包含 ArgoCD 实时状态")
		}
		if len(result.Resources) == 0 || result.Resources[0].Kind != "Deployment" {
			t.Fatalf("应包含资源树: %+v", result.Resources)
		}
	})

	t.Run("异步轮询达到终态", func(t *testing.T) {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/status", developerTok, nil), http.StatusOK, 0)
			var result struct {
				Record struct {
					Status string `json:"status"`
				} `json:"record"`
			}
			_ = json.Unmarshal(env.Data, &result)
			if result.Record.Status == "success" {
				return
			}
			time.Sleep(2 * time.Second)
		}
		t.Fatal("30 秒内未达到 success 终态")
	})

	t.Run("终态后不可再同步", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+deploymentID+"/sync", developerTok, nil), http.StatusConflict, 40901)
	})
}

func TestDeploymentProdRestriction(t *testing.T) {
	server := newTestServer(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	appID, envID := createAppAndEnv(t, server, "billing-service", "prod", argocdSrv.URL)

	t.Run("开发人员禁止部署生产", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
		}), http.StatusForbidden, 40301)
	})

	t.Run("运维可以部署生产", func(t *testing.T) {
		opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
		// R01 归属模型：ops 非成员不可部署他人应用，先由 owner 授权为成员
		addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a003", "member")
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", opsTok, map[string]any{
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.0.0",
		}), http.StatusCreated, 0)
	})
}
