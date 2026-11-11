package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
)

// retention 测试的 fixture 标记：audit 按 action 前缀、outbox 按固定 deployment_id 定位
const (
	retentionAuditActionOld = "retention-it.old"
	retentionAuditActionNew = "retention-it.new"
	retentionOutboxDeployID = "00000000-0000-0000-0000-0000000e7e57"
)

func cleanupRetentionFixture() {
	testDB.Exec(`DELETE FROM audit_logs WHERE action IN (?, ?)`, retentionAuditActionOld, retentionAuditActionNew)
	testDB.Exec(`DELETE FROM notification_outbox WHERE deployment_id = ?`, retentionOutboxDeployID)
}

func createRetentionAudit(t *testing.T, action string, age time.Duration) {
	t.Helper()
	entry := &model.AuditLog{
		ActorUsername: "retention-it-user",
		Action:        action,
		ResourceType:  "test",
		CreatedAt:     time.Now().Add(-age),
	}
	if err := testDB.Create(entry).Error; err != nil {
		t.Fatalf("造审计 fixture 失败: %v", err)
	}
}

func createRetentionOutbox(t *testing.T, status string, age time.Duration) string {
	t.Helper()
	past := time.Now().Add(-age)
	row := &model.NotificationOutbox{
		Topic:         model.OutboxTopicDeploymentStatus,
		DeploymentID:  retentionOutboxDeployID,
		Status:        status,
		NextAttemptAt: past,
		CreatedAt:     past,
		UpdatedAt:     past,
	}
	if status == model.OutboxStatusSent {
		now := time.Now()
		row.SentAt = &now
	}
	if err := testDB.Create(row).Error; err != nil {
		t.Fatalf("造 outbox fixture 失败: %v", err)
	}
	return row.ID
}

func countRetentionAudit(t *testing.T, action string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.AuditLog{}).Where("action = ?", action).Count(&n).Error; err != nil {
		t.Fatalf("查询审计行失败: %v", err)
	}
	return n
}

func countRetentionOutbox(t *testing.T, status string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.NotificationOutbox{}).
		Where("deployment_id = ? AND status = ?", retentionOutboxDeployID, status).
		Count(&n).Error; err != nil {
		t.Fatalf("查询 outbox 行失败: %v", err)
	}
	return n
}

// TestRetention R07 保留策略：分批清理只删超过保留期的行——
// audit_logs 按 created_at 全量过期即删；outbox 仅删终态（sent/failed），pending 不动
func TestRetention(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRetentionFixture()
	defer cleanupRetentionFixture()

	// 造数：audit 旧（200 天，超 180 天保留期）/ 新（1 天）；
	// outbox sent 旧（40 天，超 30 天保留期）/ pending 旧（40 天，在途不清理）
	createRetentionAudit(t, retentionAuditActionOld, 200*24*time.Hour)
	createRetentionAudit(t, retentionAuditActionNew, 24*time.Hour)
	sentID := createRetentionOutbox(t, model.OutboxStatusSent, 40*24*time.Hour)
	createRetentionOutbox(t, model.OutboxStatusPending, 40*24*time.Hour)

	retentionSvc := service.NewRetentionService(
		repository.NewAuditRepository(testDB),
		repository.NewOutboxRepository(testDB),
		repository.NewArtifactRepository(testDB),
		repository.NewPlatformEventRepository(testDB),
		repository.NewPipelineRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		nil,
	)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("audit_logs 只删超期行", func(t *testing.T) {
		deleted, err := retentionSvc.CleanAuditLogs(ctx, 180*24*time.Hour)
		if err != nil {
			t.Fatalf("清理审计日志失败: %v", err)
		}
		if deleted < 1 {
			t.Fatalf("应至少删除 1 条过期审计，实际 %d", deleted)
		}
		if n := countRetentionAudit(t, retentionAuditActionOld); n != 0 {
			t.Fatalf("超期审计应被删除，剩余 %d", n)
		}
		if n := countRetentionAudit(t, retentionAuditActionNew); n != 1 {
			t.Fatalf("未超期审计应保留，实际 %d", n)
		}
	})

	t.Run("outbox 只删终态行", func(t *testing.T) {
		deleted, err := retentionSvc.CleanOutbox(ctx, 30*24*time.Hour)
		if err != nil {
			t.Fatalf("清理 outbox 失败: %v", err)
		}
		if deleted < 1 {
			t.Fatalf("应至少删除 1 条终态通知，实际 %d", deleted)
		}
		var left int64
		if err := testDB.Model(&model.NotificationOutbox{}).Where("id = ?", sentID).Count(&left).Error; err != nil {
			t.Fatalf("查询已删行失败: %v", err)
		}
		if left != 0 {
			t.Fatal("超期 sent 记录应被删除")
		}
		if n := countRetentionOutbox(t, model.OutboxStatusPending); n != 1 {
			t.Fatalf("pending 在途记录不得清理，实际 %d", n)
		}
	})
}

// TestAuditLoginFailure R06：登录失败同样落审计——操作人取请求体 username，
// 密码命中打码词表不得明文出现，成败以 status_code 区分
func TestAuditLoginFailure(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	server := newTestServer(t)
	const actor = "audit-login-fail-user"
	defer testDB.Exec(`DELETE FROM audit_logs WHERE actor_username = ? AND action = 'login'`, actor)

	for i := 0; i < 5; i++ {
		w := doRequest(t, server, http.MethodPost, "/api/v1/login", "", map[string]any{
			"username": actor,
			"password": "wrong-plain-password",
		})
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次登录失败应返回 401，实际 %d，响应: %s", i+1, w.Code, w.Body.String())
		}
	}

	// 审计写入为异步，轮询等待 5 条 login 失败记录
	deadline := time.Now().Add(5 * time.Second)
	var entries []model.AuditLog
	for time.Now().Before(deadline) {
		if err := testDB.Where("action = ? AND actor_username = ?", "login", actor).
			Order("created_at").Find(&entries).Error; err != nil {
			t.Fatalf("查询登录审计失败: %v", err)
		}
		if len(entries) >= 5 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(entries) < 5 {
		t.Fatalf("5 秒内应查到 5 条 login 失败审计，实际 %d", len(entries))
	}
	for _, entry := range entries {
		if entry.StatusCode == nil || *entry.StatusCode != http.StatusUnauthorized {
			t.Fatalf("登录失败审计应记录 401: %+v", entry.StatusCode)
		}
		detail, _ := json.Marshal(entry.Detail)
		if strings.Contains(string(detail), "wrong-plain-password") {
			t.Fatal("审计详情不得包含明文密码")
		}
		if !strings.Contains(string(detail), "[REDACTED]") {
			t.Fatalf("密码字段应被打码: %s", detail)
		}
	}
}

// ---------- 平台事件 / 构建运行 / 部署记录 保留策略 ----------

const (
	retentionEventTopic    = "retention-it.event"
	retentionRunJob        = "retention-dag-job"
	retentionDeployCounter = "retention-it-deploy"
)

func cleanupRetentionLifecycleFixture(t *testing.T) {
	t.Helper()
	// 先删子表再删父表（approvals/run_nodes 有外键引用，run_nodes/approvals 随 run 级联）
	testDB.Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (
		SELECT id FROM deployment_records WHERE operator = ?)`, retentionDeployCounter)
	testDB.Exec(`DELETE FROM deployment_records WHERE operator = ?`, retentionDeployCounter)
	testDB.Exec(`DELETE FROM pipeline_approvals WHERE run_id IN (
		SELECT id FROM pipeline_runs WHERE triggered_by = 'retention-it-user')`)
	testDB.Exec(`DELETE FROM pipeline_runs WHERE triggered_by = 'retention-it-user'`)
	testDB.Exec(`DELETE FROM pipeline_nodes WHERE pipeline_id IN (
		SELECT id FROM pipelines WHERE jenkins_job = ?)`, retentionRunJob)
	testDB.Exec(`DELETE FROM pipelines WHERE jenkins_job = ?`, retentionRunJob)
	testDB.Exec(`DELETE FROM applications WHERE name LIKE 'retention-it-app%'`)
	testDB.Exec(`DELETE FROM environments WHERE name LIKE 'retention-it-env%'`)
	testDB.Exec(`DELETE FROM platform_events WHERE topic = ?`, retentionEventTopic)
}

// TestRetentionPlatformEvents 已终态平台事件清理：只删超期 sent/failed，
// 分批循环（1005 条超期数据跨 retentionBatchSize 两批）、保留期边界（差一分钟不越界）
func TestRetentionPlatformEvents(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRetentionLifecycleFixture(t)
	defer cleanupRetentionLifecycleFixture(t)

	day := 24 * time.Hour
	retention := 30 * day
	now := time.Now()
	rows := make([]model.PlatformEvent, 0, 1009)
	// 1005 条超期终态（跨单批 1000 行上限，断言分批循环删净）
	for i := 0; i < 1005; i++ {
		rows = append(rows, model.PlatformEvent{
			Topic: retentionEventTopic, AggregateType: "deployment", AggregateID: "00000000-0000-0000-0000-000000000001",
			Status: model.EventStatusSent, CreatedAt: now.Add(-40 * day), UpdatedAt: now.Add(-40 * day),
		})
	}
	// pending 超期（在途不清理）/ 新鲜 sent（未超期）/ 保留期边界两侧（30 天 ±1 分钟）
	rows = append(rows, model.PlatformEvent{
		Topic: retentionEventTopic, AggregateType: "deployment", AggregateID: "00000000-0000-0000-0000-000000000002",
		Status: model.EventStatusPending, CreatedAt: now.Add(-40 * day), UpdatedAt: now.Add(-40 * day),
	})
	rows = append(rows, model.PlatformEvent{
		Topic: retentionEventTopic, AggregateType: "deployment", AggregateID: "00000000-0000-0000-0000-000000000003",
		Status: model.EventStatusSent, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	})
	rows = append(rows, model.PlatformEvent{
		Topic: retentionEventTopic, AggregateType: "deployment", AggregateID: "00000000-0000-0000-0000-000000000004",
		Status: model.EventStatusSent, CreatedAt: now.Add(-retention).Add(time.Minute), UpdatedAt: now.Add(-retention).Add(time.Minute),
	})
	rows = append(rows, model.PlatformEvent{
		Topic: retentionEventTopic, AggregateType: "deployment", AggregateID: "00000000-0000-0000-0000-000000000005",
		Status: model.EventStatusSent, CreatedAt: now.Add(-retention).Add(-time.Minute), UpdatedAt: now.Add(-retention).Add(-time.Minute),
	})
	if err := testDB.CreateInBatches(&rows, 200).Error; err != nil {
		t.Fatalf("造平台事件 fixture 失败: %v", err)
	}

	retentionSvc := newLifecycleRetentionSvc(t)
	deleted, err := retentionSvc.CleanPlatformEvents(context.Background(), retention)
	if err != nil {
		t.Fatalf("清理平台事件失败: %v", err)
	}
	if deleted != 1006 {
		t.Fatalf("应删除 1006 条（1005 超期 + 1 越界边界），实际 %d", deleted)
	}
	var left int64
	testDB.Model(&model.PlatformEvent{}).Where("topic = ?", retentionEventTopic).Count(&left)
	if left != 3 {
		t.Fatalf("应保留 3 条（pending/新鲜/未越界边界），实际 %d", left)
	}
}

// TestRetentionPipelineRuns 终态构建运行清理：success/failed/aborted 超期删除，
// run_nodes 与 pipeline_approvals 随 ON DELETE CASCADE 级联删除；pending 超期不删
func TestRetentionPipelineRuns(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRetentionLifecycleFixture(t)
	defer cleanupRetentionLifecycleFixture(t)

	day := 24 * time.Hour
	now := time.Now()
	app := &model.Application{Name: "retention-it-app-run", GitRepo: "https://git.example.com/team/retention.git", CreatedBy: "retention-it-user"}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pipeline := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: retentionRunJob}
	if err := testDB.Create(pipeline).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	node := &model.PipelineNode{PipelineID: pipeline.ID, NodeName: "build", NodeType: "shell"}
	if err := testDB.Create(node).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}

	createRun := func(status string, age time.Duration) *model.PipelineRun {
		t.Helper()
		run := &model.PipelineRun{
			PipelineID: pipeline.ID, Status: status, Provider: model.PipelineProviderDAG,
			TriggeredBy: "retention-it-user", StartedAt: &now, CreatedAt: now.Add(-age), UpdatedAt: now.Add(-age),
		}
		if err := testDB.Create(run).Error; err != nil {
			t.Fatalf("创建运行 fixture 失败: %v", err)
		}
		return run
	}
	oldRun := createRun(model.PipelineRunStatusFailed, 100*day)   // 超 90 天保留期
	freshRun := createRun(model.PipelineRunStatusAborted, 10*day) // 未超期
	pendingRun := createRun(model.PipelineRunStatusPending, 200*day)
	for _, run := range []*model.PipelineRun{oldRun, freshRun, pendingRun} {
		runNode := &model.PipelineRunNode{RunID: run.ID, NodeID: node.ID, NodeName: "build", NodeType: "shell",
			Status: model.NodeStatusSuccess, CreatedAt: now, UpdatedAt: now}
		if err := testDB.Create(runNode).Error; err != nil {
			t.Fatalf("创建运行节点失败: %v", err)
		}
		if run != pendingRun {
			approval := &model.PipelineApproval{RunID: run.ID, NodeRunID: runNode.ID, Status: model.ApprovalStatusApproved,
				Approvers: model.StringList{"retention-it-user"}, ExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
			if err := testDB.Create(approval).Error; err != nil {
				t.Fatalf("创建流水线审批失败: %v", err)
			}
		}
	}

	retentionSvc := newLifecycleRetentionSvc(t)
	deleted, err := retentionSvc.CleanPipelineRuns(context.Background(), 90*day)
	if err != nil {
		t.Fatalf("清理构建运行失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("应删除 1 条超期终态运行，实际 %d", deleted)
	}
	countRuns := func(query string, args ...any) int64 {
		t.Helper()
		var n int64
		testDB.Model(&model.PipelineRun{}).Where(query, args...).Count(&n)
		return n
	}
	if n := countRuns("id = ?", oldRun.ID); n != 0 {
		t.Fatal("超期终态运行应被删除")
	}
	if n := countRuns("id IN ?", []string{freshRun.ID, pendingRun.ID}); n != 2 {
		t.Fatalf("未超期与 pending 运行应保留，实际 %d", n)
	}
	countNodes := func(runID string) int64 {
		t.Helper()
		var n int64
		testDB.Model(&model.PipelineRunNode{}).Where("run_id = ?", runID).Count(&n)
		return n
	}
	if n := countNodes(oldRun.ID); n != 0 {
		t.Fatalf("超期运行的节点应级联删除，剩余 %d", n)
	}
	if n := countNodes(freshRun.ID); n != 1 {
		t.Fatalf("未超期运行的节点应保留，实际 %d", n)
	}
	var approvals int64
	testDB.Model(&model.PipelineApproval{}).Where("run_id IN ?", []string{oldRun.ID, freshRun.ID}).Count(&approvals)
	if approvals != 1 {
		t.Fatalf("超期运行审批应级联删除、未超期保留，实际 %d", approvals)
	}
}

// TestRetentionDeploymentRecords 终态部署记录清理：超期删除且关联审批单
// （含已软删行）同批物理删除；非终态与未超期记录不动
func TestRetentionDeploymentRecords(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	cleanupRetentionLifecycleFixture(t)
	defer cleanupRetentionLifecycleFixture(t)

	day := 24 * time.Hour
	now := time.Now()
	app := &model.Application{Name: "retention-it-app-deploy", GitRepo: "https://git.example.com/team/retention.git", CreatedBy: "retention-it-user"}
	if err := testDB.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{Name: "retention-it-env", K8sClusterURL: "https://k8s-retention.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig", ArgoCDURL: "https://argocd-retention.example.com", ArgoCDToken: "retention-token"}
	if err := testDB.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}

	createRecord := func(status string, age time.Duration) *model.DeploymentRecord {
		t.Helper()
		record := &model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "v1.0.0",
			Status: status, Operator: retentionDeployCounter, CreatedAt: now.Add(-age), UpdatedAt: now.Add(-age)}
		if err := testDB.Create(record).Error; err != nil {
			t.Fatalf("创建部署记录失败: %v", err)
		}
		return record
	}
	oldRecord := createRecord(model.DeploymentStatusFailed, 200*day)    // 超 180 天保留期
	freshRecord := createRecord(model.DeploymentStatusRollback, 30*day) // 未超期
	createRecord(model.DeploymentStatusRunning, 200*day)                // 非终态不清理
	for _, record := range []*model.DeploymentRecord{oldRecord, freshRecord} {
		approval := &model.DeploymentApproval{DeploymentID: record.ID, Status: model.ApprovalStatusApproved,
			Approvers: model.StringList{retentionDeployCounter}, ExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
		if err := testDB.Create(approval).Error; err != nil {
			t.Fatalf("创建审批单失败: %v", err)
		}
		if record == oldRecord {
			// 软删一行审批：软删行同样占用外键引用，清理须 Unscoped 物理删除
			if err := testDB.Delete(approval).Error; err != nil {
				t.Fatalf("软删审批单失败: %v", err)
			}
		}
	}

	retentionSvc := newLifecycleRetentionSvc(t)
	deleted, err := retentionSvc.CleanDeploymentRecords(context.Background(), 180*day)
	if err != nil {
		t.Fatalf("清理部署记录失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("应删除 1 条超期终态记录，实际 %d", deleted)
	}
	var left int64
	testDB.Model(&model.DeploymentRecord{}).Where("operator = ?", retentionDeployCounter).Count(&left)
	if left != 2 {
		t.Fatalf("未超期与在途记录应保留，实际 %d", left)
	}
	// Unscoped 计数含软删行：超期记录的审批（含软删行）应物理清空
	var approvals int64
	testDB.Unscoped().Model(&model.DeploymentApproval{}).
		Where("deployment_id IN ?", []string{oldRecord.ID, freshRecord.ID}).Count(&approvals)
	if approvals != 1 {
		t.Fatalf("超期记录审批应物理删除（含软删行），保留未超期 1 条，实际 %d", approvals)
	}
}

func newLifecycleRetentionSvc(t *testing.T) *service.RetentionService {
	t.Helper()
	return service.NewRetentionService(
		repository.NewAuditRepository(testDB),
		repository.NewOutboxRepository(testDB),
		repository.NewArtifactRepository(testDB),
		repository.NewPlatformEventRepository(testDB),
		repository.NewPipelineRepository(testDB),
		repository.NewDeploymentRepository(testDB),
		nil,
	)
}
