package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// fakeAuditRepo 收集审计写入的内存实现：RecordAudit 在请求内同步调用，
// 通过 channel 把 entry 交还测试断言
type fakeAuditRepo struct {
	ch chan *model.AuditLog
}

func newFakeAuditRepo() *fakeAuditRepo {
	return &fakeAuditRepo{ch: make(chan *model.AuditLog, 16)}
}

func (f *fakeAuditRepo) RecordAudit(_ context.Context, _ string, entry *model.AuditLog) error {
	f.ch <- entry
	return nil
}

// waitEntry 等待一条审计记录，超时判定为未产生审计
func (f *fakeAuditRepo) waitEntry(t *testing.T) *model.AuditLog {
	t.Helper()
	select {
	case entry := <-f.ch:
		return entry
	case <-time.After(2 * time.Second):
		t.Fatal("等待审计记录超时")
		return nil
	}
}

// assertNoEntry 确认缓冲中已无待读取的审计记录（调用前需给异步写入留出时间）
func (f *fakeAuditRepo) assertNoEntry(t *testing.T) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	select {
	case entry := <-f.ch:
		t.Fatalf("不应产生审计记录，实际: action=%s", entry.Action)
	default:
	}
}

// newAuditTestRouter 按注册模板挂审计中间件与业务路由（tpl 用 gin :param 风格）
func newAuditTestRouter(repo *fakeAuditRepo, method, tpl string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Audit(repo))
	r.Handle(method, tpl, func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r
}

// doAuditRequest 以登录用户身份发起请求（模拟 Auth 中间件注入的上下文）
func doAuditRequest(t *testing.T, r *gin.Engine, method, path, body string) {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
}

// TestAuditNewRoutes 新增审计条目：每个漂移路由都应产生动作/资源类型正确的审计记录
func TestAuditNewRoutes(t *testing.T) {
	cases := []struct {
		name                string
		method              string
		tpl                 string
		path                string
		wantAction          string
		wantResourceType    string
		wantResourceID      string
		wantResourceIDEmpty bool
	}{
		{name: "takeover execute", method: http.MethodPost, tpl: "/api/v1/takeover/execute", path: "/api/v1/takeover/execute",
			wantAction: "takeover.execute", wantResourceType: "takeover_task", wantResourceIDEmpty: true},
		{name: "takeover task retry", method: http.MethodPost, tpl: "/api/v1/takeover/tasks/:id/retry", path: "/api/v1/takeover/tasks/t-1/retry",
			wantAction: "takeover.task_retry", wantResourceType: "takeover_task", wantResourceID: "t-1"},
		{name: "takeover item register", method: http.MethodPost, tpl: "/api/v1/takeover/items/:itemID/register", path: "/api/v1/takeover/items/i-9/register",
			wantAction: "takeover.register", wantResourceType: "takeover_item", wantResourceID: "i-9"},
		{name: "takeover item sync", method: http.MethodPost, tpl: "/api/v1/takeover/items/:itemID/sync", path: "/api/v1/takeover/items/i-9/sync",
			wantAction: "takeover.sync", wantResourceType: "takeover_item", wantResourceID: "i-9"},
		{name: "takeover task register-failed", method: http.MethodPost, tpl: "/api/v1/takeover/tasks/:id/register-failed", path: "/api/v1/takeover/tasks/t-1/register-failed",
			wantAction: "takeover.register_failed", wantResourceType: "takeover_task", wantResourceID: "t-1"},
		{name: "settings webhooks", method: http.MethodPut, tpl: "/api/v1/settings/webhooks", path: "/api/v1/settings/webhooks",
			wantAction: "setting.update_webhooks", wantResourceType: "setting", wantResourceIDEmpty: true},
		{name: "gitlab repo create", method: http.MethodPost, tpl: "/api/v1/settings/gitlab/repos", path: "/api/v1/settings/gitlab/repos",
			wantAction: "gitlab_repo.create", wantResourceType: "gitlab_repo", wantResourceIDEmpty: true},
		{name: "gitlab repo update", method: http.MethodPut, tpl: "/api/v1/settings/gitlab/repos/:id", path: "/api/v1/settings/gitlab/repos/g-1",
			wantAction: "gitlab_repo.update", wantResourceType: "gitlab_repo", wantResourceID: "g-1"},
		{name: "gitlab repo delete", method: http.MethodDelete, tpl: "/api/v1/settings/gitlab/repos/:id", path: "/api/v1/settings/gitlab/repos/g-1",
			wantAction: "gitlab_repo.delete", wantResourceType: "gitlab_repo", wantResourceID: "g-1"},
		{name: "base image create", method: http.MethodPost, tpl: "/api/v1/settings/base-images", path: "/api/v1/settings/base-images",
			wantAction: "base_image.create", wantResourceType: "setting", wantResourceIDEmpty: true},
		{name: "base image update", method: http.MethodPut, tpl: "/api/v1/settings/base-images/:id", path: "/api/v1/settings/base-images/b-1",
			wantAction: "base_image.update", wantResourceType: "setting", wantResourceID: "b-1"},
		{name: "base image delete", method: http.MethodDelete, tpl: "/api/v1/settings/base-images/:id", path: "/api/v1/settings/base-images/b-1",
			wantAction: "base_image.delete", wantResourceType: "setting", wantResourceID: "b-1"},
		{name: "application template-values", method: http.MethodPut, tpl: "/api/v1/applications/:id/template-values", path: "/api/v1/applications/a-1/template-values",
			wantAction: "application.update_template_values", wantResourceType: "application", wantResourceID: "a-1"},
		{name: "application deployment-config", method: http.MethodPut, tpl: "/api/v1/applications/:id/deployment-config", path: "/api/v1/applications/a-1/deployment-config",
			wantAction: "application.update_deployment_config", wantResourceType: "application", wantResourceID: "a-1"},
		{name: "pipeline nodes", method: http.MethodPut, tpl: "/api/v1/pipelines/:id/nodes", path: "/api/v1/pipelines/p-1/nodes",
			wantAction: "pipeline.configure_nodes", wantResourceType: "pipeline", wantResourceID: "p-1"},
		{name: "pipeline run cancel", method: http.MethodPost, tpl: "/api/v1/pipeline-runs/:id/cancel", path: "/api/v1/pipeline-runs/r-1/cancel",
			wantAction: "pipeline_run.cancel", wantResourceType: "pipeline_run", wantResourceID: "r-1"},
		{name: "pipeline run retry", method: http.MethodPost, tpl: "/api/v1/pipeline-runs/:id/retry", path: "/api/v1/pipeline-runs/r-1/retry",
			wantAction: "pipeline_run.retry", wantResourceType: "pipeline_run", wantResourceID: "r-1"},
		{name: "artifact repository create", method: http.MethodPost, tpl: "/api/v1/artifact-repositories", path: "/api/v1/artifact-repositories",
			wantAction: "artifact_repository.create", wantResourceType: "artifact_repository", wantResourceIDEmpty: true},
		{name: "artifact repository delete", method: http.MethodDelete, tpl: "/api/v1/artifact-repositories/:id", path: "/api/v1/artifact-repositories/ar-1",
			wantAction: "artifact_repository.delete", wantResourceType: "artifact_repository", wantResourceID: "ar-1"},
		{name: "artifact upload", method: http.MethodPost, tpl: "/api/v1/artifact-repositories/:id/artifacts", path: "/api/v1/artifact-repositories/ar-1/artifacts",
			wantAction: "artifact.upload", wantResourceType: "artifact", wantResourceID: "ar-1"},
		{name: "artifact delete", method: http.MethodDelete, tpl: "/api/v1/artifacts/:id", path: "/api/v1/artifacts/at-1",
			wantAction: "artifact.delete", wantResourceType: "artifact", wantResourceID: "at-1"},
		{name: "application restart", method: http.MethodPost, tpl: "/api/v1/applications/:id/restart", path: "/api/v1/applications/a-1/restart",
			wantAction: "application.restart", wantResourceType: "application", wantResourceID: "a-1"},
		{name: "application gitops sync-policy", method: http.MethodPut, tpl: "/api/v1/applications/:id/gitops/sync-policy", path: "/api/v1/applications/a-1/gitops/sync-policy",
			wantAction: "application.update_sync_policy", wantResourceType: "application", wantResourceID: "a-1"},
		{name: "application pod delete", method: http.MethodDelete, tpl: "/api/v1/applications/:id/pods/:namespace/:name", path: "/api/v1/applications/a-1/pods/ns-1/pod-1",
			wantAction: "pod.delete", wantResourceType: "pod", wantResourceID: "a-1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newFakeAuditRepo()
			r := newAuditTestRouter(repo, tc.method, tc.tpl)
			doAuditRequest(t, r, tc.method, tc.path, `{"name":"demo"}`)

			entry := repo.waitEntry(t)
			if entry.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", entry.Action, tc.wantAction)
			}
			if entry.ResourceType != tc.wantResourceType {
				t.Fatalf("resource_type = %q, want %q", entry.ResourceType, tc.wantResourceType)
			}
			if tc.wantResourceIDEmpty {
				if entry.ResourceID != "" {
					t.Fatalf("resource_id = %q, want 空", entry.ResourceID)
				}
			} else if entry.ResourceID != tc.wantResourceID {
				t.Fatalf("resource_id = %q, want %q", entry.ResourceID, tc.wantResourceID)
			}
		})
	}
}

// TestAuditRegistrySWRRemoved 死条目删除后，registry-swr / graduate / sync-templates 请求不再保留死条目
func TestAuditRegistrySWRRemoved(t *testing.T) {
	for _, dead := range []string{
		"PUT /api/v1/settings/registry-swr",
		"POST /api/v1/applications/:id/graduate",
		"POST /api/v1/settings/gitlab/repos/:id/sync-templates",
	} {
		if _, ok := auditRoutes[dead]; ok {
			t.Fatalf("%s 已在 router 中移除，审计表不应保留死条目", dead)
		}
	}
	repo := newFakeAuditRepo()
	r := newAuditTestRouter(repo, http.MethodPut, "/api/v1/settings/registry-swr")
	doAuditRequest(t, r, http.MethodPut, "/api/v1/settings/registry-swr", "")
	repo.assertNoEntry(t)
}

// TestAuditExistingRoutesUnchanged 既有条目回归：动作/资源类型/资源 ID 提取不变
func TestAuditExistingRoutesUnchanged(t *testing.T) {
	cases := []struct {
		name             string
		method           string
		tpl              string
		path             string
		body             string
		wantAction       string
		wantResourceType string
		wantResourceID   string
	}{
		{name: "deployment create", method: http.MethodPost, tpl: "/api/v1/deployments", path: "/api/v1/deployments",
			wantAction: "deployment.create", wantResourceType: "deployment"},
		{name: "deployment rollback", method: http.MethodPost, tpl: "/api/v1/deployments/:id/rollback", path: "/api/v1/deployments/d-1/rollback",
			wantAction: "deployment.rollback", wantResourceType: "deployment", wantResourceID: "d-1"},
		{name: "setting notifications", method: http.MethodPut, tpl: "/api/v1/settings/notifications", path: "/api/v1/settings/notifications",
			wantAction: "setting.update_notifications", wantResourceType: "setting"},
		{name: "token delete", method: http.MethodDelete, tpl: "/api/v1/tokens/:id", path: "/api/v1/tokens/tk-1",
			wantAction: "token.delete", wantResourceType: "api_token", wantResourceID: "tk-1"},
		{name: "pod network-test namespace/name 资源 ID", method: http.MethodPost, tpl: "/api/v1/pods/:namespace/:name/network-test", path: "/api/v1/pods/ns-1/pod-1/network-test",
			wantAction: "pod.network_test", wantResourceType: "pod", wantResourceID: "ns-1/pod-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newFakeAuditRepo()
			r := newAuditTestRouter(repo, tc.method, tc.tpl)
			doAuditRequest(t, r, tc.method, tc.path, tc.body)

			entry := repo.waitEntry(t)
			if entry.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", entry.Action, tc.wantAction)
			}
			if entry.ResourceType != tc.wantResourceType {
				t.Fatalf("resource_type = %q, want %q", entry.ResourceType, tc.wantResourceType)
			}
			if entry.ResourceID != tc.wantResourceID {
				t.Fatalf("resource_id = %q, want %q", entry.ResourceID, tc.wantResourceID)
			}
		})
	}
}

// TestAuditWebhookSecretRedacted 出站 Webhook 配置含 secret，请求体摘要必须打码
func TestAuditWebhookSecretRedacted(t *testing.T) {
	repo := newFakeAuditRepo()
	r := newAuditTestRouter(repo, http.MethodPut, "/api/v1/settings/webhooks")
	body := `{"url":"https://example.com/hook","secret":"top-secret"}`
	doAuditRequest(t, r, http.MethodPut, "/api/v1/settings/webhooks", body)

	entry := repo.waitEntry(t)
	raw, err := json.Marshal(entry.Detail)
	if err != nil {
		t.Fatalf("detail 序列化失败: %v", err)
	}
	if strings.Contains(string(raw), "top-secret") {
		t.Fatalf("审计摘要泄露 secret: %s", raw)
	}
	if !strings.Contains(string(raw), redactedValue) {
		t.Fatalf("secret 字段应被打码为 %s: %s", redactedValue, raw)
	}
}

// 评测 P1-2 盲区修补：改密/成员增删/流水线节点审批必须产生审计
func TestAuditBlindSpotRoutes(t *testing.T) {
	t.Run("改密留痕且密码打码", func(t *testing.T) {
		repo := newFakeAuditRepo()
		r := newAuditTestRouter(repo, http.MethodPut, "/api/v1/profile/password")
		doAuditRequest(t, r, http.MethodPut, "/api/v1/profile/password",
			`{"old_password":"Old@123","new_password":"New@456"}`)
		entry := repo.waitEntry(t)
		if entry.Action != "profile.change_password" || entry.ResourceType != "profile" {
			t.Fatalf("审计动作不符: %+v", entry)
		}
		if entry.Detail == nil {
			t.Fatalf("Detail 应为请求体摘要: %+v", entry.Detail)
		} else if entry.Detail["new_password"] != redactedValue || entry.Detail["old_password"] != redactedValue {
			t.Fatalf("密码未打码: %+v", entry.Detail)
		}
		repo.assertNoEntry(t)
	})

	t.Run("应用成员增删留痕", func(t *testing.T) {
		repo := newFakeAuditRepo()
		r := newAuditTestRouter(repo, http.MethodPost, "/api/v1/applications/:id/members")
		doAuditRequest(t, r, http.MethodPost, "/api/v1/applications/a-1/members", `{"user_id":"u2"}`)
		entry := repo.waitEntry(t)
		if entry.Action != "application.add_member" || entry.ResourceID != "a-1" {
			t.Fatalf("成员新增审计不符: %+v", entry)
		}

		r2 := newAuditTestRouter(repo, http.MethodDelete, "/api/v1/applications/:id/members/:userId")
		doAuditRequest(t, r2, http.MethodDelete, "/api/v1/applications/a-1/members/u2", "")
		entry = repo.waitEntry(t)
		if entry.Action != "application.remove_member" || entry.ResourceID != "a-1" {
			t.Fatalf("成员移除审计不符: %+v", entry)
		}
		repo.assertNoEntry(t)
	})

	t.Run("流水线节点审批留痕", func(t *testing.T) {
		repo := newFakeAuditRepo()
		r := newAuditTestRouter(repo, http.MethodPost, "/api/v1/pipeline-runs/:id/nodes/:nodeRunId/approval/approve")
		doAuditRequest(t, r, http.MethodPost, "/api/v1/pipeline-runs/run-1/nodes/nr-7/approval/approve", `{}`)
		entry := repo.waitEntry(t)
		if entry.Action != "approval.node_approve" || entry.ResourceType != "pipeline_approval" {
			t.Fatalf("节点审批审计不符: %+v", entry)
		}
		if entry.ResourceID != "nr-7" {
			t.Fatalf("资源 ID 应取节点运行 ID（nodeRunId）: %s", entry.ResourceID)
		}
	})
}

// 启动覆盖 diff：未同步审计表且未豁免的写路由必须被列出
func TestValidateAuditCoverage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/v1/applications", func(c *gin.Context) {})       // 已审计
	r.POST("/api/v1/logout", func(c *gin.Context) {})             // 显式豁免
	r.GET("/api/v1/applications", func(c *gin.Context) {})        // 只读不算
	r.POST("/api/v1/brand-new-write", func(c *gin.Context) {})    // 漂移路由
	r.PUT("/api/v1/another-missing/:id", func(c *gin.Context) {}) // 漂移路由

	missing := ValidateAuditCoverage(r.Routes())
	if len(missing) != 2 {
		t.Fatalf("应恰好发现 2 条脱审路由，实际 %v", missing)
	}
	set := map[string]bool{}
	for _, m := range missing {
		set[m] = true
	}
	if !set["POST /api/v1/brand-new-write"] || !set["PUT /api/v1/another-missing/:id"] {
		t.Fatalf("漂移路由清单不符: %v", missing)
	}
}

// TestAuditBodyPassthrough 审计摘要只消费前缀，但请求体必须完整交还 handler：
// 历史实现把 Body 换成 64KB 截断缓冲，>64KB 的制品 multipart 与大 JSON 会在
// handler 侧解析失败（实测制品上传 400「缺少制品文件」）
func TestAuditBodyPassthrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newFakeAuditRepo()
	r := gin.New()
	r.Use(Audit(repo))
	r.POST("/api/v1/artifact-repositories/:id/artifacts", func(c *gin.Context) {
		fh, err := c.FormFile("file")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"name": fh.Filename, "size": fh.Size})
	})
	r.POST("/api/v1/deployments", func(c *gin.Context) {
		var payload struct {
			Notes string `json:"notes"`
		}
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"notes_len": len(payload.Notes)})
	})

	payload := bytes.Repeat([]byte("a"), 128<<10)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", "release.tar.gz")
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("写入文件段失败: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("关闭 multipart 失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/artifact-repositories/r-1/artifacts", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("128KB multipart 上传应成功，实际 %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if got.Size != int64(len(payload)) {
		t.Fatalf("handler 收到的文件被截断: want %d, got %d", len(payload), got.Size)
	}

	notes := strings.Repeat("x", 100<<10)
	body := `{"notes":"` + notes + `"}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("100KB JSON 应成功，实际 %d: %s", w2.Code, w2.Body.String())
	}
	var got2 struct {
		NotesLen int `json:"notes_len"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &got2); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if got2.NotesLen != len(notes) {
		t.Fatalf("JSON 请求体被截断: want %d, got %d", len(notes), got2.NotesLen)
	}
}

// TestAuditApplicationSecretDataRedacted P0-1：业务 Secret 创建/更新路由必须整段脱敏 data，
// 任意键名（如 DATABASE_URL / JWT_SIGNING_KEY）的明文值严禁进入审计记录，仅保留排序键名 data_keys。
func TestAuditApplicationSecretDataRedacted(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		tpl        string
		path       string
		wantAction string
	}{
		{
			name:       "create secret",
			method:     http.MethodPost,
			tpl:        "/api/v1/applications/:id/secrets",
			path:       "/api/v1/applications/app-1/secrets",
			wantAction: "application.create_secret",
		},
		{
			name:       "update secret",
			method:     http.MethodPut,
			tpl:        "/api/v1/applications/:id/secrets/:secretId",
			path:       "/api/v1/applications/app-1/secrets/sec-1",
			wantAction: "application.update_secret",
		},
	}

	payload := `{"environment_id":"env-1","secret_name":"app-biz-secret","data":{"JWT_SIGNING_KEY":"eyJhbGciOiJIUzI1NiJ9.super-secret-jwt","DATABASE_URL":"postgres://admin:UltraSecretP@ss@10.0.0.5:5432/prod","STRIPE_LIVE":"sk_live_987654321"}}`
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newFakeAuditRepo()
			r := newAuditTestRouter(repo, tc.method, tc.tpl)
			doAuditRequest(t, r, tc.method, tc.path, payload)

			entry := repo.waitEntry(t)
			if entry.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q", entry.Action, tc.wantAction)
			}
			raw, err := json.Marshal(entry.Detail)
			if err != nil {
				t.Fatalf("marshal detail failed: %v", err)
			}
			rawStr := string(raw)
			for _, leaked := range []string{
				"super-secret-jwt",
				"UltraSecretP@ss",
				"postgres://admin",
				"sk_live_987654321",
			} {
				if strings.Contains(rawStr, leaked) {
					t.Fatalf("审计详情泄露业务 Secret 明文 %q: %s", leaked, rawStr)
				}
			}
			if entry.Detail["data"] != redactedValue {
				t.Fatalf("entry.Detail[data] = %#v, want %q", entry.Detail["data"], redactedValue)
			}
			keys, ok := entry.Detail["data_keys"].([]string)
			if !ok {
				t.Fatalf("entry.Detail[data_keys] 类型不符: %#v", entry.Detail["data_keys"])
			}
			wantKeys := []string{"DATABASE_URL", "JWT_SIGNING_KEY", "STRIPE_LIVE"}
			if len(keys) != len(wantKeys) {
				t.Fatalf("data_keys = %v, want %v", keys, wantKeys)
			}
			for i, wk := range wantKeys {
				if keys[i] != wk {
					t.Fatalf("data_keys[%d] = %q, want %q (all=%v)", i, keys[i], wk, keys)
				}
			}
			if entry.Detail["environment_id"] != "env-1" {
				t.Fatalf("非敏感元数据 environment_id 应保留: %#v", entry.Detail["environment_id"])
			}
		})
	}
}
