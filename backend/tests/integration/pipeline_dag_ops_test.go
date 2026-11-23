package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// DAG run cancel/retry 与节点审批接口验收：
// - R01 归属校验：非成员调用 cancel/retry/审批三接口统一 404（不泄露存在性）
// - 自审批防护：发起人不可 approve 自己发起的运行（对齐部署审批基线；
//   reject 按部署审批语义允许发起人，用例锁定不误拦）
// - 应用 git-refs 非成员 404（应用级归属口径）

const (
	opsUserID   = "00000000-0000-0000-0000-00000000a003"
	opsUsername = "ops-user"
)

// opsToken 指定 ops 用户（已由 TestMain seed）生成 Token
func opsToken(t *testing.T, userID, username string) string {
	t.Helper()
	tok, err := testJWT.Generate(userID, username, model.RoleOps, 0)
	if err != nil {
		t.Fatalf("生成 ops Token 失败: %v", err)
	}
	return tok
}

// seedDAGRunFixture 造 DAG run（可选 approval 节点）数据：
// ownerTok 创建应用（owner 自动成为成员），直接落库 pipeline(provider=dag) →
// pipeline_node(approval) → run(triggeredBy) → run_node → approval 单。
// 返回 appID、runID、nodeRunID 供接口调用与成员添加
func seedDAGRunFixture(t *testing.T, server *gin.Engine, ownerTok, runStatus, triggeredBy string, approvers []string) (appID, runID, nodeRunID string) {
	t.Helper()
	appID = createAppAs(t, server, ownerTok, "dag-fix-"+uuid.NewString()[:8])
	pipeline := model.Pipeline{
		ApplicationID: appID,
		JenkinsJob:    "dag-fixture-job",
		Provider:      model.PipelineProviderDAG,
	}
	if err := testDB.Create(&pipeline).Error; err != nil {
		t.Fatalf("创建 DAG 流水线失败: %v", err)
	}
	node := model.PipelineNode{
		PipelineID: pipeline.ID,
		NodeName:   "approve-gate",
		NodeType:   "approval",
	}
	if err := testDB.Create(&node).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}
	run := model.PipelineRun{
		PipelineID:  pipeline.ID,
		Status:      runStatus,
		Provider:    model.PipelineProviderDAG,
		TriggeredBy: triggeredBy,
	}
	if err := testDB.Create(&run).Error; err != nil {
		t.Fatalf("创建运行记录失败: %v", err)
	}
	runNode := model.PipelineRunNode{
		RunID:    run.ID,
		NodeID:   node.ID,
		NodeName: node.NodeName,
		NodeType: node.NodeType,
		Status:   model.NodeStatusPending,
	}
	if runStatus == model.PipelineRunStatusRunning {
		runNode.Status = model.NodeStatusRunning
	}
	if err := testDB.Create(&runNode).Error; err != nil {
		t.Fatalf("创建运行节点失败: %v", err)
	}
	if approvers != nil {
		approval := model.PipelineApproval{
			RunID:     run.ID,
			NodeRunID: runNode.ID,
			Approvers: model.StringList(approvers),
			ExpiresAt: time.Now().Add(time.Hour),
		}
		if err := testDB.Create(&approval).Error; err != nil {
			t.Fatalf("创建审批单失败: %v", err)
		}
	}
	return appID, run.ID, runNode.ID
}

func TestDAGRunOpsMembershipRequired(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)

	// 非成员 developer（有 pipelines:trigger 权限点）调 cancel/retry：统一 404 不泄露存在性
	_, cancelRunID, _ := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusPending, "dev2-user", nil)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+cancelRunID+"/cancel", developerTok, nil), http.StatusNotFound, 40401)

	_, retryRunID, _ := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusFailed, "dev2-user", nil)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+retryRunID+"/retry", developerTok, nil), http.StatusNotFound, 40401)

	// 成员（owner）归属放行：请求到达 service（测试 server 未装配 DAG 引擎 → 503 引擎未就绪）
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+cancelRunID+"/cancel", dev2Tok, nil), http.StatusServiceUnavailable, 50301)
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+retryRunID+"/retry", dev2Tok, nil), http.StatusServiceUnavailable, 50301)
}

func TestDAGNodeApprovalMembershipRequired(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	ops := opsToken(t, opsUserID, opsUsername)

	// 非成员 ops（有 approvals:* 权限点）三接口均 404：归属校验先于审批人判定
	_, getRunID, getNodeRunID := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusPending, "dev2-user", []string{opsUsername, model.RoleOps})
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+getRunID+"/nodes/"+getNodeRunID+"/approval", ops, nil), http.StatusNotFound, 40401)

	_, approveRunID, approveNodeRunID := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusPending, "dev2-user", []string{opsUsername, model.RoleOps})
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+approveRunID+"/nodes/"+approveNodeRunID+"/approval/approve", ops, map[string]any{"attempt": 0}), http.StatusNotFound, 40401)

	_, rejectRunID, rejectNodeRunID := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusPending, "dev2-user", []string{opsUsername, model.RoleOps})
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+rejectRunID+"/nodes/"+rejectNodeRunID+"/approval/reject", ops, map[string]any{"attempt": 0, "comment": "no"}), http.StatusNotFound, 40401)

	// 成员（owner，developer 具备 approvals:view）详情可读（回归）
	_, memberRunID, memberNodeRunID := seedDAGRunFixture(t, server, dev2Tok, model.PipelineRunStatusPending, "dev2-user", []string{opsUsername})
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+memberRunID+"/nodes/"+memberNodeRunID+"/approval", dev2Tok, nil), http.StatusOK, 0)
}

func TestDAGApprovalCannotApproveOwnRun(t *testing.T) {
	server := newTestServer(t)
	ops := opsToken(t, opsUserID, opsUsername)

	// 发起人即审批人（username 命中）：approve 被自审批防护拒绝
	_, ownRunID, ownNodeRunID := seedDAGRunFixture(t, server, ops, model.PipelineRunStatusRunning, opsUsername, []string{opsUsername})
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+ownRunID+"/nodes/"+ownNodeRunID+"/approval/approve", ops, map[string]any{"attempt": 0}), http.StatusForbidden, 40301)

	// role 名命中路径同样拦截（approvers 含角色名）
	_, roleRunID, roleNodeRunID := seedDAGRunFixture(t, server, ops, model.PipelineRunStatusRunning, opsUsername, []string{model.RoleOps})
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+roleRunID+"/nodes/"+roleNodeRunID+"/approval/approve", ops, map[string]any{"attempt": 0}), http.StatusForbidden, 40301)

	// 非发起人成员审批正常：发起人 dev2，审批人 ops 是应用成员
	dev2 := newSecondDeveloperToken(t)
	nonTriggerAppID, nonTriggerRunID, nonTriggerNodeRunID := seedDAGRunFixture(t, server, dev2, model.PipelineRunStatusRunning, "dev2-user", []string{opsUsername})
	addMemberAs(t, server, dev2, nonTriggerAppID, opsUserID, "member")
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+nonTriggerRunID+"/nodes/"+nonTriggerNodeRunID+"/approval/approve", ops, map[string]any{"attempt": 0}), http.StatusOK, 0)

	// reject 对齐部署审批语义（部署审批 Reject 不拦发起人）：发起人可拒绝自己的运行
	_, ownRejectRunID, ownRejectNodeRunID := seedDAGRunFixture(t, server, ops, model.PipelineRunStatusRunning, opsUsername, []string{opsUsername})
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipeline-runs/"+ownRejectRunID+"/nodes/"+ownRejectNodeRunID+"/approval/reject", ops, map[string]any{"attempt": 0, "comment": "撤回"}), http.StatusOK, 0)
}

func TestAppGitRefsMembershipRequired(t *testing.T) {
	server := newTestServer(t)
	dev2Tok := newSecondDeveloperToken(t)
	appID := createAppAs(t, server, dev2Tok, "gitrefs-iso-app")

	// 非成员 developer 不可读他人应用的分支/Tag：404 不泄露存在性
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/git-refs", developerTok, nil), http.StatusNotFound, 40401)

	// owner 放行：请求到达 service（测试环境未配置 GitLab 接入 → 400 未配置）
	requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/git-refs", dev2Tok, nil), http.StatusBadRequest, 40001)
}
