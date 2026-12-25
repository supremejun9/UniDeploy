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

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/service"
)

// waitDeploymentStarted 等待后台领取，不代表外部写入已确认。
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

func waitDeploymentApplied(t *testing.T, id string) model.DeploymentRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec := deploymentStatusByID(t, id)
		if rec.AppliedAt != nil {
			return rec
		}
		if rec.FinishedAt != nil || time.Now().After(deadline) {
			t.Fatalf("部署写入未确认: %s (状态 %s，错误 %s，详情 %s)", id, rec.Status, rec.ErrorMessage, rec.Description)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestArgoCDWebhook(t *testing.T) {
	server := newTestServer(t, withWebhookToken("whs-secret"), withDeploySvcHook(func(svc *service.DeploymentService) {
		svc.SetPollingGate(func() bool { return false })
	}))
	type liveState struct{ health, tag string }
	var live atomic.Pointer[liveState]
	live.Store(&liveState{health: "Healthy", tag: "v1.2.2"})
	store := newFakeArgoAppStore()
	argocdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/applications/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/applications":
			store.create(w, r)
		case r.Method == http.MethodPatch:
			store.patch(w, r, name)
		case r.Method == http.MethodGet && strings.HasSuffix(name, "/resource-tree"):
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		case r.Method == http.MethodGet:
			state := live.Load()
			store.get(w, r, name, map[string]any{
				"health":  map[string]string{"status": state.health},
				"sync":    map[string]string{"status": "Synced"},
				"summary": map[string]any{"images": []string{"registry.example.com/team/app:" + state.tag}},
			})
		default:
			t.Errorf("unexpected ArgoCD request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(argocdSrv.Close)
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

	sendWebhook := func(t *testing.T, name, health, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/argocd", map[string]any{
			"type": "ApplicationStatusChanged",
			"application": map[string]any{
				"metadata": map[string]any{"name": name},
				"status": map[string]any{
					"health": map[string]any{"status": health},
					"sync":   map[string]any{"status": "Synced"},
				},
			},
		}, token)
		return doRawRequest(t, server, req)
	}

	t.Run("错误令牌返回 401", func(t *testing.T) {
		if w := sendWebhook(t, record.Name, "Healthy", "wrong-token"); w.Code != http.StatusUnauthorized {
			t.Fatalf("期望 401，实际 %d", w.Code)
		}
	})

	t.Run("旧镜像 Healthy 不推进终态", func(t *testing.T) {
		waitDeploymentApplied(t, record.ID)
		requireEnvelope(t, sendWebhook(t, record.Name, "Healthy", "whs-secret"), http.StatusOK, 0)
		rec := deploymentStatusByID(t, record.ID)
		if rec.Status != model.DeploymentStatusRunning || rec.FinishedAt != nil {
			t.Fatalf("旧镜像仍在运行，不应收敛终态，实际 %s", rec.Status)
		}
	})

	t.Run("以目标镜像的实时 Healthy 为准", func(t *testing.T) {
		live.Store(&liveState{health: "Healthy", tag: "v1.2.3"})
		requireEnvelope(t, sendWebhook(t, record.Name, "Degraded", "whs-secret"), http.StatusOK, 0)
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
		if result.Record.Status != model.DeploymentStatusSuccess || result.Record.DurationSeconds == nil || result.Record.FinishedAt == nil {
			t.Fatalf("应按回读结果收敛为 success 并记录耗时，实际 %+v", result.Record)
		}
	})

	t.Run("以目标镜像的实时 Degraded 为准", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
			"application_id": appID,
			"environment_id": envID,
			"image_tag":      "v1.2.4",
		}), http.StatusCreated, 0)
		var rec struct {
			ID   string `json:"id"`
			Name string `json:"argocd_application_name"`
		}
		if err := json.Unmarshal(env.Data, &rec); err != nil {
			t.Fatalf("解析部署记录失败: %v", err)
		}
		waitDeploymentApplied(t, rec.ID)
		live.Store(&liveState{health: "Degraded", tag: "v1.2.4"})
		requireEnvelope(t, sendWebhook(t, rec.Name, "Healthy", "whs-secret"), http.StatusOK, 0)
		if got := deploymentStatusByID(t, rec.ID); got.Status != model.DeploymentStatusFailed || got.FinishedAt == nil {
			t.Fatalf("应按回读结果收敛为 failed，实际 %s", got.Status)
		} else if got.ErrorMessage != "ArgoCD 报告应用健康状态为 Degraded" {
			t.Fatalf("失败部署应写入健康状态失败原因，实际 %q", got.ErrorMessage)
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
