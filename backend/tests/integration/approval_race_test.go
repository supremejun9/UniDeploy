package integration

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

const (
	raceOperator = "race-user"
	raceAppName  = "race-fixture-svc"
	raceEnvName  = "staging-race-fixture"
)

// fixtureEnvSeq 环境序号：同测试内多条 pending_approval 记录须各用独立环境，
// 否则同 (application_id, environment_id) 的第二条在途记录会撞
// idx_deployments_active_app_env 在途互斥部分唯一索引（migrations/0012）
var fixtureEnvSeq atomic.Int64

// cleanupRaceFixture 按 operator/name 清理竞态测试造数（审批单经部署记录级联删除）；
// 环境名带自增序号，按前缀匹配清理
func cleanupRaceFixture() {
	testDB.Exec(`DELETE FROM approval_steps WHERE approval_id IN (SELECT a.id FROM deployment_approvals a JOIN deployment_records d ON d.id = a.deployment_id WHERE d.operator = ?)`, raceOperator)
	testDB.Exec(`DELETE FROM platform_events WHERE aggregate_type = ? AND aggregate_id IN (SELECT id FROM deployment_records WHERE operator = ?)`, model.AggregateApproval, raceOperator)
	testDB.Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (SELECT id FROM deployment_records WHERE operator = ?)`, raceOperator)
	testDB.Exec(`DELETE FROM deployment_records WHERE operator = ?`, raceOperator)
	testDB.Exec(`DELETE FROM environments WHERE name LIKE ?`, raceEnvName+"-%")
	testDB.Exec(`DELETE FROM applications WHERE name = ?`, raceAppName)
}

// createRaceFixture 造一组「pending_approval 部署记录 + pending 审批单」，返回部署记录 ID。
// deployment_records 存在外键约束，先创建真实的应用与环境行；
// 同一测试内多次调用时应用/环境按名复用（applications.name、environments.name
// 均有部分唯一索引，重复插入同名行会被约束拦截——fixture 必须幂等）。
// Environment 的 Kubeconfig/Token 走加密钩子（每次密文不同），不能用模型整体
// 作 FirstOrCreate 条件——显式按名查询后按需创建
func createRaceFixture(t *testing.T, expiresAt time.Time) string {
	t.Helper()
	app := &model.Application{
		Name:      raceAppName,
		GitRepo:   "https://git.example.com/team/race-fixture.git",
		CreatedBy: raceOperator,
	}
	if err := testDB.Where("name = ?", raceAppName).First(app).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("查询应用失败: %v", err)
		}
		if err := testDB.Create(app).Error; err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
	}
	env := &model.Environment{
		Name:          fmt.Sprintf("%s-%d", raceEnvName, fixtureEnvSeq.Add(1)),
		K8sClusterURL: "https://k8s-race.example.com:6443",
		K8sKubeconfig: fakeKubeconfig(startEmptyFakeK8s(t).server.URL),
		ArgoCDURL:     "https://argocd-race.example.com",
		ArgoCDToken:   "race-argocd-token",
		RegistryURL:   "registry.example.com/team",
	}
	if err := testDB.Where("name = ?", env.Name).First(env).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("查询环境失败: %v", err)
		}
		if err := testDB.Create(env).Error; err != nil {
			t.Fatalf("创建环境失败: %v", err)
		}
	}
	record := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.0.0",
		Status:        model.DeploymentStatusPendingApproval,
		Operator:      raceOperator,
	}
	if err := testDB.Create(record).Error; err != nil {
		t.Fatalf("创建部署记录失败: %v", err)
	}
	approval := &model.DeploymentApproval{
		DeploymentID: record.ID,
		Approvers:    model.StringList{"admin-user"},
		Status:       model.ApprovalStatusPending,
		ExpiresAt:    expiresAt,
	}
	if err := testDB.Create(approval).Error; err != nil {
		t.Fatalf("创建审批单失败: %v", err)
	}
	return record.ID
}

func TestExpireOverdueRaceWithApprove(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deadline := time.Now().Add(time.Hour)
	recordID := createRaceFixture(t, deadline)
	tx := testDB.WithContext(ctx).Begin()
	defer func() { _ = tx.Rollback().Error }()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if updated, err := repository.NewApprovalRepository(tx).ApproveTx(ctx, recordID, "00000000-0000-0000-0000-00000000a001", ""); err != nil || !updated {
		t.Fatalf("批准审批单失败: updated=%v err=%v", updated, err)
	}

	var approverPID int
	if err := tx.Raw("SELECT pg_backend_pid()").Scan(&approverPID).Error; err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		count, err := repository.NewApprovalRepository(testDB).ExpireOverdue(ctx, deadline)
		if err == nil && count != 0 {
			err = fmt.Errorf("已批准的审批单不应被置为 expired，实际更新 %d 条", count)
		}
		done <- err
	}()
	waitForApprovalScanLock(t, ctx, approverPID, done)
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// 提交后复核：审批单与部署记录均保持 approved
	var approval model.DeploymentApproval
	if err := testDB.Where("deployment_id = ?", recordID).First(&approval).Error; err != nil {
		t.Fatalf("查询审批单失败: %v", err)
	}
	if approval.Status != model.ApprovalStatusApproved {
		t.Fatalf("已批准的审批单不应被覆盖，实际 %s", approval.Status)
	}
	var record model.DeploymentRecord
	if err := testDB.Where("id = ?", recordID).First(&record).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if record.Status != model.DeploymentStatusApproved {
		t.Fatalf("已批准的部署记录不应被覆盖为 rejected，实际 %s", record.Status)
	}
}

func waitForApprovalScanLock(t *testing.T, ctx context.Context, approverPID int, done <-chan error) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := testDB.WithContext(ctx).Raw(`SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))
			AND query LIKE '%FOR UPDATE OF d%')`, approverPID).Scan(&waiting).Error
		if err != nil {
			t.Fatalf("检查审批扫描行锁失败: %v", err)
		}
		if waiting {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("审批事务提交前扫描不应完成: %v", err)
		case <-ctx.Done():
			t.Fatalf("未观察到扫描等待部署行锁: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

// TestExpireOverdueNormalPath 守卫加入后的正常路径回归：
// 真正过期的 pending 审批单仍会被置为 expired 并同步部署记录，未过期的不动，计数准确
func TestExpireOverdueNormalPath(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	now := time.Now().Truncate(time.Microsecond)
	expiredRecordID := createRaceFixture(t, now)
	activeRecordID := createRaceFixture(t, now.Add(time.Microsecond))

	ctx := context.Background()
	repo := repository.NewApprovalRepository(testDB)
	events := repository.NewPlatformEventRepository(testDB)
	repo.SetEventSink(events)
	head, err := repo.FindByDeploymentID(ctx, expiredRecordID)
	if err != nil {
		t.Fatal(err)
	}
	steps := []model.ApprovalStep{
		{ApprovalID: head.ID, StepOrder: 1, Status: model.StepStatusApproved},
		{ApprovalID: head.ID, StepOrder: 2, Status: model.StepStatusPending},
		{ApprovalID: head.ID, StepOrder: 3, Status: model.StepStatusPending},
	}
	if err := testDB.Create(&steps).Error; err != nil {
		t.Fatal(err)
	}
	count, err := repo.ExpireOverdue(ctx, now)
	if err != nil {
		t.Fatalf("ExpireOverdue 执行失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("应恰好过期 1 条审批单，实际 %d", count)
	}

	var expiredApproval model.DeploymentApproval
	if err := testDB.Where("deployment_id = ?", expiredRecordID).First(&expiredApproval).Error; err != nil {
		t.Fatalf("查询过期审批单失败: %v", err)
	}
	if expiredApproval.Status != model.ApprovalStatusExpired {
		t.Fatalf("超时审批单应为 expired，实际 %s", expiredApproval.Status)
	}
	var expiredRecord model.DeploymentRecord
	if err := testDB.Where("id = ?", expiredRecordID).First(&expiredRecord).Error; err != nil {
		t.Fatalf("查询过期部署记录失败: %v", err)
	}
	if expiredRecord.Status != model.DeploymentStatusRejected || expiredRecord.FinishedAt == nil || !expiredRecord.FinishedAt.Equal(now) {
		t.Fatalf("超时审批应拒绝部署并记下完成时间: status=%s finished_at=%v", expiredRecord.Status, expiredRecord.FinishedAt)
	}
	closed, err := repo.FindStepsByApproval(ctx, head.ID)
	if err != nil || len(closed) != 3 {
		t.Fatalf("读取审批步骤失败: %+v, %v", closed, err)
	}
	if closed[0].Status != model.StepStatusApproved || closed[1].Status != model.StepStatusExpired || closed[2].Status != model.StepStatusExpired {
		t.Fatalf("只过期待审步骤，保留既有结论: %+v", closed)
	}
	if count, err := repo.ExpireOverdue(ctx, now); err != nil || count != 0 {
		t.Fatalf("重复扫描不能重复结算: count=%d err=%v", count, err)
	}
	if count, err := events.CountByAggregate(ctx, model.TopicApprovalExpired, model.AggregateApproval, expiredRecordID); err != nil || count != 1 {
		t.Fatalf("按部署 ID 应仅有一条过期事件: count=%d err=%v", count, err)
	}

	var activeApproval model.DeploymentApproval
	if err := testDB.Where("deployment_id = ?", activeRecordID).First(&activeApproval).Error; err != nil {
		t.Fatalf("查询未过期审批单失败: %v", err)
	}
	if activeApproval.Status != model.ApprovalStatusPending {
		t.Fatalf("未过期审批单不应被处理，实际 %s", activeApproval.Status)
	}
	var activeRecord model.DeploymentRecord
	if err := testDB.Where("id = ?", activeRecordID).First(&activeRecord).Error; err != nil {
		t.Fatalf("查询在途部署记录失败: %v", err)
	}
	if activeRecord.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("未过期审批对应的部署记录不应被改动，实际 %s", activeRecord.Status)
	}
}

func TestExpiredApprovalDecisionsBeforeSweep(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	ctx := context.Background()
	repo := repository.NewApprovalRepository(testDB)
	for _, tc := range []struct {
		name   string
		decide func(context.Context, string, string, string) (bool, error)
	}{
		{"approve", repo.ApproveTx},
		{"reject", repo.RejectTx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createRaceFixture(t, time.Now().Add(-time.Second))
			if updated, err := tc.decide(ctx, id, "00000000-0000-0000-0000-00000000a001", ""); updated || !errors.Is(err, model.ErrApprovalExpired) {
				t.Fatalf("超期决策必须停止，不依赖定时扫描: updated=%v err=%v", updated, err)
			}
			head, err := repo.FindByDeploymentID(ctx, id)
			if err != nil || head.Status != model.ApprovalStatusPending {
				t.Fatalf("扫描前不能写入审批结论: %+v, %v", head, err)
			}
			var record model.DeploymentRecord
			if err := testDB.First(&record, "id = ?", id).Error; err != nil || record.Status != model.DeploymentStatusPendingApproval || record.FinishedAt != nil {
				t.Fatalf("过期决策不能改写部署记录: %+v, %v", record, err)
			}
		})
	}
}
