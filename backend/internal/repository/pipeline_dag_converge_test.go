package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// 发现 39/44 收敛链路测试：运行终态时附属状态（节点行/审批单/DAG 部署互斥）
// 必须同步收敛，写库丢失时由清理器兜底

func seedTerminalRunFixture(t *testing.T, runStatus string) (runID string, nodeIDs map[string]string, approvalID string) {
	t.Helper()
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}, &model.PipelineApproval{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	app := &model.Application{Name: "ut-converge-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/converge.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-converge"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: runStatus, Parameters: model.ParamMap{}}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	nodeIDs = map[string]string{}
	seed := func(name, status string) string {
		t.Helper()
		def := &model.PipelineNode{PipelineID: pl.ID, NodeName: name, NodeType: "shell"}
		if err := db.Create(def).Error; err != nil {
			t.Fatalf("创建节点定义 %s 失败: %v", name, err)
		}
		n := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: name, NodeType: "shell", ConfigSnapshot: model.JSONMap{}, Status: status}
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点 %s 失败: %v", name, err)
		}
		t.Cleanup(func() {
			db.Unscoped().Where("id = ?", n.ID).Delete(&model.PipelineRunNode{})
			db.Unscoped().Where("id = ?", def.ID).Delete(&model.PipelineNode{})
		})
		return n.ID
	}
	nodeIDs["done"] = seed("done", model.NodeStatusSuccess)
	nodeIDs["hang"] = seed("hang", model.NodeStatusRunning)
	nodeIDs["wait"] = seed("wait", model.NodeStatusPending)
	approval := &model.PipelineApproval{
		RunID: run.ID, NodeRunID: nodeIDs["hang"], Status: model.ApprovalStatusPending,
		Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := db.Create(approval).Error; err != nil {
		t.Fatalf("创建审批单失败: %v", err)
	}
	approvalID = approval.ID
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", approval.ID).Delete(&model.PipelineApproval{})
		db.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return run.ID, nodeIDs, approvalID
}

// 发现 44：FinishRun 终态写入与附属状态收敛同事务——自杀/取消路径的
// 节点行 running / 审批单 pending 在 run 落终态时一并收敛
func TestFinishRunConvergesSideState(t *testing.T) {
	db := repoTestDB(t)
	repo := NewPipelineRepository(db)
	ctx := context.Background()
	runID, nodeIDs, approvalID := seedTerminalRunFixture(t, model.PipelineRunStatusRunning)

	lease := pipeline.RunLease{Owner: "ut-owner", Generation: 1}
	if _, err := repo.ClaimRun(ctx, uuid.MustParse(runID), lease.Owner, time.Minute); err != nil {
		t.Fatalf("认领租约失败: %v", err)
	}
	if err := repo.FinishRun(ctx, uuid.MustParse(runID), model.PipelineRunStatusAborted, lease); err != nil {
		t.Fatalf("FinishRun 失败: %v", err)
	}

	var hang model.PipelineRunNode
	if err := db.Where("id = ?", nodeIDs["hang"]).First(&hang).Error; err != nil {
		t.Fatalf("回读 running 节点失败: %v", err)
	}
	if hang.Status != model.NodeStatusAborted || hang.FinishedAt == nil {
		t.Errorf("running 节点应收敛 aborted 并带 finished_at，实际 %s/%v", hang.Status, hang.FinishedAt)
	}
	var wait model.PipelineRunNode
	if err := db.Where("id = ?", nodeIDs["wait"]).First(&wait).Error; err != nil {
		t.Fatalf("回读 pending 节点失败: %v", err)
	}
	if wait.Status != model.NodeStatusSkipped {
		t.Errorf("pending 节点应级联 skipped，实际 %s", wait.Status)
	}
	var done model.PipelineRunNode
	if err := db.Where("id = ?", nodeIDs["done"]).First(&done).Error; err != nil {
		t.Fatalf("回读 success 节点失败: %v", err)
	}
	if done.Status != model.NodeStatusSuccess {
		t.Errorf("success 节点不得被改写，实际 %s", done.Status)
	}
	var approval model.PipelineApproval
	if err := db.Where("id = ?", approvalID).First(&approval).Error; err != nil {
		t.Fatalf("回读审批单失败: %v", err)
	}
	if approval.Status != model.ApprovalStatusExpired {
		t.Errorf("未决审批单应随终态收敛 expired，实际 %s", approval.Status)
	}
}

// 发现 44：清理器兜底——终态 run 的悬挂节点行/审批单被批量收敛；
// 在途 run 的行不受影响
func TestSweepTerminalRunOrphans(t *testing.T) {
	db := repoTestDB(t)
	repo := NewPipelineRepository(db)
	ctx := context.Background()
	// terminalRun 已终态但行悬挂（模拟收敛写库丢失）；activeRun 在途不受影响
	_, nodeIDs, approvalID := seedTerminalRunFixture(t, model.PipelineRunStatusAborted)
	_, activeNodeIDs, activeApprovalID := seedTerminalRunFixture(t, model.PipelineRunStatusRunning)

	now := time.Now()
	expired, err := repo.ExpirePendingOfTerminalRuns(ctx, now)
	if err != nil {
		t.Fatalf("ExpirePendingOfTerminalRuns 失败: %v", err)
	}
	converged, err := repo.ConvergeNodesOfTerminalRuns(ctx, now)
	if err != nil {
		t.Fatalf("ConvergeNodesOfTerminalRuns 失败: %v", err)
	}
	if expired < 1 || converged < 2 {
		t.Fatalf("应至少收敛 1 张审批单 2 行节点，实际 expired=%d converged=%d", expired, converged)
	}

	var approval model.PipelineApproval
	if err := db.Where("id = ?", approvalID).First(&approval).Error; err != nil {
		t.Fatalf("回读审批单失败: %v", err)
	}
	if approval.Status != model.ApprovalStatusExpired {
		t.Errorf("终态 run 的审批单应 expired，实际 %s", approval.Status)
	}
	var activeApproval model.PipelineApproval
	if err := db.Where("id = ?", activeApprovalID).First(&activeApproval).Error; err != nil {
		t.Fatalf("回读在途 run 审批单失败: %v", err)
	}
	if activeApproval.Status != model.ApprovalStatusPending {
		t.Errorf("在途 run 的审批单不得被清理，实际 %s", activeApproval.Status)
	}

	var hang, activeRunning model.PipelineRunNode
	db.Where("id = ?", nodeIDs["hang"]).First(&hang)
	db.Where("id = ?", activeNodeIDs["hang"]).First(&activeRunning)
	if hang.Status != model.NodeStatusAborted {
		t.Errorf("终态 run 的 running 节点应 aborted，实际 %s", hang.Status)
	}
	if activeRunning.Status != model.NodeStatusRunning {
		t.Errorf("在途 run 的 running 节点不得被动，实际 %s", activeRunning.Status)
	}
	var activePending model.PipelineRunNode
	db.Where("id = ?", activeNodeIDs["wait"]).First(&activePending)
	if activePending.Status != model.NodeStatusPending {
		t.Errorf("在途 run 的 pending 节点不得被动，实际 %s", activePending.Status)
	}
}

// 发现 44：终态 run 的 DAG pending_approval 部署记录批量拒绝（释放 app+env 互斥）；
// 非 DAG 记录与在途 run 的记录不受影响
func TestRejectDAGDeploymentsOfTerminalRuns(t *testing.T) {
	db := repoTestDB(t)
	repo := NewDeploymentRepository(db)
	ctx := context.Background()

	mkDAGRecord := func(t *testing.T, key string, status string, nodeRunID string, runStatus string) (recordID string, cleanup func()) {
		t.Helper()
		app, _, record := seedStateFixture(t, db, status, nil, nil)
		record.IdempotencyKey = &key
		if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
			Update("idempotency_key", key).Error; err != nil {
			t.Fatalf("回填幂等键失败: %v", err)
		}
		if nodeRunID != "" {
			// node_run_id → 终态 run 外键链
			pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-dagreject"}
			if err := db.Create(pl).Error; err != nil {
				t.Fatalf("创建流水线失败: %v", err)
			}
			run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: runStatus, Parameters: model.ParamMap{}}
			if err := db.Create(run).Error; err != nil {
				t.Fatalf("创建运行失败: %v", err)
			}
			def := &model.PipelineNode{PipelineID: pl.ID, NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy}
			if err := db.Create(def).Error; err != nil {
				t.Fatalf("创建节点定义失败: %v", err)
			}
			n := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy, ConfigSnapshot: model.JSONMap{}, Status: model.NodeStatusRunning}
			if err := db.Create(n).Error; err != nil {
				t.Fatalf("创建节点失败: %v", err)
			}
			// 用真实 node_run_id 重建幂等键（seed 传入的 key 仅占位）
			real := "dag:" + n.ID + ":0"
			db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).Update("idempotency_key", real)
			t.Cleanup(func() {
				db.Unscoped().Where("id = ?", n.ID).Delete(&model.PipelineRunNode{})
				db.Unscoped().Where("id = ?", def.ID).Delete(&model.PipelineNode{})
				db.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
				db.Unscoped().Where("id = ?", pl.ID).Delete(&model.Pipeline{})
			})
		}
		return record.ID, func() {}
	}

	orphanID, _ := mkDAGRecord(t, "dag:placeholder:0", model.DeploymentStatusPendingApproval, "real", model.PipelineRunStatusAborted)
	activeID, _ := mkDAGRecord(t, "dag:placeholder-active:0", model.DeploymentStatusPendingApproval, "real", model.PipelineRunStatusRunning)
	manualID, _ := mkDAGRecord(t, "", model.DeploymentStatusPendingApproval, "", "")

	rejected, err := repo.RejectDAGDeploymentsOfTerminalRuns(ctx, time.Now())
	if err != nil {
		t.Fatalf("RejectDAGDeploymentsOfTerminalRuns 失败: %v", err)
	}
	if rejected != 1 {
		t.Fatalf("应恰好拒绝 1 条终态 run 的 DAG 记录，实际 %d", rejected)
	}
	assertRecordStatus := func(id string, want string, ctx string) {
		t.Helper()
		var got model.DeploymentRecord
		if err := db.Where("id = ?", id).First(&got).Error; err != nil {
			t.Fatalf("回读记录失败: %v", err)
		}
		if got.Status != want {
			t.Errorf("%s: 期望 %s 实际 %s", ctx, want, got.Status)
		}
	}
	assertRecordStatus(orphanID, model.DeploymentStatusRejected, "终态 run 的 DAG 记录")
	assertRecordStatus(activeID, model.DeploymentStatusPendingApproval, "在途 run 的 DAG 记录")
	assertRecordStatus(manualID, model.DeploymentStatusPendingApproval, "非 DAG 记录")
}
