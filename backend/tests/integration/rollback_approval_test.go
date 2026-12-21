package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
)

// createRollbackApprovalEnv 创建审批环境并指定回滚审批开关
func createRollbackApprovalEnv(t *testing.T, server *gin.Engine, name string, argocdURL string, rollbackRequireApproval bool) string {
	t.Helper()
	body := map[string]any{
		"name":              name,
		"k8s_cluster_url":   "https://k8s-" + name + ".example.com:6443",
		"kubeconfig":        fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":        argocdURL,
		"argocd_token":      "fake-argo-token",
		"registry_url":      "registry.example.com/team",
		"require_approval":  true,
		"default_approvers": []string{"admin-user"},
		// 生产判定只认显式标记（E-14）：prod-* 用例显式给出
		"is_production": strings.Contains(strings.ToLower(name), "prod"),
	}
	if rollbackRequireApproval {
		body["rollback_require_approval"] = true
	}
	resp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, body), http.StatusCreated, 0)
	var env struct {
		ID                      string `json:"id"`
		RollbackRequireApproval bool   `json:"rollback_require_approval"`
	}
	if err := json.Unmarshal(resp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}
	if env.RollbackRequireApproval != rollbackRequireApproval {
		t.Fatalf("rollback_require_approval 应为 %v，实际 %v", rollbackRequireApproval, env.RollbackRequireApproval)
	}
	return env.ID
}

// approveToSuccess 走完整审批流拿到一条 success 记录（作为回滚目标）
func approveToSuccess(t *testing.T, server *gin.Engine, appID string, envID string, tag string) string {
	t.Helper()
	recordID := createPendingApprovalDeployment(t, server, appID, envID, tag)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)
	waitForDeploymentStatus(t, server, developerTok, recordID, model.DeploymentStatusSuccess)
	return recordID
}

// 场景 1+2：审批环境默认 rollback_require_approval=false——
// ops 回滚免审批直接执行（MTTR 快速通道），developer 仍被拒绝
func TestRollbackWithoutApproval(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "rb-free-svc", "staging-rbf", argoSrv.URL)
	envID := createRollbackApprovalEnv(t, server, "prod-rbf", argoSrv.URL, false)

	targetID := approveToSuccess(t, server, appID, envID, "v1.0.1")

	t.Run("ops 回滚免审批直接执行", func(t *testing.T) {
		opsToken, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
		// R01 归属模型：ops 非成员不可回滚他人应用，先由 owner 授权为成员
		addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a003", "member")
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", opsToken, map[string]any{
			"reason": "v1.0.1 接口 5xx 激增，立即回退",
		}), http.StatusCreated, 0)
		var record struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			Description string `json:"description"`
			Operator    string `json:"operator"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析回滚记录失败: %v", err)
		}
		// 免审批回滚应直接进入 pending 执行，而非等待审批
		if record.Status != model.DeploymentStatusPending {
			t.Fatalf("免审批回滚应直接为 pending，实际 %s", record.Status)
		}
		// 审计保留：reason 落 description，操作人可追溯
		if record.Description == "" || record.Operator != "ops-user" {
			t.Fatalf("回滚审计信息不完整: desc=%q operator=%q", record.Description, record.Operator)
		}
		if env2 := doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", opsToken, nil); env2.Code != http.StatusNotFound {
			t.Fatalf("免审批回滚不应产生审批单，实际业务码 %d", env2.Code)
		}
		waitForDeploymentStatus(t, server, opsToken, record.ID, model.DeploymentStatusSuccess)
	})

	t.Run("developer 对生产回滚仍被拒绝", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
			"reason": "developer 无权直接回滚生产",
		}), http.StatusForbidden, 40301)
	})
}

// 场景 3：rollback_require_approval=true 的强管控环境——
// developer 可发起回滚申请（进入审批流），ops 回滚同样需要审批
func TestRollbackWithApproval(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "rb-strict-svc", "staging-rbs", argoSrv.URL)
	envID := createRollbackApprovalEnv(t, server, "prod-rbs", argoSrv.URL, true)

	targetID := approveToSuccess(t, server, appID, envID, "v2.0.1")

	t.Run("developer 可发起回滚申请", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
			"reason": "v2.0.1 内存泄漏，申请回退",
		}), http.StatusCreated, 0)
		var record struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析回滚记录失败: %v", err)
		}
		if record.Status != model.DeploymentStatusPendingApproval {
			t.Fatalf("强管控环境回滚应进入 pending_approval，实际 %s", record.Status)
		}
		approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", developerTok, nil), http.StatusOK, 0)
		var approval struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(approvalEnv.Data, &approval)
		if approval.Status != "pending" {
			t.Fatalf("回滚审批单应为 pending，实际 %s", approval.Status)
		}
		// 拒绝释放互斥，供后续用例
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+record.ID+"/approval/reject", adminTok, map[string]any{
			"comment": "测试清理",
		}), http.StatusOK, 0)
	})

	t.Run("ops 回滚同样走审批", func(t *testing.T) {
		opsToken, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a003", "ops-user", model.RoleOps, 0)
		// R01 归属模型：ops 非成员不可回滚他人应用，先由 owner 授权为成员
		addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a003", "member")
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", opsToken, map[string]any{
			"reason": "强管控环境运维回滚仍需审批",
		}), http.StatusCreated, 0)
		var record struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析回滚记录失败: %v", err)
		}
		if record.Status != model.DeploymentStatusPendingApproval {
			t.Fatalf("强管控环境 ops 回滚应进入 pending_approval，实际 %s", record.Status)
		}
	})
}
