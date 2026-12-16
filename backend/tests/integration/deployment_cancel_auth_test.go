package integration

import (
	"net/http"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// 3.2：Cancel 无环境授权/审批人校验——取消是审批链的旁路动作，门槛必须不低于对应操作：
//   - approved（撤销已批准待执行的部署=否决审批）：仅管理员/运维或该部署的审批人，
//     developer 不得取消他人的已批准部署（旧实现仅 PermDeploymentsCreate+可见性即可）
//   - pending_approval：发起人本人或通过环境部署授权（与发起同门槛）
func TestCancelApprovedAuthorization(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _ := startFailpathArgoCD(t)
	appID, _ := createAppAndEnv(t, server, "cancel-auth-svc", "staging-rb-ca", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-rb-ca", argoSrv.URL)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.0")

	// 旁路置 approved：模拟「审批已通过、尚未执行」的确定性窗口（避开 approve 触发
	// 异步执行的竞态；执行触发路径由 TestApprovedExecution* 覆盖）
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", recordID).
		Update("status", model.DeploymentStatusApproved).Error; err != nil {
		t.Fatalf("置 approved 失败: %v", err)
	}

	// developer（非审批人）取消他人已批准的生产部署 → 403
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/cancel", developerTok, nil),
		http.StatusForbidden, 40301)

	// 记录未被 developer 取消（仍是 approved，管理员随后可正常取消）
	var rec model.DeploymentRecord
	if err := testDB.Where("id = ?", recordID).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if rec.Status != model.DeploymentStatusApproved {
		t.Fatalf("developer 取消应被拒绝，记录不应被改写，实际 %s", rec.Status)
	}

	// 管理员取消 → 成功，记录收敛 failed、失败原因入库、终态事件落库并释放互斥
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/cancel", adminTok, nil),
		http.StatusOK, 0)
	var cancelled model.DeploymentRecord
	if err := testDB.Where("id = ?", recordID).First(&cancelled).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if cancelled.Status != model.DeploymentStatusFailed || cancelled.ErrorMessage != "部署已取消" {
		t.Fatalf("取消已批准部署应收敛 failed 且写入 error_message，实际 status=%s error=%q", cancelled.Status, cancelled.ErrorMessage)
	}
	var failedEvents int64
	if err := testDB.Model(&model.PlatformEvent{}).
		Where("aggregate_id = ? AND topic = ?", recordID, model.TopicDeploymentFailed).
		Count(&failedEvents).Error; err != nil {
		t.Fatal(err)
	}
	if failedEvents != 1 {
		t.Fatalf("取消已批准部署应发布 1 条 deployment.failed 终态事件，实际 %d", failedEvents)
	}
	assertActiveReleased(t, appID, envID)
}

// pending_approval：发起人本人可撤回自己的申请（既有行为，3.2 后保留）
func TestCancelPendingApprovalByOperator(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _ := startFailpathArgoCD(t)
	appID, _ := createAppAndEnv(t, server, "cancel-op-svc", "staging-rb-co", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-rb-co", argoSrv.URL)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.1")

	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/cancel", developerTok, nil),
		http.StatusOK, 0)

	var rec model.DeploymentRecord
	if err := testDB.Where("id = ?", recordID).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if rec.Status != model.DeploymentStatusRejected {
		t.Fatalf("发起人撤回应置 rejected，实际 %s", rec.Status)
	}
	if rec.ErrorMessage != "部署申请已撤回" {
		t.Fatalf("撤回待审申请应写入 error_message，实际 %q", rec.ErrorMessage)
	}
	var failedEvents int64
	if err := testDB.Model(&model.PlatformEvent{}).
		Where("aggregate_id = ? AND topic = ?", recordID, model.TopicDeploymentFailed).
		Count(&failedEvents).Error; err != nil {
		t.Fatal(err)
	}
	if failedEvents != 1 {
		t.Fatalf("撤回待审部署应发布 1 条 deployment.failed 终态事件，实际 %d", failedEvents)
	}
	assertActiveReleased(t, appID, envID)
}
