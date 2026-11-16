package executors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/internal/repository"
)

// approvalTestDB 审批执行器测试共用 Postgres 连接；库不可达时跳过（与 service 层同策略）
func approvalTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DB_URL")
	if dsn == "" {
		dsn = "host=localhost port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Skipf("Postgres 测试库不可达，跳过: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Skipf("获取连接池失败，跳过: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(ctx); err != nil {
		t.Skipf("Postgres 测试库不可达，跳过: %v", err)
	}
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}, &model.PipelineApproval{}); err != nil {
		t.Fatalf("迁移审批表失败: %v", err)
	}
	t.Cleanup(func() {
		db.Where("1=1").Delete(&model.PipelineApproval{})
	})
	return db
}

// seedApprovalRun 创建最小外键链（app → pipeline → node 定义 → run → run_node），
// 返回 run 与运行节点 ID
func seedApprovalRun(t *testing.T, db *gorm.DB) (runID string, nodeRunID string) {
	t.Helper()
	app := &model.Application{Name: fmt.Sprintf("ut-approval-%d", time.Now().UnixNano()), GitRepo: "https://git.example.com/ut/app.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "ut/approval"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	def := &model.PipelineNode{PipelineID: pl.ID, NodeName: "approval-1", NodeType: model.NodeTypeApproval}
	if err := db.Create(def).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusRunning}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	node := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: "approval-1", NodeType: model.NodeTypeApproval, Status: model.NodeStatusRunning}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("创建运行节点失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("run_id = ?", run.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("node_run_id IN (?)", db.Model(&model.PipelineApproval{}).Select("id").Where("run_id = ?", run.ID)).Delete(&model.PipelineApproval{})
		db.Unscoped().Where("run_id = ?", run.ID).Delete(&model.PipelineApproval{})
		db.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineNode{})
		db.Unscoped().Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return run.ID, node.ID
}

// approvalTaskContext 构造挂到真实 nodeRunID 的执行上下文（日志/产出收集）
func approvalTaskContext(cfg model.JSONMap, runID, nodeRunID string) (*pipeline.TaskContext, *[]string, *map[string]string) {
	logs := &[]string{}
	outputs := &map[string]string{}
	tc := &pipeline.TaskContext{
		RunID:          uuid.MustParse(runID),
		NodeRunID:      uuid.MustParse(nodeRunID),
		Node:           &model.PipelineNode{NodeName: "approval-1", NodeType: model.NodeTypeApproval, Config: cfg},
		ReportStatus:   func(string) {},
		SetExternalRef: func(string) {},
		WriteLog:       func(line string) { *logs = append(*logs, line) },
		ReportOutput:   func(k, v string) { (*outputs)[k] = v },
	}
	return tc, logs, outputs
}

func newFastApprovalExecutor(db *gorm.DB) *ApprovalExecutor {
	// 与装配处同源：审批单仓库 + 通知 outbox + 流水线/应用查询（同一测试库）
	repo := repository.NewPipelineApprovalRepository(db)
	e := NewApprovalExecutor(repo, repository.NewOutboxRepository(db),
		repository.NewPipelineRepository(db), repository.NewApplicationRepository(db))
	e.PollInterval = 10 * time.Millisecond
	return e
}

// TestApprovalExecuteCreatesApproval 建单：审批人解析正确、截止时间合理，日志提示审批人
func TestApprovalExecuteCreatesApproval(t *testing.T) {
	db := approvalTestDB(t)
	runID, nodeRunID := seedApprovalRun(t, db)
	tc, logs, _ := approvalTaskContext(model.JSONMap{"approvers": " alice , bob ,", "timeout_hours": "2"}, runID, nodeRunID)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := newFastApprovalExecutor(db).Execute(ctx, tc)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等待期被取消应返回 ctx 错误，got %v", err)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "alice, bob") {
		t.Errorf("日志应提示审批人，got: %s", joined)
	}
	var count int64
	db.Model(&model.PipelineApproval{}).Where("node_run_id = ?", nodeRunID).Count(&count)
	if count != 1 {
		t.Fatalf("应恰好创建 1 张审批单，got %d", count)
	}
	var approval model.PipelineApproval
	db.Where("node_run_id = ?", nodeRunID).First(&approval)
	if len(approval.Approvers) != 2 || approval.Approvers[0] != "alice" {
		t.Errorf("审批人应 trim 去空后解析为 [alice bob]，got %v", approval.Approvers)
	}
	if time.Until(approval.ExpiresAt) > 2*time.Hour+time.Minute {
		t.Errorf("截止时间应约 2 小时后，got %v", approval.ExpiresAt)
	}
}

// TestApprovalExecuteMissingApprovers 缺审批人报配置错误，不建单
func TestApprovalExecuteMissingApprovers(t *testing.T) {
	db := approvalTestDB(t)
	runID, nodeRunID := seedApprovalRun(t, db)
	tc, _, _ := approvalTaskContext(model.JSONMap{}, runID, nodeRunID)
	if err := newFastApprovalExecutor(db).Execute(context.Background(), tc); err == nil {
		t.Fatal("缺 approvers 应报错")
	}
	var count int64
	db.Model(&model.PipelineApproval{}).Where("node_run_id = ?", nodeRunID).Count(&count)
	if count != 0 {
		t.Fatal("配置错误时不应建单")
	}
}

// TestApprovalExecuteResumeFromTerminal 重启重放衔接：终态单快返，不重复建单
func TestApprovalExecuteResumeFromTerminal(t *testing.T) {
	db := approvalTestDB(t)
	by := "alice"
	comment := "ok"
	cases := []struct {
		name      string
		status    string
		wantErr   bool
		wantOutpu bool
	}{
		{"approved 快返 success", model.ApprovalStatusApproved, false, true},
		{"rejected 快返 failed", model.ApprovalStatusRejected, true, false},
		{"expired 快返 failed", model.ApprovalStatusExpired, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runID, nodeRunID := seedApprovalRun(t, db)
			approval := &model.PipelineApproval{
				RunID: runID, NodeRunID: nodeRunID, Status: c.status,
				Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(time.Hour),
				ApprovedBy: &by, Comment: &comment,
			}
			if err := db.Create(approval).Error; err != nil {
				t.Fatalf("预置审批单失败: %v", err)
			}
			// 模拟重启重放事实源：崩溃前 external_ref 已落库（发现 40 的同次执行判定依据）
			if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", nodeRunID).
				Update("external_ref", approval.ID).Error; err != nil {
				t.Fatalf("回填节点 external_ref 失败: %v", err)
			}
			tc, _, outputs := approvalTaskContext(model.JSONMap{"approvers": "alice"}, runID, nodeRunID)
			err := newFastApprovalExecutor(db).Execute(context.Background(), tc)
			if c.wantErr && err == nil {
				t.Fatalf("%s 应报错", c.status)
			}
			if !c.wantErr {
				if err != nil {
					t.Fatalf("%s 不应报错，got %v", c.status, err)
				}
				if !c.wantOutpu || (*outputs)["APPROVED_BY"] != "alice" || (*outputs)["APPROVAL_COMMENT"] != "ok" {
					t.Errorf("approved 应产出审批人与意见，got %v", *outputs)
				}
			}
			var count int64
			db.Model(&model.PipelineApproval{}).Where("node_run_id = ?", nodeRunID).Count(&count)
			if count != 1 {
				t.Errorf("终态复用不应新建审批单，got %d", count)
			}
			var fresh model.PipelineApproval
			db.Where("node_run_id = ?", nodeRunID).First(&fresh)
			if fresh.Status != c.status {
				t.Errorf("同次执行恢复重放不应改写审批单状态，期望 %s 实际 %s", c.status, fresh.Status)
			}
		})
	}
}

// TestApprovalExecuteRetryReopensApproval 发现 40：失败重试（external_ref 已清空、
// attempt+1）不得沿用上一轮终态审批决策——原单重置 pending 重新审批、
// 清空上一轮审批人与意见，并经 SetExternalRef 恢复审批单关联
func TestApprovalExecuteRetryReopensApproval(t *testing.T) {
	db := approvalTestDB(t)
	runID, nodeRunID := seedApprovalRun(t, db)
	by := "alice"
	approval := &model.PipelineApproval{
		RunID: runID, NodeRunID: nodeRunID, Status: model.ApprovalStatusApproved,
		Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(-time.Hour),
		ApprovedBy: &by, Comment: &by,
	}
	if err := db.Create(approval).Error; err != nil {
		t.Fatalf("预置上一轮审批单失败: %v", err)
	}
	// PrepareRunRetry 后的事实源：external_ref 已清空、attempt 已 +1
	if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", nodeRunID).
		Updates(map[string]any{"external_ref": "", "attempt": 1}).Error; err != nil {
		t.Fatalf("模拟重试重置节点行失败: %v", err)
	}
	refs := &[]string{}
	logs := &[]string{}
	tc := &pipeline.TaskContext{
		RunID:        uuid.MustParse(runID),
		NodeRunID:    uuid.MustParse(nodeRunID),
		Node:         &model.PipelineNode{NodeName: "approval-1", NodeType: model.NodeTypeApproval, Config: model.JSONMap{"approvers": "alice", "timeout_hours": "2"}},
		Attempt:      1,
		ReportStatus: func(string) {},
		SetExternalRef: func(ref string) {
			*refs = append(*refs, ref)
		},
		WriteLog:     func(line string) { *logs = append(*logs, line) },
		ReportOutput: func(string, string) {},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := newFastApprovalExecutor(db).Execute(ctx, tc); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("重置后的 pending 单应继续等待审批，got %v", err)
	}
	var fresh model.PipelineApproval
	db.Where("node_run_id = ?", nodeRunID).First(&fresh)
	if fresh.Status != model.ApprovalStatusPending {
		t.Errorf("重试应把上一轮终态单重置为 pending，实际 %s", fresh.Status)
	}
	if fresh.ApprovedBy != nil || fresh.Comment != nil {
		t.Errorf("重置应清空上一轮审批人与意见，got %v/%v", *fresh.ApprovedBy, *fresh.Comment)
	}
	if time.Until(fresh.ExpiresAt) <= time.Hour {
		t.Errorf("重置应刷新截止时间（timeout_hours=2），got %v", fresh.ExpiresAt)
	}
	if len(*refs) == 0 || (*refs)[len(*refs)-1] != fresh.ID {
		t.Errorf("重试路径应经 SetExternalRef 恢复审批单关联，refs=%v", *refs)
	}
	joined := strings.Join(*logs, "\n")
	if !strings.Contains(joined, "重新开放") {
		t.Errorf("日志应提示重试重新审批，got: %s", joined)
	}
}

// TestApprovalExecutePendingExpiry pending 且已过截止：先置 expired 再报 failed
func TestApprovalExecutePendingExpiry(t *testing.T) {
	db := approvalTestDB(t)
	runID, nodeRunID := seedApprovalRun(t, db)
	approval := &model.PipelineApproval{
		RunID: runID, NodeRunID: nodeRunID, Status: model.ApprovalStatusPending,
		Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(-time.Minute),
	}
	if err := db.Create(approval).Error; err != nil {
		t.Fatalf("预置审批单失败: %v", err)
	}
	tc, _, _ := approvalTaskContext(model.JSONMap{"approvers": "alice"}, runID, nodeRunID)
	err := newFastApprovalExecutor(db).Execute(context.Background(), tc)
	if err == nil || !strings.Contains(err.Error(), "审批超时") {
		t.Fatalf("过期单应报审批超时，got %v", err)
	}
	var fresh model.PipelineApproval
	db.Where("node_run_id = ?", nodeRunID).First(&fresh)
	if fresh.Status != model.ApprovalStatusExpired {
		t.Errorf("过期单应被置为 expired，got %s", fresh.Status)
	}
}

// TestApprovalExecutePendingApprove 轮询期间审批人通过：节点 success 并产出
func TestApprovalExecutePendingApprove(t *testing.T) {
	db := approvalTestDB(t)
	runID, nodeRunID := seedApprovalRun(t, db)
	tc, _, outputs := approvalTaskContext(model.JSONMap{"approvers": "alice"}, runID, nodeRunID)

	// 30ms 后模拟审批人通过（轮询间隔 10ms，足够覆盖多拍）
	go func() {
		time.Sleep(30 * time.Millisecond)
		db.Model(&model.PipelineApproval{}).Where("node_run_id = ?", nodeRunID).
			Updates(map[string]any{"status": model.ApprovalStatusApproved, "approved_by": "alice"})
	}()
	if err := newFastApprovalExecutor(db).Execute(context.Background(), tc); err != nil {
		t.Fatalf("审批通过后节点应 success，got %v", err)
	}
	if (*outputs)["APPROVED_BY"] != "alice" {
		t.Errorf("应产出 APPROVED_BY=alice，got %v", *outputs)
	}
}
