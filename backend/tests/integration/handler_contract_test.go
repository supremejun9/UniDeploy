package integration

// 三大 handler 的 HTTP 契约测试（评测 P0-3）：参数校验、认证/授权前置、
// 状态码与错误信封。基于 newTestServer 全量真实装配（真实服务+真实 DB），
// 断言路由层契约而非业务流程（业务流程由 deployment/takeover 专项测试覆盖）

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// doContractRequest 发送携带额外 header 的 JSON 请求（webhook 契约用）
func doContractRequest(t *testing.T, server *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if body != "" {
		req = httptest.NewRequest(method, path, strReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	return w
}

func strReader(s string) *strings.Reader { return strings.NewReader(s) }

func contractDeliveryMessage(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var env apiEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应非 JSON 信封: %v body=%s", err, w.Body.String())
	}
	return env.Message
}

// TestAuthHandlerContract 登录/改密/ws-ticket/登出的契约
func TestAuthHandlerContract(t *testing.T) {
	server := newTestServer(t)

	t.Run("登录缺字段400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/login", "",
			map[string]any{"username": "x"}), http.StatusBadRequest, 40001)
	})

	t.Run("登录未知用户401", func(t *testing.T) {
		w := doRequest(t, server, http.MethodPost, "/api/v1/login", "",
			map[string]any{"username": "no-such-user-contract", "password": "whatever1"})
		requireEnvelope(t, w, http.StatusUnauthorized, 40101)
	})

	t.Run("连续失败触发限流429", func(t *testing.T) {
		// limiter 键为账号+IP；独立用户名避免与其它用例共享计数
		username := fmt.Sprintf("limiter-contract-%d", time.Now().UnixNano())
		for i := 0; i < 5; i++ {
			doRequest(t, server, http.MethodPost, "/api/v1/login", "",
				map[string]any{"username": username, "password": "wrong-pass-1"})
		}
		w := doRequest(t, server, http.MethodPost, "/api/v1/login", "",
			map[string]any{"username": username, "password": "wrong-pass-1"})
		requireEnvelope(t, w, http.StatusTooManyRequests, 42901)
	})

	t.Run("改密未认证401", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/profile/password", "",
			map[string]any{"old_password": "a", "new_password": "b"}), http.StatusUnauthorized, 40101)
	})

	t.Run("改密缺字段400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPut, "/api/v1/profile/password", developerTok,
			map[string]any{"old_password": "a"}), http.StatusBadRequest, 40001)
	})

	t.Run("ws-ticket未认证401", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/ws-ticket", "",
			nil), http.StatusUnauthorized, 40101)
	})

	t.Run("ws-ticket票据服务未装配时500", func(t *testing.T) {
		// 契约语义：TicketStore 未装配（如未配 Redis 的装配缺口）时 fail-closed 拒绝签发，
		// 不降级为可预测票据
		w := doRequest(t, server, http.MethodGet, "/api/v1/ws-ticket", developerTok, nil)
		requireEnvelope(t, w, http.StatusInternalServerError, 50001)
		if !strings.Contains(w.Body.String(), "票据服务未初始化") {
			t.Fatalf("应明确拒绝而非降级: %s", w.Body.String())
		}
	})

	t.Run("登出无需认证返回200", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/logout", "", nil), http.StatusOK, 0)
	})
}

// TestDeploymentHandlerContract 部署入口的认证/归属/参数契约
func TestDeploymentHandlerContract(t *testing.T) {
	server := newTestServer(t)
	argocdSrv := startFakeArgoCDForDeploy(t)
	defer argocdSrv.Close()
	appID, envID := createAppAndEnv(t, server, "contract-app", "contract-env", argocdSrv.URL)
	// 非 owner 的另一个非 admin 用户（dev 域）：归属过滤 R01 语义
	otherTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a005", "ops3-user", model.RoleOps, 0)

	t.Run("未认证401", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", "",
			map[string]any{}), http.StatusUnauthorized, 40101)
	})

	t.Run("缺环境参数400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok,
			map[string]any{"application_id": appID}), http.StatusBadRequest, 40001)
	})

	t.Run("不可见应用统一404", func(t *testing.T) {
		// R01：目标应用不存在或无归属统一 404（不泄露存在性）
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", otherTok,
			map[string]any{"application_id": appID, "environment_id": envID, "image_tag": "v1"}),
			http.StatusNotFound, 40401)
	})

	t.Run("未知部署状态查询404", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet,
			"/api/v1/deployments/00000000-0000-0000-0000-00000000d001/status", developerTok, nil),
			http.StatusNotFound, 40401)
	})

	t.Run("回滚缺原因400", func(t *testing.T) {
		// 参数契约：Reason 必填先于资源存在性校验
		requireEnvelope(t, doRequest(t, server, http.MethodPost,
			"/api/v1/deployments/00000000-0000-0000-0000-00000000d001/rollback", developerTok,
			map[string]any{}), http.StatusBadRequest, 40001)
	})

	t.Run("未知部署回滚404", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost,
			"/api/v1/deployments/00000000-0000-0000-0000-00000000d001/rollback", developerTok,
			map[string]any{"reason": "contract-test"}), http.StatusNotFound, 40401)
	})
}

// TestTakeoverHandlerContract 接管入口的授权与参数契约
func TestTakeoverHandlerContract(t *testing.T) {
	server := newTestServer(t)

	t.Run("补登记仅管理员", func(t *testing.T) {
		w := doRequest(t, server, http.MethodPost, "/api/v1/takeover/items/it-1/register", developerTok,
			map[string]any{})
		requireEnvelope(t, w, http.StatusForbidden, 40301)
	})

	t.Run("execute空载荷400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/takeover/execute", adminTok,
			map[string]any{}), http.StatusBadRequest, 40001)
	})

	t.Run("preview空载荷400", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/takeover/preview", adminTok,
			map[string]any{}), http.StatusBadRequest, 40001)
	})

	t.Run("未知任务重试404", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost,
			"/api/v1/takeover/tasks/00000000-0000-0000-0000-0000000000a1/retry", adminTok,
			map[string]any{}), http.StatusNotFound, 40401)
	})
}

// TestWebhookReplayContract 验证重放防护在真实路由装配下的端到端行为（P1-1 接线）
func TestWebhookReplayContract(t *testing.T) {
	server := newTestServer(t, withWebhookToken("wh-tok"), withGitSecret("git-secret"))

	t.Run("ArgoCD同投递ID二次消费被拒", func(t *testing.T) {
		body := `{"application":{"metadata":{"name":"ut-app"}},"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"}}}`
		do := func() string {
			w := doContractRequest(t, server, http.MethodPost, "/api/v1/webhooks/argocd", body, map[string]string{
				"X-ArgoCD-Webhook-Token": "wh-tok",
				"X-GitHub-Delivery":      "contract-delivery-1",
			})
			return contractDeliveryMessage(t, w)
		}
		if msg := do(); msg == "duplicate delivery ignored" {
			t.Fatalf("首次投递不应被判重放: %s", msg)
		}
		if msg := do(); msg != "duplicate delivery ignored" {
			t.Fatalf("同投递 ID 二次消费应被拒绝，实际: %s", msg)
		}
	})

	t.Run("GitWebhook有效签名+同投递ID去重", func(t *testing.T) {
		body := `{"ref":"refs/heads/main","after":"abc123","repository":{"clone_url":"https://git.example.com/team/repo.git"}}`
		mac := hmac.New(sha256.New, []byte("git-secret"))
		mac.Write([]byte(body))
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

		do := func() string {
			w := doContractRequest(t, server, http.MethodPost, "/api/v1/webhooks/git", body, map[string]string{
				"X-Hub-Signature-256": sig,
				"X-GitHub-Delivery":   "contract-delivery-2",
			})
			return contractDeliveryMessage(t, w)
		}
		if msg := do(); msg == "duplicate delivery ignored" {
			t.Fatalf("首次投递不应被判重放: %s", msg)
		}
		if msg := do(); msg != "duplicate delivery ignored" {
			t.Fatalf("重放应被拒绝，实际: %s", msg)
		}
	})
}
