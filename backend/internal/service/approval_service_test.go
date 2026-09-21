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

	returned, err := svc.Approve(context.Background(), record.ID, middleware.CurrentUser{Username: "alice-approver", Role: model.RoleDeveloper}, "LGTM")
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

	updated, err := repository.NewApprovalRepository(db).
		ApproveTx(context.Background(), record.ID, "real-approver", "LGTM")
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

	_, err := svc.Approve(context.Background(), record.ID, middleware.CurrentUser{Username: "solo-approver", Role: model.RoleDeveloper}, "")
	if !errors.Is(err, model.ErrCannotApproveOwnDeployment) && !isForbiddenAppError(err) {
		t.Fatalf("唯一审批人即发起人时应被拒绝，实际 %v", err)
	}
}

func isForbiddenAppError(err error) bool {
	var appErr *errx.AppError
	return errors.As(err, &appErr) && appErr.HTTPStatus == 403
}
