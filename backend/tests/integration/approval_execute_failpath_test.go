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
	seedExistingDeploymentApp(t, fake.store, appID, envID, "v0.9.0")
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.0")
	fake.setPatchProbe(func() {
		var rec model.DeploymentRecord
		err := testDB.Take(&rec, "id = ?", recordID).Error
		if err != nil || rec.Status != model.DeploymentStatusPending || rec.StartedAt == nil {
			t.Errorf("PATCH 发出时部署未领取：status=%s started_at=%v err=%v", rec.Status, rec.StartedAt, err)
		}
	})
	fake.setFailMode("patch")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments/"+recordID+"/approval/approve", adminTok, map[string]any{
		"comment": "LGTM",
	}), http.StatusOK, 0)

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
	if rec.ErrorMessage == "" || rec.ErrorMessage == "发版申请" {
		t.Fatalf("执行失败应写入系统 error_message（不得与发布备注混用），实际 %q", rec.ErrorMessage)
	}
	if patches, syncs, creates := fake.counts(); patches != 1 || syncs != 0 || creates != 0 {
		t.Fatalf("应恰好尝试一次 PATCH，实际 create=%d patch=%d sync=%d", creates, patches, syncs)
	}
	assertActiveReleased(t, appID, envID)
}
