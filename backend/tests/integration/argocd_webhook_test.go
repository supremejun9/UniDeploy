package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
)

// waitDeploymentStarted 轮询等待后台链开始执行（started_at 落库）。批次 3 异步化后
// 受理即返回 pending，后台链写入 started_at 之前的 webhook 属部署前残留状态，
// 服务端会正确跳过——测试须等真正开跑后再推送
func waitDeploymentStarted(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var rec model.DeploymentRecord
		if err := testDB.Where("id = ?", id).First(&rec).Error; err != nil {
			t.Fatalf("查询部署记录失败: %v", err)
		}
		if rec.StartedAt != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("10s 内后台链未开始执行（started_at 仍为空），当前 %s", rec.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestArgoCDWebhook(t *testing.T) {
	server := newTestServer(t, withWebhookToken("whs-secret"))
	var mu sync.Mutex
	applications := make(map[string]map[string]any)
	written := make(chan struct{}, 2)
	argocdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications":
			var application map[string]any
			if err := json.NewDecoder(r.Body).Decode(&application); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			metadata := application["metadata"].(map[string]any)
			applications[metadata["name"].(string)] = application
			written <- struct{}{}
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut:
			var application map[string]any
			if err := json.NewDecoder(r.Body).Decode(&application); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
			applications[name] = application
			written <- struct{}{}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet:
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
			application, ok := applications[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			// E5-4 发现 41：收敛需 live 镜像列表命中目标 tag，GET 按已提交 manifest 回填
			status, _ := application["status"].(map[string]any)
			application["status"] = withLiveImages(status, application)
			_ = json.NewEncoder(w).Encode(application)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(argocdSrv.Close)
	waitWritten := func() {
		t.Helper()
		select {
		case <-written:
		case <-time.After(10 * time.Second):
			t.Fatal("ArgoCD 应用清单未在 10 秒内写入")
		}
	}
	// 应用/环境名带运行内唯一后缀：-count=N 重跑时固定名会撞共享库唯一约束
	uniq := fmt.Sprintf("%d", time.Now().UnixNano())
	appID, envID := createAppAndEnv(t, server, "webhook-svc-"+uniq, "staging-wh-"+uniq, argocdSrv.URL)

	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v1.2.3",
	}), http.StatusCreated, 0)
	var record struct {
		ID   string `json:"id"`
		Name string `json:"argocd_application_name"`
	}
	if err := json.Unmarshal(env.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}

	t.Run("错误令牌返回 401", func(t *testing.T) {
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"type": "ApplicationStatusChanged",
			"application": map[string]any{
				"metadata": map[string]any{"name": record.Name},
				"status": map[string]any{
					"health": map[string]any{"status": "Healthy"},
					"sync":   map[string]any{"status": "Synced"},
				},
			},
		}, "wrong-token")
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("期望 401，实际 %d", w.Code)
		}
	})

	t.Run("Webhook 推送 Healthy+Synced 快速置为 success", func(t *testing.T) {
		waitDeploymentStarted(t, record.ID)
		waitWritten()
		start := time.Now()
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"type": "ApplicationStatusChanged",
			"application": map[string]any{
				"metadata": map[string]any{"name": record.Name},
				"status": map[string]any{
					"health": map[string]any{"status": "Healthy"},
					"sync":   map[string]any{"status": "Synced"},
				},
			},
		}, "whs-secret")
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d，响应: %s", w.Code, w.Body.String())
		}
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/status", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Record struct {
				Status          string  `json:"status"`
				DurationSeconds *int    `json:"duration_seconds"`
				FinishedAt      *string `json:"finished_at"`
			} `json:"record"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析状态失败: %v", err)
		}
		if result.Record.Status != "success" {
			t.Fatalf("Webhook 后状态应为 success，实际 %s", result.Record.Status)
		}
		if result.Record.DurationSeconds == nil {
			t.Fatal("Webhook 终态应写入 duration_seconds")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Webhook 处理应 <2s，实际 %v", elapsed)
		}
	})

	t.Run("Webhook 推送 Degraded 置为 failed", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.2.4",
		}), http.StatusCreated, 0)
		var rec struct {
			ID   string `json:"id"`
			Name string `json:"argocd_application_name"`
		}
		_ = json.Unmarshal(env.Data, &rec)
		waitDeploymentStarted(t, rec.ID)
		waitWritten()
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"application": map[string]any{
				"metadata": map[string]any{"name": rec.Name},
				"status": map[string]any{
					"health": map[string]any{"status": "Degraded"},
					"sync":   map[string]any{"status": "Synced"},
				},
			},
		}, "whs-secret")
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d", w.Code)
		}
		env2 := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+rec.ID+"/status", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Record struct {
				Status string `json:"status"`
			} `json:"record"`
		}
		_ = json.Unmarshal(env2.Data, &result)
		if result.Record.Status != "failed" {
			t.Fatalf("Degraded 后状态应为 failed，实际 %s", result.Record.Status)
		}
	})
}

func TestArgoCDWebhookDisabledWithoutToken(t *testing.T) {
	server := newTestServer(t)
	req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{"foo": "bar"}, "whatever")
	w := doRawRequest(t, server, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("未配置令牌时路由不应存在，期望 404，实际 %d", w.Code)
	}
}

func TestApplicationImagesFromRegistry(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2.0/projects/team/repositories/svc-a/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic dXNlcjpwYXNz" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"size": 120, "tags": [{"name": "v1.2.3", "push_time": "2026-08-27T10:00:00Z"}]},
			{"size": 100, "tags": [{"name": "v1.2.2", "push_time": "2026-08-26T10:00:00Z"}]}
		]`))
	})
	mux.HandleFunc("/api/v2.0/projects/team/repositories/missing/artifacts", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	harbor := newHarborTestServer(t, mux)

	server := newTestServer(t, withRegistryManager(registry.NewManager("user", "pass", "", "")))
	appEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
		"name":          "svc-a",
		"git_repo":      "https://git.example.com/team/svc-a.git",
		"registry_type": "harbor",
		"registry_url":  harbor.URL + "/team",
	}), http.StatusCreated, 0)
	var app struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(appEnv.Data, &app)

	t.Run("按时间倒序返回 Tag 与推送时间", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+app.ID+"/images", developerTok, nil), http.StatusOK, 0)
		var tags []struct {
			Tag       string    `json:"tag"`
			CreatedAt time.Time `json:"created_at"`
			Size      int64     `json:"size"`
		}
		if err := json.Unmarshal(env.Data, &tags); err != nil {
			t.Fatalf("解析镜像列表失败: %v", err)
		}
		if len(tags) != 2 || tags[0].Tag != "v1.2.3" || tags[1].Tag != "v1.2.2" {
			t.Fatalf("镜像 Tag 应按时间倒序: %+v", tags)
		}
		if tags[0].Size != 120 {
			t.Fatalf("size 不正确: %d", tags[0].Size)
		}
		if tags[0].CreatedAt.IsZero() {
			t.Fatal("应包含推送时间")
		}
	})

	t.Run("仓库不存在返回 404", func(t *testing.T) {
		missEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
			"name":          "missing",
			"git_repo":      "https://git.example.com/team/missing.git",
			"registry_type": "harbor",
			"registry_url":  harbor.URL + "/team",
		}), http.StatusCreated, 0)
		var missApp struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(missEnv.Data, &missApp)
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+missApp.ID+"/images", developerTok, nil), http.StatusNotFound, 40401)
	})

	t.Run("仓库凭证错误返回业务校验失败", func(t *testing.T) {
		badSrv := newTestServer(t, withRegistryManager(registry.NewManager("wrong", "creds", "", "")))
		// 当前平台会话仍有效，外部仓库凭证失败不能伪装成平台登录过期。
		requireEnvelope(t, doRequest(t, badSrv, http.MethodGet, "/api/v1/applications/"+app.ID+"/images", developerTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("未配置镜像仓库返回 400", func(t *testing.T) {
		plainEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
			"name":     "no-registry",
			"git_repo": "https://git.example.com/team/no-registry.git",
		}), http.StatusCreated, 0)
		var plain struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(plainEnv.Data, &plain)
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+plain.ID+"/images", developerTok, nil), http.StatusBadRequest, 40001)
	})

	t.Run("非法仓库类型创建应用返回 400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
			"name":          "bad-type",
			"git_repo":      "https://git.example.com/team/bad-type.git",
			"registry_type": "gcr",
		}), http.StatusBadRequest, 40001)
	})
}
