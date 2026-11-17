package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// forceApprovedStatus 直接将部署记录置为 approved 并回写 updated_at，
// 模拟「审批已通过、执行 goroutine 尚未运行时进程被 kill -9」的落盘世界状态
func forceApprovedStatus(t *testing.T, deploymentID string, approvedAt time.Time) {
	t.Helper()
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", deploymentID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusApproved,
			"updated_at": approvedAt,
		}).Error; err != nil {
		t.Fatalf("构造 approved 孤儿状态失败: %v", err)
	}
}

func deploymentStatusByID(t *testing.T, deploymentID string) model.DeploymentRecord {
	t.Helper()
	var rec model.DeploymentRecord
	if err := testDB.Unscoped().Where("id = ?", deploymentID).First(&rec).Error; err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	return rec
}

// sweepInFlightRecords 物理清理其他用例遗留的在途部署记录：
// RecoverActiveDeployments 扫描全表，先清场才能对恢复计数做精确断言；
// 审批单外键引用部署记录，须先删审批单
func sweepInFlightRecords(t *testing.T) {
	t.Helper()
	if err := testDB.Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (
		SELECT id FROM deployment_records WHERE status IN
		('pending_approval', 'approved', 'pending', 'running')
	)`).Error; err != nil {
		t.Fatalf("清理在途审批单失败: %v", err)
	}
	if err := testDB.Unscoped().
		Where("status IN ?", []string{
			model.DeploymentStatusPendingApproval,
			model.DeploymentStatusApproved,
			model.DeploymentStatusPending,
			model.DeploymentStatusRunning,
		}).
		Delete(&model.DeploymentRecord{}).Error; err != nil {
		t.Fatalf("清理在途记录失败: %v", err)
	}
}

func newRecoveryServices() (*service.DeploymentService, *service.ApprovalService) {
	appRepo := repository.NewApplicationRepository(testDB)
	envRepo := repository.NewEnvironmentRepository(testDB)
	deployRepo := repository.NewDeploymentRepository(testDB)
	approvalRepo := repository.NewApprovalRepository(testDB)
	deploySvc := service.NewDeploymentService(appRepo, envRepo, deployRepo, service.DefaultArgoCDClientFactory, approvalRepo, nil, 48*time.Hour)
	approvalSvc := service.NewApprovalService(approvalRepo, deployRepo, deploySvc, 48*time.Hour)
	return deploySvc, approvalSvc
}

// 场景：审批通过瞬间进程被 kill -9（滚动更新/崩溃），记录停留 approved。
// 重启后 RecoverActiveDeployments 必须重新执行该部署，而不是任由其
// 永久占用 app+env 在途部署互斥索引
func TestRecoverApprovedOrphanRestart(t *testing.T) {
	server := newTestServer(t)
	argoSrv := startFakeArgoCDForDeploy(t)
	appID, _ := createAppAndEnv(t, server, "recover-svc", "staging-recover", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-recover", argoSrv.URL)

	sweepInFlightRecords(t)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.1")
	forceApprovedStatus(t, recordID, time.Now())

	deploySvc, _ := newRecoveryServices()
	recovered, expired, err := deploySvc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}
	if recovered != 1 || expired != 0 {
		t.Fatalf("应恢复 1 条 approved 记录，实际 recovered=%d expired=%d", recovered, expired)
	}

	// 重新执行后由轮询收敛到 success（fake ArgoCD 返回 Healthy+Synced）
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if deploymentStatusByID(t, recordID).Status == model.DeploymentStatusSuccess {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("恢复执行后 30 秒内未达到 success，实际 %s", deploymentStatusByID(t, recordID).Status)
}

// 场景：approved 记录滞留超过执行窗口（ApprovedExecuteTimeout=30 分钟），
// 恢复时不应重新执行，而是收敛为 failed 释放互斥索引
func TestRecoverStaleApprovedConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "stale-svc", "staging-stale", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-stale", argoSrv.URL)

	sweepInFlightRecords(t)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.2")
	forceApprovedStatus(t, recordID, time.Now().Add(-40*time.Minute))

	deploySvc, _ := newRecoveryServices()
	recovered, expired, err := deploySvc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}
	if recovered != 0 || expired != 1 {
		t.Fatalf("滞留 approved 应收敛而非恢复，实际 recovered=%d expired=%d", recovered, expired)
	}
	rec := deploymentStatusByID(t, recordID)
	if rec.Status != model.DeploymentStatusFailed {
		t.Fatalf("滞留 approved 应收敛为 failed，实际 %s", rec.Status)
	}
	if rec.FinishedAt == nil {
		t.Fatal("收敛为 failed 时应写入 finished_at")
	}
}

// 场景：无需重启的丢失（执行 goroutine panic 漏网等）由审批扫描器兜底：
// AutoExpire 将超过执行窗口的 approved 收敛为 failed，新鲜 approved 不受影响
func TestAutoExpireFailsStaleApproved(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	// fresh/stale 分属两个应用：互斥索引按 (application_id, environment_id)，
	// 两条 approved 记录需并存必须不同应用
	freshApp, _ := createAppAndEnv(t, server, "scanner-fresh-svc", "staging-scanner-a", argoSrv.URL)
	staleApp, _ := createAppAndEnv(t, server, "scanner-stale-svc", "staging-scanner-b", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-scanner", argoSrv.URL)

	sweepInFlightRecords(t)
	freshID := createPendingApprovalDeployment(t, server, freshApp, envID, "v9.9.3")
	forceApprovedStatus(t, freshID, time.Now())
	staleID := createPendingApprovalDeployment(t, server, staleApp, envID, "v9.9.4")
	forceApprovedStatus(t, staleID, time.Now().Add(-40*time.Minute))

	_, approvalSvc := newRecoveryServices()
	if _, err := approvalSvc.AutoExpire(context.Background()); err != nil {
		t.Fatalf("AutoExpire 失败: %v", err)
	}

	if got := deploymentStatusByID(t, freshID).Status; got != model.DeploymentStatusApproved {
		t.Fatalf("新鲜 approved 不应被扫描器触碰，实际 %s", got)
	}
	if got := deploymentStatusByID(t, staleID).Status; got != model.DeploymentStatusFailed {
		t.Fatalf("滞留 approved 应被扫描器收敛为 failed，实际 %s", got)
	}
}

// 场景：审批耗时（2 小时）远超部署轮询超时窗口（10 分钟），批准后部署刚开跑即重启。
// created_at 停留在提交审批时刻，恢复超时判定必须基于 started_at（执行开始），
// 否则刚开跑的部署会被误判超时收敛 failed，白白中断一次正常发布
func TestRecoverLongApprovalWaitNotMisjudgedAsTimeout(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "longwait-svc", "staging-longwait", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-longwait", argoSrv.URL)

	sweepInFlightRecords(t)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.7")
	// 世界状态：2 小时前提交审批，刚刚批准并开始执行（running），进程即重启
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", recordID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusRunning,
			"created_at": time.Now().Add(-2 * time.Hour),
			"started_at": time.Now(),
		}).Error; err != nil {
		t.Fatalf("构造审批长等待状态失败: %v", err)
	}

	deploySvc, _ := newRecoveryServices()
	recovered, expired, err := deploySvc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}
	if recovered != 1 || expired != 0 {
		t.Fatalf("审批长等待的执行中部署不应被判超时，实际 recovered=%d expired=%d", recovered, expired)
	}

	// 轮询被重新拉起并正常收敛（fake ArgoCD 返回 Healthy+Synced）
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if deploymentStatusByID(t, recordID).Status == model.DeploymentStatusSuccess {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("恢复后 30 秒内未达到 success（疑似被误判超时收敛），实际 %s", deploymentStatusByID(t, recordID).Status)
}

// 场景：部署真实执行超时（started_at 距今超过轮询超时窗口），
// 恢复时必须收敛为 failed 释放互斥索引，而不是无限拉起轮询
func TestRecoverRunningDeploymentTimeoutConverged(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "timeout-svc", "staging-timeout", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-timeout", argoSrv.URL)

	sweepInFlightRecords(t)
	recordID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.8")
	// 世界状态：部署已开跑 11 分钟（超过 10 分钟轮询窗口）
	if err := testDB.Model(&model.DeploymentRecord{}).
		Where("id = ?", recordID).
		Updates(map[string]any{
			"status":     model.DeploymentStatusRunning,
			"created_at": time.Now().Add(-11 * time.Minute),
			"started_at": time.Now().Add(-11 * time.Minute),
		}).Error; err != nil {
		t.Fatalf("构造执行超时状态失败: %v", err)
	}

	deploySvc, _ := newRecoveryServices()
	recovered, expired, err := deploySvc.RecoverActiveDeployments(context.Background())
	if err != nil {
		t.Fatalf("恢复在途部署失败: %v", err)
	}
	if recovered != 0 || expired != 1 {
		t.Fatalf("执行超时的部署应收敛为 failed，实际 recovered=%d expired=%d", recovered, expired)
	}
	rec := deploymentStatusByID(t, recordID)
	if rec.Status != model.DeploymentStatusFailed {
		t.Fatalf("超时部署应收敛为 failed，实际 %s", rec.Status)
	}
	if rec.FinishedAt == nil {
		t.Fatal("收敛为 failed 时应写入 finished_at")
	}
}

// 场景：approved 孤儿卡死互斥索引的直接后果——收敛为 failed 前后对比：
// 收敛后互斥索引释放，该 app+env 可正常发起新部署（锁释放验证）
func TestStaleApprovedReleasesMutex(t *testing.T) {
	server := newTestServer(t)
	argoSrv, _, _ := startFakeArgoCDForRollback(t)
	appID, _ := createAppAndEnv(t, server, "mutex-svc", "staging-mutex", argoSrv.URL)
	envID := createApprovalEnv(t, server, "prod-mutex", argoSrv.URL)

	sweepInFlightRecords(t)
	blockedID := createPendingApprovalDeployment(t, server, appID, envID, "v9.9.5")
	forceApprovedStatus(t, blockedID, time.Now().Add(-40*time.Minute))

	// 互斥索引被 stale approved 占用：新部署应被拒绝
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v9.9.6",
	}), http.StatusConflict, 40901)

	_, approvalSvc := newRecoveryServices()
	if _, err := approvalSvc.AutoExpire(context.Background()); err != nil {
		t.Fatalf("AutoExpire 失败: %v", err)
	}
	if got := deploymentStatusByID(t, blockedID).Status; got != model.DeploymentStatusFailed {
		t.Fatalf("滞留 approved 应被收敛为 failed，实际 %s", got)
	}

	// 收敛后互斥索引已释放：developer 可再次发起（进入 pending_approval）
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/deployments", developerTok, map[string]any{
		"application_id": appID,
		"environment_id": envID,
		"image_tag":      "v9.9.6",
	}), http.StatusCreated, 0)
	var record struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(env.Data, &record); err != nil {
		t.Fatalf("解析部署记录失败: %v", err)
	}
	if record.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("新部署应进入 pending_approval，实际 %s", record.Status)
	}
}
