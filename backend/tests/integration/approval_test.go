package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// createApprovalEnv 创建开启审批流的环境并返回环境 ID（审批人列表为 admin-user）
func createApprovalEnv(t *testing.T, server *gin.Engine, name string, argocdURL string) string {
	t.Helper()
	resp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":              name,
		"k8s_cluster_url":   "https://k8s-" + name + ".example.com:6443",
		"kubeconfig":        fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":        argocdURL,
		"argocd_token":      "fake-argo-token",
		"registry_url":      "registry.example.com/team",
		"require_approval":  true,
		"default_approvers": []string{"admin-user"},
	}), http.StatusCreated, 0)
	var env struct {
		ID              string `json:"id"`
		RequireApproval bool   `json:"require_approval"`
	}
	if err := json.Unmarshal(resp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}
	if !env.RequireApproval {
		t.Fatal("环境应开启 require_approval")
	}
	return env.ID
}

func createPendingApprovalDeployment(t *testing.T, server *gin.Engine, appID string, envID string, tag string) string {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      tag,
		"description":    "发版申请",
	}), http.StatusCreated, 0)
	var record struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(env.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	if record.Status != "pending_approval" {
		t.Fatalf("审批环境部署初始状态应为 pending_approval，实际 %s", record.Status)
	}
	approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+record.ID+"/approval", developerTok, nil), http.StatusOK, 0)
	var approval struct {
		Status    string    `json:"status"`
		Approvers []string  `json:"approvers"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(approvalEnv.Data, &approval); err != nil {
		t.Fatalf("解析审批单失败: %v", err)
	}
	if approval.Status != "pending" {
		t.Fatalf("审批单初始状态应为 pending，实际 %s", approval.Status)
	}
	// 单级路径 approvers 来自 default_approvers；链模式（R22）为全链成员并集，仅断言非空
	if len(approval.Approvers) == 0 {
		t.Fatalf("审批人列表不正确: %v", approval.Approvers)
	}
	if approval.ExpiresAt.IsZero() || time.Until(approval.ExpiresAt) <= 0 {
		t.Fatalf("expires_at 应在未来: %v", approval.ExpiresAt)
	}
	return record.ID
}

func TestApprovalFlow(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "approval-svc", "staging-approval-base", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-approval", argoSrv.URL)

	opsToken, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	// R01 归属模型：非成员先被 404 拦截，需 owner 授权为成员后才能测到 403 审批人判定
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")

	t.Run("developer 发起审批部署", func(t *testing.T) {
		// developer 在开启审批的环境上可以发起（无需 ops/admin），审批人来自环境配置
		firstID := createPendingApprovalDeployment(t, server, appID, envID, "v1.2.3")
		if firstID == "" {
			t.Fatal("应创建部署记录")
		}
		// 拒绝该申请以释放 app+env 在途部署互斥（部分唯一索引），供后续用例继续发起
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+firstID+"/approval/reject", adminTok, map[string]any{
			"comment": "测试用例清理",
		}), http.StatusOK, 0)
	})

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.2.4")

	t.Run("非审批人操作返回 403", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", opsToken, map[string]any{}), http.StatusForbidden, 40301)
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/reject", opsToken, map[string]any{
			"comment": "not approver",
		}), http.StatusForbidden, 40301)
	})

	t.Run("审批通过后自动执行部署", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
			"comment": "LGTM",
		}), http.StatusOK, 0)
		var record struct {
			Status          string `json:"status"`
			DurationSeconds *int   `json:"duration_seconds"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析部署记录失败: %v", err)
		}
		// 审批单状态
		approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/approval", adminTok, nil), http.StatusOK, 0)
		var approval struct {
			Status     string `json:"status"`
			ApprovedBy string `json:"approved_by"`
			Comment    string `json:"comment"`
		}
		if err := json.Unmarshal(approvalEnv.Data, &approval); err != nil {
			t.Fatalf("解析审批单失败: %v", err)
		}
		if approval.Status != "approved" || approval.ApprovedBy != "admin-user" {
			t.Fatalf("审批单状态不正确: %+v", approval)
		}
		// 部署被自动执行并最终成功（fake ArgoCD 立即 Healthy/Synced）
		waitForDeploymentStatus(t, server, developerTok, recordID, "success")
		if record.DurationSeconds != nil {
			t.Fatalf("刚批准时耗时不应已写入，实际 %v", *record.DurationSeconds)
		}
	})

	t.Run("拒绝后记录标记 rejected", func(t *testing.T) {
		rejectID := createPendingApprovalDeployment(t, server, appID, envID, "v1.2.5")
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+rejectID+"/approval/reject", adminTok, map[string]any{
			"comment": "镜像版本不正确，请重新构建",
		}), http.StatusOK, 0)
		var record struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(env.Data, &record); err != nil {
			t.Fatalf("解析部署记录失败: %v", err)
		}
		if record.Status != "rejected" {
			t.Fatalf("拒绝后状态应为 rejected，实际 %s", record.Status)
		}
		// 已处理的审批单不能重复操作
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+rejectID+"/approval/approve", adminTok, map[string]any{}), http.StatusConflict, 40901)
		// 审批单状态与拒绝人
		approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+rejectID+"/approval", developerTok, nil), http.StatusOK, 0)
		var approval struct {
			Status     string  `json:"status"`
			RejectedBy string  `json:"rejected_by"`
			Comment    *string `json:"comment"`
		}
		if err := json.Unmarshal(approvalEnv.Data, &approval); err != nil {
			t.Fatalf("解析审批单失败: %v", err)
		}
		if approval.Status != "rejected" || approval.RejectedBy != "admin-user" || approval.Comment == nil || *approval.Comment != "镜像版本不正确，请重新构建" {
			t.Fatalf("审批单拒绝信息不正确: %+v", approval)
		}
	})

	t.Run("不存在的部署查询审批返回 404", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/00000000-0000-0000-0000-000000000000/approval", developerTok, nil), http.StatusNotFound, 40401)
	})
}

// 环境指派的审批人即使不是应用成员，也能在待审批列表看到并处理指派给自己的审批单；
// 其他非成员仍不可见，审批人也不因此获得该应用其余部署接口的访问
func TestApprovalVisibleToAssignedNonMemberApprover(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "approval-nonmember-svc", "staging-approval-nonmember", argoSrv.URL)
	envResp := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/environments", adminTok, map[string]any{
		"name":              "prod-approval-nonmember",
		"k8s_cluster_url":   "https://k8s-prod-approval-nonmember.example.com:6443",
		"kubeconfig":        fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		"argocd_url":        argoSrv.URL,
		"argocd_token":      "fake-argo-token",
		"registry_url":      "registry.example.com/team",
		"require_approval":  true,
		"default_approvers": []string{"ops3-user"},
	}), http.StatusCreated, 0)
	var env struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envResp.Data, &env); err != nil {
		t.Fatalf("解析环境失败: %v", err)
	}
	recordID := createPendingApprovalDeployment(t, server, appID, env.ID, "v3.0.0")

	approverTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a005", "ops3-user", model.RoleOps, 0)
	outsiderTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)

	pendingIDs := func(tok string) map[string]bool {
		resp := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments?status=pending_approval&page_size=100", tok, nil), http.StatusOK, 0)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(resp.Data, &page); err != nil {
			t.Fatalf("解析部署列表失败: %v", err)
		}
		ids := map[string]bool{}
		for _, item := range page.Items {
			ids[item.ID] = true
		}
		return ids
	}

	if !pendingIDs(approverTok)[recordID] {
		t.Fatal("被指派的审批人应在待审批列表看到该审批单")
	}
	if pendingIDs(outsiderTok)[recordID] {
		t.Fatal("非成员且非审批人不应看到该审批单")
	}
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/approval", approverTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/approval", outsiderTok, nil), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", outsiderTok, map[string]any{}), http.StatusNotFound, 40401)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", approverTok, nil), http.StatusNotFound, 40401)

	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", approverTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")
	if pendingIDs(approverTok)[recordID] {
		t.Fatal("审批完成后非成员审批人不应继续看到该记录")
	}
}

func TestApprovalAutoExpire(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "expire-svc", "staging-expire", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-expire", argoSrv.URL)

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v0.0.1")

	// 将审批单过期时间改为过去
	if err := testDB.Table("deployment_approvals").
		Where("deployment_id = ?", recordID).
		Update("expires_at", time.Now().Add(-1*time.Hour)).Error; err != nil {
		t.Fatalf("修改过期时间失败: %v", err)
	}

	approvalRepo := repository.NewApprovalRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	envRepo := repository.NewEnvironmentRepository(testDB)
	appRepo := repository.NewApplicationRepository(testDB)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, nil, time.Hour)
	svc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, time.Hour)
	expired, err := svc.AutoExpire(context.Background())
	if err != nil {
		t.Fatalf("AutoExpire 失败: %v", err)
	}
	if expired < 1 {
		t.Fatalf("应至少过期 1 张审批单，实际 %d", expired)
	}

	// 审批单 → expired
	approvalEnv := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/approval", developerTok, nil), http.StatusOK, 0)
	var approval struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(approvalEnv.Data, &approval); err != nil {
		t.Fatalf("解析审批单失败: %v", err)
	}
	if approval.Status != "expired" {
		t.Fatalf("审批单应为 expired，实际 %s", approval.Status)
	}
	// 部署记录 → rejected
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/deployments/"+recordID+"/status", developerTok, nil), http.StatusOK, 0)
	var result struct {
		Record struct {
			Status string `json:"status"`
		} `json:"record"`
	}
	if err := json.Unmarshal(env.Data, &result); err != nil {
		t.Fatalf("解析状态失败: %v", err)
	}
	if result.Record.Status != "rejected" {
		t.Fatalf("超时后部署记录应为 rejected，实际 %s", result.Record.Status)
	}
}
