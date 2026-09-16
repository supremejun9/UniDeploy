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
		K8sKubeconfig: fakeKubeconfig("https://unused.example.com"),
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

// approveAsConcurrentTx 模拟与超时扫描并发发生的 ApproveTx（独立事务立即提交）：
// 审批单 → approved，部署记录 → approved
func approveAsConcurrentTx(t *testing.T, deploymentID string) {
	t.Helper()
	res := testDB.Model(&model.DeploymentApproval{}).
		Where("deployment_id = ? AND status = ?", deploymentID, model.ApprovalStatusPending).
		Updates(map[string]any{
			"status":      model.ApprovalStatusApproved,
			"approved_by": "admin-user",
			"updated_at":  time.Now(),
		})
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("并发批准审批单失败: rows=%d err=%v", res.RowsAffected, res.Error)
	}
	res2 := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ? AND status = ?", deploymentID, model.DeploymentStatusPendingApproval).
		Updates(map[string]any{
			"status":     model.DeploymentStatusApproved,
			"updated_at": time.Now(),
		})
	if res2.Error != nil || res2.RowsAffected != 1 {
		t.Fatalf("并发批准同步部署记录失败: rows=%d err=%v", res2.RowsAffected, res2.Error)
	}
}

// TestExpireOverdueRaceWithApprove 审批竞态回归（P0-6）：
// READ COMMITTED 下 ExpireOverdue 的 SELECT 与 UPDATE 之间，ApproveTx 可能已将
// 审批单置为 approved 并提交，UPDATE 会按最新已提交行重估 WHERE（EvalPlanQual）。
// 无 status='pending' 守卫时，已批准的审批单会被覆盖为 expired、关联部署记录语义错乱。
// 本测试用两个事务精确交错复现该序列：
//
//	事务 A：执行超时扫描的 SELECT（快照中单据仍为 pending）
//	事务 B：批准并提交（模拟审批人抢在超时扫描落库前处理）
//	事务 A：执行与生产同款的守卫过期 UPDATE
//
// 断言：已批准的审批单不被覆盖；受影响行数仅统计真正过期的单
func TestExpireOverdueRaceWithApprove(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	now := time.Now()
	recordID := createRaceFixture(t, now.Add(-time.Minute))

	// 事务 A 第一步：超时扫描 SELECT
	txA := testDB.Begin()
	// 兜底回滚：断言失败提前退出时释放连接，避免泄漏事务导致测试进程挂死
	defer func() { _ = txA.Rollback() }()
	var scanned []model.DeploymentApproval
	if err := txA.Where("status = ? AND expires_at < ?", model.ApprovalStatusPending, now).
		Find(&scanned).Error; err != nil {
		t.Fatalf("扫描超时审批单失败: %v", err)
	}
	if len(scanned) != 1 || scanned[0].DeploymentID != recordID {
		t.Fatalf("应恰好扫描到本次造数的超时审批单，实际 %d 条", len(scanned))
	}

	// 间隙：并发批准（独立事务，立即提交）
	approveAsConcurrentTx(t, recordID)

	// 事务 A 第二步：与 ExpireOverdue 共用的守卫过期 UPDATE
	ids := make([]string, 0, len(scanned))
	for _, a := range scanned {
		ids = append(ids, a.ID)
	}
	expired, err := repository.ExpireApprovals(txA, ids, now)
	if err != nil {
		t.Fatalf("守卫过期更新执行失败: %v", err)
	}
	if expired != 0 {
		t.Fatalf("已批准的审批单不应被置为 expired，实际更新 %d 条", expired)
	}
	if err := txA.Commit().Error; err != nil {
		t.Fatalf("提交扫描事务失败: %v", err)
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

// TestExpireOverdueNormalPath 守卫加入后的正常路径回归：
// 真正过期的 pending 审批单仍会被置为 expired 并同步部署记录，未过期的不动，计数准确
func TestExpireOverdueNormalPath(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRaceFixture()
	t.Cleanup(cleanupRaceFixture)

	now := time.Now()
	expiredRecordID := createRaceFixture(t, now.Add(-time.Minute))
	activeRecordID := createRaceFixture(t, now.Add(30*time.Minute))

	repo := repository.NewApprovalRepository(testDB)
	count, err := repo.ExpireOverdue(context.Background(), now)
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
	if expiredRecord.Status != model.DeploymentStatusRejected {
		t.Fatalf("超时审批对应的部署记录应为 rejected，实际 %s", expiredRecord.Status)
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
