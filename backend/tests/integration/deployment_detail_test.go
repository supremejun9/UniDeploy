package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/service"
)

// newMockK8sServer 构造指向 httptest 的 kubeconfig，并模拟 Deployment/RS/Pod/Events/Log API
func newMockK8sServer(t *testing.T, namespace string) (kubeconfig string, podName string) {
	t.Helper()
	podName = namespace + "-7d9f8b6c5-abcde"
	deployUID := "dep-uid-1"
	rsUID := "rs-uid-1"

	mux := http.NewServeMux()
	deployJSON := fmt.Sprintf(`{"items":[{"metadata":{"name":%q,"uid":%q},"spec":{"selector":{"matchLabels":{"app":%q}}},"status":{"replicas":1,"readyReplicas":1,"availableReplicas":1}}]}`, namespace, deployUID, namespace)
	rsJSON := fmt.Sprintf(`{"items":[{"metadata":{"name":%q,"uid":%q,"labels":{"app":%q},"ownerReferences":[{"kind":"Deployment","name":%q,"uid":%q,"controller":true}]}}]}`, namespace+"-7d9f8b6c5", rsUID, namespace, namespace, deployUID)
	podJSON := fmt.Sprintf(`{"items":[{
		"metadata":{"name":%q,"uid":"pod-uid-1","labels":{"app":%q},"ownerReferences":[{"kind":"ReplicaSet","name":%q,"uid":%q,"controller":true}]},
		"spec":{"containers":[{"name":"app","image":"registry.example.com/team/%s:v1.2.3"},{"name":"sidecar","image":"busybox"}]},
		"status":{"phase":"Running","startTime":"2026-09-01T08:00:00Z",
			"containerStatuses":[
				{"name":"app","ready":true,"restartCount":2,"state":{"running":{"startedAt":"2026-09-01T08:00:10Z"}}},
				{"name":"sidecar","ready":false,"restartCount":0,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}
			]}}]}`, podName, namespace, namespace+"-7d9f8b6c5", rsUID, namespace)

	mux.HandleFunc("/apis/apps/v1/namespaces/"+namespace+"/deployments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(deployJSON))
	})
	// 部署单维度接口的所有权校验走 GET 单个 Deployment（ListDeploymentPods），
	// 需带 selector 与 UID 供 RS/Pod 归属比对。
	// 首次部署防覆盖护栏（pinDeploymentTarget / createDeploymentApplication 二次复核）
	// 也会各查一次同名 Deployment：夹具模拟的是「ArgoCD auto-sync 后负载才存在」，
	// 故前 2 次返回 404 让护栏放行，之后返回负载供运行详情断言
	var singleDeploymentGets atomic.Int32
	mux.HandleFunc("/apis/apps/v1/namespaces/"+namespace+"/deployments/"+namespace, func(w http.ResponseWriter, r *http.Request) {
		if singleDeploymentGets.Add(1) <= 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"metadata":{"name":%q,"uid":%q},"spec":{"selector":{"matchLabels":{"app":%q}}},"status":{"replicas":1,"readyReplicas":1,"availableReplicas":1}}`, namespace, deployUID, namespace)))
	})
	mux.HandleFunc("/apis/apps/v1/namespaces/"+namespace+"/replicasets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(rsJSON))
	})
	mux.HandleFunc("/api/v1/namespaces/"+namespace+"/pods", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(podJSON))
	})
	mux.HandleFunc("/api/v1/namespaces/"+namespace+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"involvedObject":{"name":"` + podName + `"},"type":"Warning","reason":"BackOff","message":"Back-off restarting failed container","count":3,"firstTimestamp":"2026-09-01T08:01:00Z","lastTimestamp":"2026-09-01T08:05:00Z"}]}`))
	})
	mux.HandleFunc("/api/v1/namespaces/"+namespace+"/pods/"+podName+"/log", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("container") == "" {
			t.Errorf("应指定 container 参数")
		}
		_, _ = w.Write([]byte("2026-09-01 08:00:01 INFO server started\n2026-09-01 08:00:02 INFO ready\n"))
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	// kubeconfig 指向 mock server（http 直连）
	kubeconfig = fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: mock
  cluster:
    server: %s
contexts:
- name: ctx
  context:
    cluster: mock
    user: mock
current-context: ctx
users:
- name: mock
  user: {}
`, server.URL)
	return kubeconfig, podName
}

func TestDeploymentRuntimeDetail(t *testing.T) {
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	kubeconfig, _ := newMockK8sServer(t, "k8s-detail-svc")
	server := newTestServer(t)

	// 通过 API 创建应用与环境（kubeconfig 指向 mock K8s）
	appEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
		"name":     "k8s-detail-svc",
		"git_repo": "https://git.example.com/team/k8s-detail-svc.git",
	}), http.StatusCreated, 0)
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appEnv.Data, &app)

	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":            "staging-k8s-detail",
		"k8s_cluster_url": "http://mock-k8s.example.com",
		"kubeconfig":      kubeconfig,
		"argocd_url":      argoSrv.URL,
		"argocd_token":    "fake-argo-token",
		"registry_url":    "registry.example.com/team",
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(envResp.Data, &env)

	// 发起真实部署并等到 success
	deployEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": app.ID,
		"environment_id": env.ID,
		"image_tag":      "v1.2.3",
	}), http.StatusCreated, 0)
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(deployEnv.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	waitForDeploymentStatus(t, server, developerTok, record.ID, "success")

	t.Run("资源树 Application→Deployment→Pod→Container", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/resources", developerTok, nil), http.StatusOK, 0)
		var tree []struct {
			Name     string `json:"name"`
			Ready    int32  `json:"ready"`
			Replicas int32  `json:"replicas"`
			Pods     []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Restarts   int32  `json:"restarts"`
				Containers []struct {
					Name  string `json:"name"`
					Image string `json:"image"`
					Ready bool   `json:"ready"`
					State string `json:"state"`
				} `json:"containers"`
			} `json:"pods"`
		}
		if err := json.Unmarshal(env.Data, &tree); err != nil {
			t.Fatalf("解析资源树失败: %v", err)
		}
		if len(tree) != 1 {
			t.Fatalf("应只有 1 个 Deployment，实际 %d", len(tree))
		}
		if tree[0].Name != "k8s-detail-svc" || tree[0].Ready != 1 || len(tree[0].Pods) != 1 {
			t.Fatalf("Deployment 节点不正确: %+v", tree[0])
		}
		pod := tree[0].Pods[0]
		if pod.Status != "Running" || pod.Restarts != 2 || len(pod.Containers) != 2 {
			t.Fatalf("Pod 节点不正确: %+v", pod)
		}
		appContainerIdx := -1
		for i := range pod.Containers {
			if pod.Containers[i].Name == "app" {
				appContainerIdx = i
			}
		}
		if appContainerIdx < 0 || !pod.Containers[appContainerIdx].Ready || pod.Containers[appContainerIdx].State != "Running" {
			t.Fatalf("app 容器状态不正确: %+v", pod.Containers)
		}
	})

	t.Run("Pod 事件列表", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/events?pod="+podNameOf(t, server, record.ID), developerTok, nil), http.StatusOK, 0)
		var events []struct {
			Type    string `json:"type"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
			Count   int32  `json:"count"`
		}
		if err := json.Unmarshal(env.Data, &events); err != nil {
			t.Fatalf("解析事件失败: %v", err)
		}
		if len(events) != 1 || events[0].Reason != "BackOff" || events[0].Type != "Warning" {
			t.Fatalf("事件不正确: %+v", events)
		}
	})

	t.Run("Pod 实时日志", func(t *testing.T) {
		pod := podNameOf(t, server, record.ID)
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/pod-logs?pod="+pod+"&container=app", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Pod string `json:"pod"`
			Log string `json:"log"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析日志失败: %v", err)
		}
		if !strings.Contains(result.Log, "server started") {
			t.Fatalf("日志内容不正确: %q", result.Log)
		}
		// 缺 pod 参数 → 400
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/pod-logs", developerTok, nil), http.StatusBadRequest, 40001)
	})
}

// podNameOf 通过资源树取第一个 Pod 名
func podNameOf(t *testing.T, server *gin.Engine, deploymentID string) string {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+deploymentID+"/resources", developerTok, nil), http.StatusOK, 0)
	var tree []struct {
		Pods []struct {
			Name string `json:"name"`
		} `json:"pods"`
	}
	if err := json.Unmarshal(env.Data, &tree); err != nil {
		t.Fatalf("解析资源树失败: %v", err)
	}
	if len(tree) == 0 || len(tree[0].Pods) == 0 {
		t.Fatal("资源树为空")
	}
	return tree[0].Pods[0].Name
}

// TestDeploymentStatusCacheHits 验证部署状态 ArgoCD 双调缓存（spec 3.2）：
// 4s TTL 内连续两次 GetDeploymentStatus，fake ArgoCD 的 applications/{name} GET 计数==1；
// 停掉 fake 后（模拟抖动）过期+回源失败仍返回缓存 health（stale 保留 30s）
func TestDeploymentStatusCacheHits(t *testing.T) {
	var statusGets int32
	store := newFakeArgoAppStore()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/applications", store.create)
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
		case action == "" && r.Method == http.MethodGet:
			atomic.AddInt32(&statusGets, 1)
			status := map[string]any{
				"health":  map[string]string{"status": "Healthy"},
				"sync":    map[string]string{"status": "Synced"},
				"history": []any{},
			}
			store.get(w, r, name, status)
		case action == "resource-tree" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	argoSrv := httptest.NewServer(mux)
	t.Cleanup(argoSrv.Close)

	server := newTestServer(t, withDeploySvcHook(func(svc *service.DeploymentService) {
		// 短 TTL 注入替代生产 4s：断言语义不变，消除长 sleep 等待
		svc.SetStatusCacheTTLForTest(200 * time.Millisecond)
	}))
	appID, envID := createAppAndEnv(t, server,
		fmt.Sprintf("status-cache-svc-%d", time.Now().UnixNano()),
		fmt.Sprintf("staging-status-cache-%d", time.Now().UnixNano()),
		argoSrv.URL)
	recordID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.2.3")

	// 部署轮询已消耗部分回源；先等 300ms 让轮询期写入的缓存过期，
	// 再重置计数发起 TTL 内连续两次 /status，断言只回源一次
	time.Sleep(300 * time.Millisecond)
	atomic.StoreInt32(&statusGets, 0)
	for i := 0; i < 2; i++ {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Argocd *struct {
				Health string `json:"health"`
				Sync   string `json:"sync"`
			} `json:"argocd"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		if result.Argocd == nil || result.Argocd.Health != "Healthy" || result.Argocd.Sync != "Synced" {
			t.Fatalf("第 %d 次状态应为 Healthy/Synced，实际 %+v", i+1, result.Argocd)
		}
	}
	if got := atomic.LoadInt32(&statusGets); got != 1 {
		t.Fatalf("TTL 内连续两次查询应只回源一次，applications/{name} GET 计数实际 %d", got)
	}

	// 停掉 fake ArgoCD 模拟抖动：等 300ms（>200ms TTL）过期后回源失败，
	// stale 保留期内仍返回缓存 health
	argoSrv.Close()
	time.Sleep(300 * time.Millisecond)
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Argocd *struct {
			Health string `json:"health"`
			Sync   string `json:"sync"`
		} `json:"argocd"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if result.Error != "" {
		t.Fatalf("stale 保留期内不应暴露回源错误，实际 %q", result.Error)
	}
	if result.Argocd == nil || result.Argocd.Health != "Healthy" || result.Argocd.Sync != "Synced" {
		t.Fatalf("回源失败时应返回缓存快照，实际 %+v", result.Argocd)
	}
}
