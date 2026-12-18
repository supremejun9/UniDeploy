package integration

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/pkg/crypto"
)

type rawEnvironmentRow struct {
	K8sKubeconfig string `gorm:"column:k8s_kubeconfig"`
	ArgoCDToken   string `gorm:"column:argocd_token"`
}

func startFakeK8sAPI(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"29","gitVersion":"v1.29.4","gitCommit":"fake","gitTreeState":"clean","buildDate":"2026-01-01T00:00:00Z","goVersion":"go1.22","compiler":"gc","platform":"linux/arm64"}`))
	})
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	return server
}

func startFakeArgoCD(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.11.3"}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// startEmptyFakeK8s 起一个空集群 fake K8s API：首次部署防覆盖护栏
// （DeploymentService.rejectUnmanagedDeploymentBeforeCreate）会真实读取环境
// kubeconfig 探测存量 Deployment，不可达地址会让首部署 503；空集群返回 404
// 即「无存量同名 Deployment」，护栏放行
func startEmptyFakeK8s(t *testing.T) *fakeK8s {
	t.Helper()
	return startFakeK8sWithDeployments(t)
}

func fakeKubeconfig(serverURL string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: %s
    insecure-skip-tls-verify: true
  name: fake
contexts:
- context:
    cluster: fake
    user: fake
  name: fake
current-context: fake
users:
- name: fake
  user: {}
`, serverURL)
}

func TestEnvironmentLifecycle(t *testing.T) {
	server := newTestServer(t)
	k8sSrv := startFakeK8sAPI(t)
	argocdSrv := startFakeArgoCD(t)

	kubeconfig := fakeKubeconfig(k8sSrv.URL)
	kubeconfigB64 := base64.StdEncoding.EncodeToString([]byte(kubeconfig))

	createBody := map[string]any{
		"name":            "dev",
		"k8s_cluster_url": "https://k8s-dev.example.com:6443",
		"kubeconfig":      kubeconfigB64,
		"argocd_url":      argocdSrv.URL,
		"argocd_token":    "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.fake-token",
		"registry_url":    "registry.example.com/team",
	}

	var envID string

	t.Run("开发人员无权创建", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", developerTok, createBody), http.StatusForbidden, 40301)
	})

	t.Run("管理员创建环境", func(t *testing.T) {
		w := doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, createBody)
		env := requireEnvelope(t, w, http.StatusCreated, 0)
		var created map[string]any
		if err := json.Unmarshal(env.Data, &created); err != nil {
			t.Fatalf("解析环境失败: %v", err)
		}
		envID = created["id"].(string)
		if created["is_active"] != true {
			t.Fatal("环境默认应启用")
		}
		body := w.Body.String()
		if strings.Contains(body, kubeconfig) || strings.Contains(body, "fake-token") || strings.Contains(body, "enc:v1:") {
			t.Fatal("响应不应泄露 kubeconfig / token / 密文")
		}
	})

	t.Run("密钥加密落库", func(t *testing.T) {
		var row rawEnvironmentRow
		if err := testDB.Raw("SELECT k8s_kubeconfig, argocd_token FROM environments WHERE id = ?", envID).Scan(&row).Error; err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if !strings.HasPrefix(row.K8sKubeconfig, "enc:v1:") || !strings.HasPrefix(row.ArgoCDToken, "enc:v1:") {
			t.Fatalf("敏感字段应以 enc:v1: 前缀加密存储")
		}
		if strings.Contains(row.K8sKubeconfig, kubeconfig) || strings.Contains(row.ArgoCDToken, "fake-token") {
			t.Fatal("密文不应包含明文")
		}
	})

	t.Run("重复创建返回冲突", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, createBody), http.StatusConflict, 40901)
	})

	t.Run("非法名称被拒绝", func(t *testing.T) {
		badBody := map[string]any{"name": "Dev_Env", "k8s_cluster_url": "https://x", "kubeconfig": kubeconfigB64, "argocd_url": "https://x", "argocd_token": "t", "registry_url": "r"}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, badBody), http.StatusBadRequest, 40001)
	})

	t.Run("列表对开发人员可读且不泄露密钥", func(t *testing.T) {
		w := doRequest(t, server, http.MethodGet, "/api/v1/environments?is_active=true", developerTok, nil)
		env := requireEnvelope(t, w, http.StatusOK, 0)
		var list []map[string]any
		if err := json.Unmarshal(env.Data, &list); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		found := false
		for _, item := range list {
			if item["name"] == "dev" {
				found = true
			}
		}
		if !found {
			t.Fatalf("列表应包含 dev 环境，实际 %v", list)
		}
		if strings.Contains(w.Body.String(), "kubeconfig") || strings.Contains(w.Body.String(), "argocd_token") {
			t.Fatal("列表不应包含敏感字段")
		}
	})

	t.Run("更新 Token 后重新加密", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/environments/"+envID, adminTok, map[string]any{
			"argocd_token": "brand-new-token",
		}), http.StatusOK, 0)
		var storedToken string
		if err := testDB.Raw("SELECT argocd_token FROM environments WHERE id = ?", envID).Scan(&storedToken).Error; err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if !strings.HasPrefix(storedToken, "enc:v1:") {
			t.Fatal("新 Token 应加密存储")
		}
		decrypted, err := crypto.Decrypt(storedToken)
		if err != nil {
			t.Fatalf("解密失败: %v", err)
		}
		if decrypted != "brand-new-token" {
			t.Fatalf("解密结果不匹配: %s", decrypted)
		}
	})

	t.Run("测试连通性", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments/"+envID+"/test-connection", adminTok, nil), http.StatusOK, 0)
		var result struct {
			K8s struct {
				OK      bool   `json:"ok"`
				Version string `json:"version"`
			} `json:"k8s"`
			ArgoCD struct {
				OK      bool   `json:"ok"`
				Version string `json:"version"`
			} `json:"argocd"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析连通性结果失败: %v，响应: %s", err, env.Data)
		}
		if !result.K8s.OK || result.K8s.Version != "v1.29.4" {
			t.Fatalf("K8s 连通性不符合预期: %+v", result.K8s)
		}
		if !result.ArgoCD.OK || result.ArgoCD.Version != "2.11.3" {
			t.Fatalf("ArgoCD 连通性不符合预期: %+v", result.ArgoCD)
		}
	})

	t.Run("软删除后名称可复用", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/environments/"+envID, adminTok, nil), http.StatusOK, 0)
		requireEnvelope(t, doRequest(t, server, http.MethodDelete, "/api/v1/environments/"+envID, adminTok, nil), http.StatusNotFound, 40401)
		var n int64
		if err := testDB.Raw("SELECT COUNT(*) FROM environments WHERE deleted_at IS NULL AND name = 'dev'").Scan(&n).Error; err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if n != 0 {
			t.Fatal("软删除后 dev 环境应为 0")
		}
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, createBody), http.StatusCreated, 0)
	})
}
