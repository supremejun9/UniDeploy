package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// fakeAuditRepo 收集审计写入的内存实现：Create 在中间件的异步 goroutine 中调用，
// 通过 channel 把 entry 交还测试断言
type fakeAuditRepo struct {
	ch chan *model.AuditLog
}

func newFakeAuditRepo() *fakeAuditRepo {
	return &fakeAuditRepo{ch: make(chan *model.AuditLog, 16)}
}

func (f *fakeAuditRepo) Create(_ context.Context, entry *model.AuditLog) error {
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
		{name: "takeover task rollback", method: http.MethodPost, tpl: "/api/v1/takeover/tasks/:id/rollback", path: "/api/v1/takeover/tasks/t-1/rollback",
			wantAction: "takeover.task_rollback", wantResourceType: "takeover_task", wantResourceID: "t-1"},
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

// TestAuditRegistrySWRRemoved 死条目删除后，registry-swr 请求不再产生审计记录
func TestAuditRegistrySWRRemoved(t *testing.T) {
	if _, ok := auditRoutes["PUT /api/v1/settings/registry-swr"]; ok {
		t.Fatal("PUT /api/v1/settings/registry-swr 已在 router 中移除，审计表不应保留死条目")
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
