package integration

import (
	"net/http"
	"testing"

	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// approvalRequestRecipients 读取某部署已转写的审批申请通知接收人（按入箱顺序）
func approvalRequestRecipients(t *testing.T, deploymentID string) [][]string {
	t.Helper()
	var rows []model.NotificationOutbox
	if err := testDB.Where("deployment_id = ? AND topic = ?", deploymentID, model.OutboxTopicApprovalRequest).
		Order("created_at ASC").Find(&rows).Error; err != nil {
		t.Fatalf("查询审批申请通知 outbox 失败: %v", err)
	}
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		raw, _ := row.Payload["approvers"].([]any)
		approvers := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				approvers = append(approvers, s)
			}
		}
		out = append(out, approvers)
	}
	return out
}

// TestApprovalChainStepNotifications 多级审批链通知：
// 审批申请通知按「当前步骤」逐级转写，不得在创建时按全链并集提前通知后续步审批人；
// 每一步推进只补发下一步通知，单级 path 不受影响
func TestApprovalChainStepNotifications(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanEventBusTables(t)
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "notify-chain-svc", "staging-notify-chain", argoSrv.URL)
	envID := createChainApprovalEnv(t, server, "prod-notify-chain", argoSrv.URL, model.ApprovalStepConfigList{
		{Order: 1, Roles: []string{"admin"}, Mode: "any"},
		{Order: 2, Roles: []string{"ops"}, Mode: "any"},
	})
	opsTok, _ := testJWT.Generate("00000000-0000-0000-0000-00000000a004", "ops2-user", model.RoleOps, 0)
	addMemberAs(t, server, developerTok, appID, "00000000-0000-0000-0000-00000000a004", "member")

	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v1.0.0")

	// 创建链式部署后：头表事件携带 multi_step 标记；仅首步审批人收到申请通知
	var requested model.PlatformEvent
	if err := testDB.Where("aggregate_id = ? AND topic = ?", recordID, model.TopicApprovalRequested).
		First(&requested).Error; err != nil {
		t.Fatalf("缺少 approval.requested 事件: %v", err)
	}
	if multi, _ := requested.Payload["multi_step"].(bool); !multi {
		t.Fatalf("链式审批 approval.requested 应携带 multi_step 标记: %v", requested.Payload)
	}
	dispatcher := eventbus.NewDispatcher(
		repository.NewPlatformEventRepository(testDB),
		eventbus.NewNotificationBridge(repository.NewOutboxRepository(testDB)),
	)
	runEventDispatch(t, dispatcher)
	got := approvalRequestRecipients(t, recordID)
	if len(got) != 1 || len(got[0]) != 1 || got[0][0] != "admin" {
		t.Fatalf("创建后应仅通知首步角色 admin（不得提前通知后续步 ops），实际 %v", got)
	}

	// 首步通过 → 推进到第二歩并发布该步通知
	approveAs(t, server, recordID, adminTok, http.StatusOK, 0)
	runEventDispatch(t, dispatcher)
	got = approvalRequestRecipients(t, recordID)
	if len(got) != 2 {
		t.Fatalf("首步通过后应新增第二歩通知（共 2 条），实际 %v", got)
	}
	if len(got[1]) != 1 || got[1][0] != "ops" {
		t.Fatalf("第二歩通知应发给角色 ops，实际 %v", got[1])
	}

	// 末步通过 → 整链通过后完成部署
	approveAs(t, server, recordID, opsTok, http.StatusOK, 0)
	waitForDeploymentStatus(t, server, developerTok, recordID, "success")
	runEventDispatch(t, dispatcher)
	if got = approvalRequestRecipients(t, recordID); len(got) != 2 {
		t.Fatalf("终审通过后不应再产生审批申请通知，实际 %v", got)
	}
	// 终审结果通知存在且仅一条
	var resultRows int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("deployment_id = ? AND topic = ?", recordID, model.OutboxTopicApprovalResult).
		Count(&resultRows).Error; err != nil {
		t.Fatal(err)
	}
	if resultRows != 1 {
		t.Fatalf("终审通过应转写 1 条审批结果通知，实际 %d", resultRows)
	}
}
