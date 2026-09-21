package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// TestSyncDeploymentRejectsNonInFlightStatuses 状态机准入：
// 仅在途（pending/running）与 approved（审批已通过待执行）允许手动同步；
// rejected / pending_approval（未获执行授权，同步即绕过审批流）与
// 终态（success/failed/rollback）一律拒绝，且拦截不得触达 ArgoCD
func TestSyncDeploymentRejectsNonInFlightStatuses(t *testing.T) {
	db := testServiceDB(t)
	deployRepo := repository.NewDeploymentRepository(db)

	argoCalls := 0
	svc := NewDeploymentService(nil,
		repository.NewEnvironmentRepository(db),
		deployRepo,
		func(env *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	user := middleware.CurrentUser{ID: "00000000-0000-0000-0000-00000000f003", Username: "sync-user", Role: model.RoleAdmin}
	blocked := []string{
		model.DeploymentStatusRejected,
		model.DeploymentStatusPendingApproval,
		model.DeploymentStatusSuccess,
		model.DeploymentStatusFailed,
		model.DeploymentStatusRollback,
	}
	for _, status := range blocked {
		record := seedDeploymentFixture(t, db, status, "sync-user", "", nil)

		updated, err := svc.SyncDeployment(context.Background(), record.ID, user)
		if updated != nil {
			t.Fatalf("%s 状态同步应被拒绝，实际返回记录", status)
		}
		var appErr *errx.AppError
		if !errors.As(err, &appErr) {
			t.Fatalf("%s 状态期望 errx.AppError，实际 %T: %v", status, err, err)
		}
		if appErr.HTTPStatus != 409 {
			t.Fatalf("%s 状态应拒绝同步（409），实际 HTTP %d", status, appErr.HTTPStatus)
		}
	}
	if argoCalls != 0 {
		t.Fatalf("状态拦截应发生在 ArgoCD 调用之前，实际已调用 %d 次", argoCalls)
	}
}

// TestSyncDeploymentAllowsPending 在途记录（pending）不被新拦截误伤：
// 同步走通 ArgoCD 并将记录推进为 running
func TestSyncDeploymentAllowsPending(t *testing.T) {
	db := testServiceDB(t)
	argo := startFakeArgoCDInstantSuccess(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending,
		"sync-user", argo.URL, nil)

	svc := NewDeploymentService(nil,
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory, nil, nil, time.Hour)

	user := middleware.CurrentUser{ID: "00000000-0000-0000-0000-00000000f003", Username: "sync-user", Role: model.RoleAdmin}
	updated, err := svc.SyncDeployment(context.Background(), record.ID, user)
	if err != nil {
		t.Fatalf("在途记录应允许同步，实际: %v", err)
	}
	if updated.Status != model.DeploymentStatusRunning {
		t.Fatalf("同步后记录应为 running，实际 %s", updated.Status)
	}
	stored, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if stored.Status != model.DeploymentStatusRunning {
		t.Fatalf("库中记录应为 running，实际 %s", stored.Status)
	}

	// 收尾：取消轮询 goroutine 并等待退出，避免污染后续用例
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc.DrainPollers(ctx)
}
