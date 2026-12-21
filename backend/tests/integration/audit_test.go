package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// waitForAuditLog 审计写入为异步（goroutine），轮询等待目标审计记录落库。
// 创建类路由的审计 resource_id 为空（响应体 ID 未回填），不能按 resource_id
// 匹配本次记录；退化为 action + created_at DESC 取最新一条，避免命中其他
// 测试留下的同 action 旧记录
func waitForAuditLog(t *testing.T, action string, resourceID string) model.AuditLog {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var entry model.AuditLog
		q := testDB.Where("action = ?", action)
		if resourceID != "" {
			q = q.Where("resource_id = ?", resourceID)
		}
		if err := q.Order("created_at DESC").First(&entry).Error; err == nil {
			return entry
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("5 秒内未找到审计记录 action=%s resource=%s", action, resourceID)
	return model.AuditLog{}
}

// 场景：写操作落审计日志（含操作人/资源/状态码），敏感字段打码，查询接口受权限控制
func TestAuditLogs(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)

	t.Run("环境创建落审计且密钥打码", func(t *testing.T) {
		resp := doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
			"name":            "audit-env",
			"k8s_cluster_url": "https://k8s-audit.example.com:6443",
			"kubeconfig":      fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
			"argocd_url":      argoSrv.URL,
			"argocd_token":    "super-secret-argo-token",
			"registry_url":    "registry.example.com/team",
		})
		requireEnvelope(t, resp, http.StatusCreated, 0)
		var env struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(resp.Body.Bytes()[strings.Index(resp.Body.String(), "{"):], &env)

		entry := waitForAuditLog(t, "environment.create", env.ID)
		if entry.ActorUsername != "admin-user" || entry.ActorRole != model.RoleAdmin {
			t.Fatalf("操作人不正确: %+v", entry)
		}
		if entry.StatusCode == nil || *entry.StatusCode != http.StatusCreated {
			t.Fatalf("状态码应记录 201: %+v", entry.StatusCode)
		}
		detail, _ := json.Marshal(entry.Detail)
		detailStr := string(detail)
		if strings.Contains(detailStr, "super-secret-argo-token") {
			t.Fatal("审计详情不得包含 ArgoCD Token 明文")
		}
		if strings.Contains(detailStr, "BEGIN") || strings.Contains(detailStr, "clusters:") {
			t.Fatal("审计详情不得包含 kubeconfig 内容")
		}
		if !strings.Contains(detailStr, "[REDACTED]") {
			t.Fatalf("敏感字段应被打码标记: %s", detailStr)
		}
	})

	t.Run("回滚操作落审计", func(t *testing.T) {
		appID, envID := createAppAndEnv(t, server, "audit-svc", "staging-audit", argoSrv.URL)
		targetID := createDeploymentAndWaitSuccess(t, server, developerTok, appID, envID, "v1.0.0")
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+targetID+"/rollback", developerTok, map[string]any{
			"reason": "审计回滚验证",
		}), http.StatusCreated, 0)
		entry := waitForAuditLog(t, "deployment.rollback", targetID)
		if entry.ActorUsername != "dev-user" {
			t.Fatalf("操作人不正确: %+v", entry)
		}
	})

	t.Run("查询接口权限与筛选", func(t *testing.T) {
		// developer 无 settings:view → 403
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/audit-logs", developerTok, nil), http.StatusForbidden, 40301)
		// admin 可查并按动作筛选
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/audit-logs?action=environment.create", adminTok, nil), http.StatusOK, 0)
		var result struct {
			Total int64 `json:"total"`
			Items []struct {
				Action string `json:"action"`
			} `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析审计列表失败: %v", err)
		}
		if result.Total < 1 || result.Items[0].Action != "environment.create" {
			t.Fatalf("按动作筛选不正确: total=%d", result.Total)
		}
		// 导出 CSV
		w := doRequest(t, server, http.MethodGet, "/api/v1/audit-logs/export", adminTok, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "text/csv") {
			t.Fatalf("导出应返回 CSV: code=%d type=%s", w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.HasPrefix(w.Body.String(), "time,actor,role,action") {
			t.Fatal("CSV 应包含表头")
		}
	})
}
