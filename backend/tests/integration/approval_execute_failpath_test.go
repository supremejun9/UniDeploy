package integration

import (
	"net/http"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// 3.3：审批执行必须「先落库后调外部」——
// ArgoCD patch 失败时记录应已先转 pending 并写 started_at（受理已落库的可观测证据），
// 失败收敛走 pending→failed；旧实现先调 ArgoCD 后转状态，迁移失败窗口内
// 会出现「集群已改、记录仍 approved/迁移 0 行命中」的分叉
func TestApprovedExecutionPersistsBeforeExternal(t *testing.T) {
	server := newTestServer(t)
	argoSrv, fake := startFailpathArgoCD(t)
	appID, _ := createAppAndEnv(t, server, "approve-persist-first", "staging-rb-apf", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-rb-apf", argoSrv.URL)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.0")

	fake.setFailMode("patch")
	// 审批通过触发同步执行；执行失败时接口错误形态不限（以记录终态为准）
	resp := doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	})
	_ = resp

	waitForDeploymentStatus(t, server, developerTok, recordID, "failed")

	var rec model.DeploymentRecord
	if err := testDB.Where("id = ?", recordID).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if rec.Status != model.DeploymentStatusFailed {
		t.Fatalf("记录应收敛 failed，实际 %s", rec.Status)
	}
	if rec.StartedAt == nil {
		t.Fatal("ArgoCD 调用前应已先落库转 pending 并写 started_at（3.3），实际 started_at 为空")
	}
	assertActiveReleased(t, appID, envID)
}
