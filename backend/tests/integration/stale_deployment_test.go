package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/eventbus"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// seedStaleDeployment 造一条指定状态的部署记录并把时间回写为 age 之前
// （UpdateColumn 绕过 hooks，不触碰 updated_at）。
// started 为 true 时回写 started_at，否则保持 NULL（验证 COALESCE(created_at) 兜底）
func seedStaleDeployment(t *testing.T, seq int, status string, age time.Duration, started bool) *model.DeploymentRecord {
	t.Helper()
	app := &model.Application{
		Name:      fmt.Sprintf("stale-it-app-%d", seq),
		GitRepo:   "https://git.example.com/team/stale-it.git",
		CreatedBy: "stale-it",
	}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("造应用 fixture 失败: %v", err)
	}
	env := &model.Environment{
		Name:          fmt.Sprintf("stale-it-env-%d", seq),
		K8sClusterURL: "https://k8s-it.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     "",
		ArgoCDToken:   "",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("造环境 fixture 失败: %v", err)
	}
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v1.0.0",
		Status:                status,
		Operator:              "stale-it",
		ArgoCDApplicationName: fmt.Sprintf("%s-%s", app.Name, env.Name),
	}
	if err := testDB.Create(record).Error; err != nil {
		t.Fatalf("造部署记录 fixture 失败: %v", err)
	}
	past := time.Now().Add(-age)
	updates := map[string]any{"created_at": past}
	if started {
		updates["started_at"] = past
	}
	if err := testDB.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).UpdateColumns(updates).Error; err != nil {
		t.Fatalf("回写记录时间失败: %v", err)
	}
	t.Cleanup(func() {
		testDB.Unscoped().Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
		testDB.Unscoped().Where("deployment_id = ?", record.ID).Delete(&model.NotificationOutbox{})
		testDB.Unscoped().Where("id = ?", record.ID).Delete(&model.DeploymentRecord{})
		testDB.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		testDB.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return record
}

func newStaleCleanerSvc() *service.DeploymentService {
	return service.NewDeploymentService(
		repository.NewApplicationRepository(testDB),
		repository.NewEnvironmentRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		service.DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(testDB),
		repository.NewPlatformEventRepository(testDB),
		48*time.Hour,
	)
}

func staleStatusByID(t *testing.T, id string) model.DeploymentRecord {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Unscoped().Where("id = ?", id).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	return rec
}

// TestFailStaleActiveDeploymentsFullChain 完整扫描链路（第二步 C）：
// 超期在途记录 → FailStaleActiveDeployments 收敛 failed → deployment.failed
// 事件落库 → 事件分发转写通知 outbox（部署终态通知投递入口）
func TestFailStaleActiveDeploymentsFullChain(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	sweepInFlightRecords(t)
	cleanEventBusTables(t)
	// 通知 outbox 按 deployment_id 精准清理，此处仅断言本用例 ID，不整表清场

	const day = 24 * time.Hour
	stalePending := seedStaleDeployment(t, 1, model.DeploymentStatusPending, 8*day, false)
	staleRunning := seedStaleDeployment(t, 2, model.DeploymentStatusRunning, 8*day, true)
	staleApproved := seedStaleDeployment(t, 3, model.DeploymentStatusApproved, 8*day, false)
	recentPending := seedStaleDeployment(t, 4, model.DeploymentStatusPending, time.Hour, true)
	oldSuccess := seedStaleDeployment(t, 5, model.DeploymentStatusSuccess, 8*day, true)

	converged, err := newStaleCleanerSvc().FailStaleActiveDeployments(context.Background(), 7*day)
	if err != nil {
		t.Fatalf("在途清理失败: %v", err)
	}
	if converged != 3 {
		t.Fatalf("应收敛 3 条超期在途记录,实际: %d", converged)
	}

	for _, rec := range []*model.DeploymentRecord{stalePending, staleRunning, staleApproved} {
		got := staleStatusByID(t, rec.ID)
		if got.Status != model.DeploymentStatusFailed {
			t.Fatalf("超期记录 %s 应为 failed,实际: %s", rec.ID, got.Status)
		}
		if got.FinishedAt == nil {
			t.Fatalf("超期记录 %s 应落 finished_at", rec.ID)
		}
		if got.ErrorMessage != "部署长时间未收敛，已自动收敛为 failed" {
			t.Fatalf("超期记录 %s 应写入收敛失败原因，实际 %q", rec.ID, got.ErrorMessage)
		}
		// deployment.failed 事件随收敛落库（通知转写的数据源）
		var events int64
		if err := testDB.Model(&model.PlatformEvent{}).
			Where("aggregate_id = ? AND topic = ?", rec.ID, model.TopicDeploymentFailed).
			Count(&events).Error; err != nil {
			t.Fatal(err)
		}
		if events != 1 {
			t.Fatalf("超期记录 %s 应落 1 条 deployment.failed 事件,实际: %d", rec.ID, events)
		}
	}

	if got := staleStatusByID(t, recentPending.ID); got.Status != model.DeploymentStatusPending {
		t.Fatalf("最近在途记录不应被清理,实际: %s", got.Status)
	}
	if got := staleStatusByID(t, oldSuccess.ID); got.Status != model.DeploymentStatusSuccess {
		t.Fatalf("终态记录不应被清理,实际: %s", got.Status)
	}

	// 手动驱动事件分发：deployment.failed → 通知转写（outbox deployment_status）
	dispatcher := eventbus.NewDispatcher(
		repository.NewPlatformEventRepository(testDB),
		eventbus.NewNotificationBridge(repository.NewOutboxRepository(testDB)),
	)
	runEventDispatch(t, dispatcher)

	for _, rec := range []*model.DeploymentRecord{stalePending, staleRunning, staleApproved} {
		var outboxCount int64
		if err := testDB.Model(&model.NotificationOutbox{}).
			Where("deployment_id = ? AND topic = ?", rec.ID, model.OutboxTopicDeploymentStatus).
			Count(&outboxCount).Error; err != nil {
			t.Fatal(err)
		}
		if outboxCount != 1 {
			t.Fatalf("超期记录 %s 应转写 1 条终态通知,实际: %d", rec.ID, outboxCount)
		}
	}
}

// TestFailStaleApprovedDeploymentsEmitsEventAndReason 审批通过后长时间未执行：
// 收敛 failed 时写入可读失败原因，并补发 deployment.failed 终态事件（转写通知 outbox）
func TestFailStaleApprovedDeploymentsEmitsEventAndReason(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	sweepInFlightRecords(t)
	cleanEventBusTables(t)

	stale := seedStaleDeployment(t, 21, model.DeploymentStatusApproved, 8*24*time.Hour, false)
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := testDB.Model(&model.DeploymentRecord{}).Where("id = ?", stale.ID).UpdateColumn("updated_at", past).Error; err != nil {
		t.Fatalf("回写 updated_at 失败: %v", err)
	}

	converged, err := newStaleCleanerSvc().FailStaleApprovedDeployments(context.Background(), 7*24*time.Hour)
	if err != nil {
		t.Fatalf("审批通过超时清理失败: %v", err)
	}
	if converged != 1 {
		t.Fatalf("应收敛 1 条超期 approved 记录，实际 %d", converged)
	}
	got := staleStatusByID(t, stale.ID)
	if got.Status != model.DeploymentStatusFailed || got.FinishedAt == nil {
		t.Fatalf("超期 approved 记录应收敛 failed 并写 finished_at: status=%s finished=%v", got.Status, got.FinishedAt)
	}
	if got.ErrorMessage != "审批通过后长时间未执行，已自动收敛为 failed" {
		t.Fatalf("应收敛写入 error_message，实际 %q", got.ErrorMessage)
	}
	var events int64
	if err := testDB.Model(&model.PlatformEvent{}).
		Where("aggregate_id = ? AND topic = ?", stale.ID, model.TopicDeploymentFailed).
		Count(&events).Error; err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("应发布 1 条 deployment.failed 事件，实际 %d", events)
	}

	dispatcher := eventbus.NewDispatcher(
		repository.NewPlatformEventRepository(testDB),
		eventbus.NewNotificationBridge(repository.NewOutboxRepository(testDB)),
	)
	runEventDispatch(t, dispatcher)
	var outbox int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("deployment_id = ? AND topic = ?", stale.ID, model.OutboxTopicDeploymentStatus).
		Count(&outbox).Error; err != nil {
		t.Fatal(err)
	}
	if outbox != 1 {
		t.Fatalf("终态事件应转写 1 条通知 outbox，实际 %d", outbox)
	}
}
