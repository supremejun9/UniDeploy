package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// TestApproveSelfDeploymentForbidden 自审批防护：审批人与部署发起人相同时，
// ApproveTx 事务内拒绝并整体回滚，service 层映射为 403
func TestApproveSelfDeploymentForbidden(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval,
		"alice-approver", "", model.StringList{"alice-approver", "real-approver"})

	deployRepo := repository.NewDeploymentRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	deploySvc := NewDeploymentService(nil, nil, deployRepo, DefaultArgoCDClientFactory, approvalRepo, nil, time.Hour)
	svc := NewApprovalService(approvalRepo, deployRepo, deploySvc, time.Hour)

	actor := seedApprovalActor(t, db, "alice-approver", model.RoleOps)
	returned, err := svc.Approve(context.Background(), record.ID, actor, "LGTM")
	if returned != nil {
		t.Fatalf("自审批应被拒绝，实际返回记录: %+v", returned)
	}
	var appErr *errx.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("期望 errx.AppError，实际 %T: %v", err, err)
	}
	// Handler 据此返回 403（400/403 段位）
	if appErr.HTTPStatus != 403 {
		t.Fatalf("自审批应映射 403，实际 HTTP %d（code %d）", appErr.HTTPStatus, appErr.Code)
	}

	// 事务回滚完整性：审批单仍 pending、部署记录仍 pending_approval
	approval, err := approvalRepo.FindByDeploymentID(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("查询审批单失败: %v", err)
	}
	if approval.Status != model.ApprovalStatusPending {
		t.Fatalf("自审批被拒后审批单应保持 pending，实际 %s", approval.Status)
	}
	stored, err := deployRepo.FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if stored.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("自审批被拒后部署记录应保持 pending_approval，实际 %s", stored.Status)
	}
}

// TestApproveTxAllowsOtherApprover 对照：非发起人的合法审批人可正常通过，
// 防护未误伤正常审批路径（repository 层直接验证，不触发 ArgoCD 执行）
func TestApproveTxAllowsOtherApprover(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval,
		"alice-approver", "", model.StringList{"alice-approver", "real-approver"})

	actor := seedApprovalActor(t, db, "real-approver", model.RoleOps)
	updated, err := repository.NewApprovalRepository(db).
		ApproveTx(context.Background(), record.ID, actor.ID, "LGTM")
	if err != nil {
		if errors.Is(err, model.ErrCannotApproveOwnDeployment) {
			t.Fatalf("非发起人审批不应触发自审批防护: %v", err)
		}
		t.Fatalf("合法审批人通过失败: %v", err)
	}
	if !updated {
		t.Fatal("合法审批人通过应更新成功")
	}
}

// TestApproveOwnDeploymentRejectedByService 退化配置覆盖：
// 审批人列表仅含发起人自己时同样必须拒绝（不可因无其他审批人而放行）
func TestApproveOwnDeploymentRejectedByService(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval,
		"solo-approver", "", model.StringList{"solo-approver"})

	deployRepo := repository.NewDeploymentRepository(db)
	approvalRepo := repository.NewApprovalRepository(db)
	deploySvc := NewDeploymentService(nil, nil, deployRepo, DefaultArgoCDClientFactory, approvalRepo, nil, time.Hour)
	svc := NewApprovalService(approvalRepo, deployRepo, deploySvc, time.Hour)

	actor := seedApprovalActor(t, db, "solo-approver", model.RoleOps)
	_, err := svc.Approve(context.Background(), record.ID, actor, "")
	if !errors.Is(err, model.ErrCannotApproveOwnDeployment) && !isForbiddenAppError(err) {
		t.Fatalf("唯一审批人即发起人时应被拒绝，实际 %v", err)
	}
}

func TestDeploymentDecisionUsesCurrentPermissions(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	actor := seedApprovalActor(t, db, "former-approver", model.RoleOps)
	if err := db.Model(&model.User{}).Where("id = ?", actor.ID).Update("role", model.RoleDeveloper).Error; err != nil {
		t.Fatal(err)
	}
	deploys := repository.NewDeploymentRepository(db)
	approvals := repository.NewApprovalRepository(db)
	approvals.SetEventSink(repository.NewPlatformEventRepository(db))
	svc := NewApprovalService(approvals, deploys, nil, time.Hour)
	for _, tc := range []struct {
		name   string
		decide func(context.Context, string, middleware.CurrentUser, string) (*model.DeploymentRecord, error)
	}{
		{"approve", svc.Approve},
		{"reject", svc.Reject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval,
				"requester", "", model.StringList{actor.Username})
			if decided, err := tc.decide(ctx, record.ID, actor, "reviewed"); decided != nil || !isForbiddenAppError(err) {
				t.Fatalf("revoked actor must be denied despite the old request identity: %+v %v", decided, err)
			}
			approval, err := approvals.FindByDeploymentID(ctx, record.ID)
			if err != nil || approval.Status != model.ApprovalStatusPending || approval.ApprovedBy != nil || approval.RejectedBy != nil {
				t.Fatalf("approval must not change after revocation: %+v %v", approval, err)
			}
			saved, err := deploys.FindByID(ctx, record.ID)
			if err != nil || saved.Status != model.DeploymentStatusPendingApproval || saved.StartedAt != nil {
				t.Fatalf("revoked decision must not start deployment: %+v %v", saved, err)
			}
			var count int64
			if err := db.Model(&model.PlatformEvent{}).Where("aggregate_type = ? AND aggregate_id = ? AND topic IN ?",
				model.AggregateApproval, record.ID, []string{model.TopicApprovalApproved, model.TopicApprovalRejected}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("revoked decision must not publish approval events: count=%d err=%v", count, err)
			}
		})
	}
}

func isForbiddenAppError(err error) bool {
	var appErr *errx.AppError
	return errors.As(err, &appErr) && appErr.HTTPStatus == 403
}

// TestApproveTxOrderZeroChainNotCollapsed 3.7: 链判定不得依赖 current_step>0——
// 数据旁路写入 order=0 首步（current_step=0）时，旧判定走单级路径，
// 任何单级审批人一次通过即整链 approved；新契约按步骤行存在性判链
func TestApproveTxOrderZeroChainNotCollapsed(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.DeploymentApproval{}, &model.ApprovalStep{}); err != nil {
		t.Fatal(err)
	}
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval, "step-op", "", nil)
	zero := 0
	head := model.DeploymentApproval{
		DeploymentID: record.ID, Status: model.ApprovalStatusPending,
		Approvers: model.StringList{"chain-user"}, CurrentStep: &zero,
		ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(&head).Error; err != nil {
		t.Fatal(err)
	}
	steps := []model.ApprovalStep{
		{ApprovalID: head.ID, StepOrder: 0, ApproverUserIDs: model.StringList{"chain-user"}, Mode: model.StepModeAny, Status: model.StepStatusPending, ApprovedByList: model.StringList{}},
		{ApprovalID: head.ID, StepOrder: 1, ApproverUserIDs: model.StringList{"chain-user-2"}, Mode: model.StepModeAny, Status: model.StepStatusPending, ApprovedByList: model.StringList{}},
	}
	for i := range steps {
		if err := db.Create(&steps[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	user := model.User{Username: "chain-user", Role: model.RoleOps}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("deployment_id = ?", record.ID).Delete(&model.DeploymentApproval{})
		db.Unscoped().Where("approval_id = ?", head.ID).Delete(&model.ApprovalStep{})
		db.Unscoped().Where("id = ?", user.ID).Delete(&model.User{})
		db.Unscoped().Where("id = ?", record.ID).Delete(&model.DeploymentRecord{})
	})

	updated, err := repository.NewApprovalRepository(db).ApproveTx(context.Background(), record.ID, user.ID, "")
	if err != nil || !updated {
		t.Fatalf("chain first-step approval failed: %v", err)
	}
	var saved model.DeploymentApproval
	if err := db.Where("deployment_id = ?", record.ID).First(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved.CurrentStep == nil || *saved.CurrentStep != 1 {
		t.Fatalf("order=0 first step collapsed into single-level path: current_step=%v", saved.CurrentStep)
	}
	var rec model.DeploymentRecord
	if err := db.Where("id = ?", record.ID).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	if rec.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("chain must not converge approved on first step: %s", rec.Status)
	}
}
