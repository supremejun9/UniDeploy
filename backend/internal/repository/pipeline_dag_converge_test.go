package repository

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
	"github.com/unideploy/unideploy/pkg/errx"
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
	if _, err := repo.FinishRun(ctx, uuid.MustParse(runID), model.PipelineRunStatusAborted, lease); err != nil {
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

func seedDAGDeployment(t *testing.T, db *gorm.DB, runStatus, deploymentStatus string) (uuid.UUID, string, *model.DeploymentRecord) {
	t.Helper()
	app, _, record := seedStateFixture(t, db, deploymentStatus, nil, nil)
	pl := &model.Pipeline{ApplicationID: app.ID, Provider: model.PipelineProviderDAG}
	run := &model.PipelineRun{Provider: model.PipelineProviderDAG, Status: runStatus, Parameters: model.ParamMap{}}
	def := &model.PipelineNode{NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy}
	node := &model.PipelineRunNode{NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy, Status: model.NodeStatusRunning}
	mustCreate := func(row any) {
		t.Helper()
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("创建 %T: %v", row, err)
		}
	}
	mustCreate(pl)
	run.PipelineID, def.PipelineID = pl.ID, pl.ID
	mustCreate(run)
	mustCreate(def)
	node.RunID, node.NodeID = run.ID, def.ID
	mustCreate(node)
	key := "dag:" + node.ID + ":0"
	if err := db.Model(record).Update("idempotency_key", key).Error; err != nil {
		t.Fatal(err)
	}
	record.IdempotencyKey = &key
	t.Cleanup(func() {
		for _, row := range []any{node, def, run, pl} {
			if err := db.Unscoped().Delete(row).Error; err != nil {
				t.Errorf("清理 %T: %v", row, err)
			}
		}
	})
	return uuid.MustParse(run.ID), node.ID, record
}

func TestCloseUnclaimedDAGDeployments(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	_, _, orphan := seedDAGDeployment(t, db, model.PipelineRunStatusAborted, model.DeploymentStatusPendingApproval)
	_, _, active := seedDAGDeployment(t, db, model.PipelineRunStatusRunning, model.DeploymentStatusPendingApproval)
	_, oldNode, old := seedDAGDeployment(t, db, model.PipelineRunStatusRunning, model.DeploymentStatusApproved)
	_, _, manual := seedStateFixture(t, db, model.DeploymentStatusPendingApproval, nil, nil)
	if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", oldNode).Update("attempt", 1).Error; err != nil {
		t.Fatal(err)
	}
	if count, err := NewDeploymentRepository(db).CloseUnclaimedDAGDeployments(ctx, time.Now()); err != nil || count != 2 {
		t.Fatalf("收敛数量 = %d, err = %v; want 2", count, err)
	}
	for record, want := range map[*model.DeploymentRecord]string{
		orphan: model.DeploymentStatusRejected, old: model.DeploymentStatusFailed,
		active: model.DeploymentStatusPendingApproval, manual: model.DeploymentStatusPendingApproval,
	} {
		if got := reloadStateRecord(t, db, record.ID); got.Status != want {
			t.Errorf("部署 %s：status = %s, want %s", record.ID, got.Status, want)
		}
	}
}

func TestDAGRunChangeClosesOnlyUnclaimedDeployments(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	runs := NewPipelineRepository(db)
	deploys := NewDeploymentRepository(db)
	approvals := NewApprovalRepository(db)
	for _, action := range []string{"finish", "cancel", "retry"} {
		for _, initial := range []string{model.DeploymentStatusPendingApproval, model.DeploymentStatusApproved, model.DeploymentStatusPending} {
			t.Run(action+"/"+initial, func(t *testing.T) {
				runStatus := model.PipelineRunStatusRunning
				if action == "retry" {
					runStatus = model.PipelineRunStatusFailed
				}
				runID, nodeID, record := seedDAGDeployment(t, db, runStatus, initial)
				approvalStatus := model.ApprovalStatusApproved
				secondStepStatus := model.StepStatusApproved
				if initial == model.DeploymentStatusPendingApproval {
					approvalStatus, secondStepStatus = model.ApprovalStatusPending, model.StepStatusPending
				}
				approval := &model.DeploymentApproval{DeploymentID: record.ID, Status: approvalStatus, Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(time.Hour)}
				if err := db.Create(approval).Error; err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					db.Where("approval_id = ?", approval.ID).Delete(&model.ApprovalStep{})
					db.Unscoped().Delete(approval)
				})
				if err := db.Create(&[]model.ApprovalStep{
					{ApprovalID: approval.ID, StepOrder: 1, Status: model.StepStatusApproved},
					{ApprovalID: approval.ID, StepOrder: 2, Status: secondStepStatus},
				}).Error; err != nil {
					t.Fatal(err)
				}
				var lease pipeline.RunLease
				if action != "retry" {
					var err error
					lease, err = runs.ClaimRun(ctx, runID, "owner", time.Minute)
					if err != nil {
						t.Fatal(err)
					}
				}
				switch action {
				case "finish":
					if _, err := runs.FinishRun(ctx, runID, model.PipelineRunStatusAborted, lease); err != nil {
						t.Fatal(err)
					}
				case "cancel":
					if ok, err := runs.RequestRunCancel(ctx, runID.String()); !ok || err != nil {
						t.Fatalf("RequestRunCancel = (%v, %v)", ok, err)
					}
					if ok, err := runs.AbortUnleasedDAGRun(ctx, runID.String()); ok || err != nil {
						t.Fatalf("有效租约不可被中止: (%v, %v)", ok, err)
					}
					if renewed, requested, err := runs.RenewRunLease(ctx, runID, lease, time.Minute); !renewed || !requested || err != nil {
						t.Fatalf("持有者续租必须看到取消: (%v, %v, %v)", renewed, requested, err)
					}
				case "retry":
					if ok, err := runs.PrepareRunRetry(ctx, runID); !ok || err != nil {
						t.Fatalf("PrepareRunRetry = (%v, %v)", ok, err)
					}
				}
				wantStatus := initial
				switch initial {
				case model.DeploymentStatusPendingApproval:
					wantStatus, approvalStatus, secondStepStatus = model.DeploymentStatusRejected, model.ApprovalStatusRejected, model.StepStatusSkipped
				case model.DeploymentStatusApproved:
					wantStatus = model.DeploymentStatusFailed
				}
				got := reloadStateRecord(t, db, record.ID)
				if got.Status != wantStatus || (got.FinishedAt != nil) != (initial != model.DeploymentStatusPending) {
					t.Fatalf("status/finished_at = %s/%v, want %s (initial = %s)", got.Status, got.FinishedAt, wantStatus, initial)
				}
				head, err := approvals.FindByDeploymentID(ctx, record.ID)
				if err != nil || head.Status != approvalStatus {
					t.Fatalf("审批头 = %+v, err = %v; want %s", head, err, approvalStatus)
				}
				steps, err := approvals.FindStepsByApproval(ctx, approval.ID)
				if err != nil || len(steps) != 2 || steps[0].Status != model.StepStatusApproved || steps[1].Status != secondStepStatus {
					t.Fatalf("审批步骤 = %+v, err = %v; want approved/%s", steps, err, secondStepStatus)
				}
				if accepted, err := deploys.TransitionApprovedToPending(ctx, record.ID, time.Now()); accepted || err != nil {
					t.Fatalf("已收敛/受理记录不能再次领取: (%v, %v)", accepted, err)
				}
				if action == "retry" && initial == model.DeploymentStatusPendingApproval {
					assertRetryDeploymentAttempt(t, db, record, nodeID)
				}
			})
		}
	}
}

func TestDAGRejectionAndCancellationCommitOrder(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	runs := NewPipelineRepository(db)
	approvals := NewPipelineApprovalRepository(db)
	events := NewPlatformEventRepository(db)
	runs.SetEventSink(events)
	approvals.SetEventSink(events)
	for _, order := range []string{"reject-first", "cancel-first"} {
		for _, finalize := range []string{"owner", "expired-owner"} {
			t.Run(order+"/"+finalize, func(t *testing.T) {
				runID, deployNodeID, record := seedDAGDeployment(t, db, model.PipelineRunStatusRunning, model.DeploymentStatusApproved)
				save := func(row any) {
					t.Helper()
					if err := db.Create(row).Error; err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := db.Unscoped().Delete(row).Error; err != nil {
							t.Error(err)
						}
					})
				}
				load := func(row any, id string) {
					t.Helper()
					if err := db.Take(row, "id = ?", id).Error; err != nil {
						t.Fatal(err)
					}
				}
				var run model.PipelineRun
				load(&run, runID.String())
				actor := &model.User{Username: "ut-review-" + uuid.NewString()[:8], Role: model.RoleAdmin, AuthSource: model.AuthSourceLocal}
				save(actor)
				def := &model.PipelineNode{PipelineID: run.PipelineID, NodeName: "review", NodeType: model.NodeTypeApproval}
				save(def)
				node := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType,
					Status: model.NodeStatusRunning, Attempt: 2}
				save(node)
				approval := &model.PipelineApproval{RunID: run.ID, NodeRunID: node.ID, Status: model.ApprovalStatusPending,
					Approvers: model.StringList{actor.Username}, ExpiresAt: time.Now().Add(time.Hour), Attempt: node.Attempt}
				save(approval)
				t.Cleanup(func() {
					if err := db.Where("aggregate_type = ? AND aggregate_id = ?", model.AggregatePipeline, runID.String()).Delete(&model.PlatformEvent{}).Error; err != nil {
						t.Error(err)
					}
				})
				lease, err := runs.ClaimRun(ctx, runID, "review-owner", time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				cancel := func() {
					t.Helper()
					if ok, err := runs.RequestRunCancel(ctx, run.ID); !ok || err != nil {
						t.Fatalf("RequestRunCancel: %v, %v", ok, err)
					}
				}
				decide := func() (*model.PipelineApproval, error) {
					return approvals.Decide(ctx, run.ID, node.ID, node.Attempt, model.ApprovalStatusRejected, actor.ID, "changes required")
				}
				wantRun, wantNode, wantApproval, terminalTopic := model.PipelineRunStatusAborted, model.NodeStatusAborted, model.ApprovalStatusExpired, model.TopicPipelineAborted
				if order == "reject-first" {
					decided, err := decide()
					if err != nil || decided.Status != model.ApprovalStatusRejected || decided.RejectedBy == nil || *decided.RejectedBy != actor.Username {
						t.Fatalf("rejection must commit first: %+v, %v", decided, err)
					}
					wantRun, wantNode, wantApproval, terminalTopic = model.PipelineRunStatusFailed, model.NodeStatusFailed, model.ApprovalStatusRejected, model.TopicPipelineFailed
					cancel()
				} else {
					cancel()
					if decided, err := decide(); decided != nil || !errors.Is(err, model.ErrApprovalNotCurrent) {
						t.Fatalf("cancelled run must decline the decision: %+v, %v", decided, err)
					}
				}
				if finalize == "owner" {
					if status, err := runs.FinishRun(ctx, runID, model.PipelineRunStatusAborted, lease); status != wantRun || err != nil {
						t.Fatalf("FinishRun: %s, %v; want %s", status, err, wantRun)
					}
				} else {
					if err := db.Model(&model.PipelineRun{}).Where("id = ?", run.ID).Update("lease_expires_at", gorm.Expr("clock_timestamp() - interval '1 second'")).Error; err != nil {
						t.Fatal(err)
					}
					if updated, err := runs.AbortUnleasedDAGRun(ctx, run.ID); !updated || err != nil {
						t.Fatalf("AbortUnleasedDAGRun: %v, %v", updated, err)
					}
				}
				var done model.PipelineRun
				load(&done, run.ID)
				if done.Status != wantRun || done.CancelRequested || done.FinishedAt == nil || done.LeaseOwner != "" || done.LeaseExpiresAt != nil || (done.FailureDetail != nil) != (order == "reject-first") {
					t.Fatalf("unexpected terminal run: %+v", done)
				}
				var persisted model.PipelineRunNode
				load(&persisted, node.ID)
				if persisted.Status != wantNode || persisted.FinishedAt == nil || persisted.Attempt != node.Attempt || (persisted.ExternalRef == approval.ID) != (order == "reject-first") {
					t.Fatalf("unexpected terminal approval node: %+v", persisted)
				}
				var decided model.PipelineApproval
				load(&decided, approval.ID)
				if decided.Status != wantApproval || (decided.RejectedBy != nil) != (order == "reject-first") {
					t.Fatalf("unexpected terminal approval: %+v", decided)
				}
				if child := reloadStateRecord(t, db, record.ID); child.Status != model.DeploymentStatusFailed || child.StartedAt != nil || child.FinishedAt == nil {
					t.Fatalf("unclaimed child deployment was not closed: %+v", child)
				}
				var outbox []model.PlatformEvent
				if err := db.Where("aggregate_type = ? AND aggregate_id = ?", model.AggregatePipeline, run.ID).Find(&outbox).Error; err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"": terminalTopic + ":" + wantRun, node.ID: model.TopicPipelineNodeStatus + ":" + wantNode,
					deployNodeID: model.TopicPipelineNodeStatus + ":" + model.NodeStatusAborted}
				for _, event := range outbox {
					key, _ := event.Payload["node_run_id"].(string)
					status, _ := event.Payload["status"].(string)
					if want[key] != event.Topic+":"+status || event.Payload["run_id"] != run.ID || event.Payload["application_id"] != record.ApplicationID {
						t.Fatalf("unexpected or duplicate outbox event: %+v", event)
					}
					delete(want, key)
				}
				if len(want) != 0 {
					t.Fatalf("missing outbox events: %v", want)
				}
			})
		}
	}
}

func TestApplicationCleanupBlocksPipelineAndMemberMutations(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	runID, nodeID, record := seedDAGDeployment(t, db, model.PipelineRunStatusFailed, model.DeploymentStatusSuccess)
	load := func(out any, id string) {
		t.Helper()
		if err := db.Take(out, "id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
	}
	applied := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	record.Target = &model.DeploymentTarget{ArgoURL: "https://argo.example.test", ArgoUID: "test-uid", Name: "release-dev",
		Namespace: "release", Project: "dev", Server: "https://k8s.example.test", RepoURL: "https://git.example.test/config.git", Revision: "main", Path: "dev"}
	record.AppliedAt, record.ArgoCDApplicationName, record.Namespace = &applied, record.Target.Name, record.Target.Namespace
	if err := db.Model(record).Select("Target", "AppliedAt", "ArgoCDApplicationName", "Namespace").Updates(record).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.PipelineRunNode{}).Where("id = ?", nodeID).Updates(map[string]any{
		"status": model.NodeStatusFailed, "external_ref": record.ID, "log_snapshot": "write failed", "finished_at": applied,
	}).Error; err != nil {
		t.Fatal(err)
	}
	approval := &model.PipelineApproval{RunID: runID.String(), NodeRunID: nodeID, Approvers: model.StringList{"reviewer"}, ExpiresAt: time.Now().Add(time.Hour)}
	if err := db.Create(approval).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Delete(approval).Error })
	members := NewApplicationMemberRepository(db)
	user := model.User{Username: "ut-delete-" + model.NewUUID()[:8], AuthSource: model.AuthSourceLocal}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("user_id = ?", user.ID).Delete(&model.ApplicationMember{}).Error
		_ = db.Unscoped().Delete(&user).Error
	})
	if err := members.Add(ctx, record.ApplicationID, user.ID, model.AppMemberRoleOwner); err != nil {
		t.Fatal(err)
	}
	var beforeRun model.PipelineRun
	var beforeNode model.PipelineRunNode
	var beforePipeline model.Pipeline
	var beforeDef model.PipelineNode
	var beforeApproval model.PipelineApproval
	load(&beforeRun, runID.String())
	load(&beforeNode, nodeID)
	load(&beforePipeline, beforeRun.PipelineID)
	load(&beforeDef, beforeNode.NodeID)
	load(&beforeApproval, approval.ID)
	beforeRecord := reloadStateRecord(t, db, record.ID)

	id := record.ApplicationID
	plan := []model.ApplicationDeletionTarget{{EnvironmentID: record.EnvironmentID, Target: *record.Target, State: model.ApplicationDeleteSent}}
	until := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	if err := db.Model(&model.Application{ID: id}).Select("DeletionPlan", "DeletionClaimUntil").Updates(&model.Application{
		DeletionPlan: plan, DeletionClaimUntil: &until,
	}).Error; err != nil {
		t.Fatal(err)
	}
	pipelines := NewPipelineRepository(db)
	rejected := func(action string, err error) {
		t.Helper()
		if errx.Code(err) != 40901 {
			t.Fatalf("%s must reject while cleanup owns the app: %v", action, err)
		}
	}
	rejected("change member role", members.Add(ctx, id, user.ID, model.AppMemberRoleMember))
	rejected("remove member", members.Remove(ctx, id, user.ID))
	_, err := pipelines.Upsert(ctx, &model.Pipeline{ApplicationID: id, JenkinsJob: "new-job"})
	rejected("save pipeline", err)
	rejected("replace DAG", pipelines.ReplaceNodes(ctx, beforeRun.PipelineID, nil))
	rejected("trigger pipeline", pipelines.CreateRun(ctx, &model.PipelineRun{PipelineID: beforeRun.PipelineID, Parameters: model.ParamMap{}}))
	changed, err := pipelines.PrepareRunRetry(ctx, runID)
	rejected("retry DAG", err)
	if changed {
		t.Fatal("rejected retry must not report a new attempt")
	}

	role, found, err := members.RoleOf(ctx, id, user.ID)
	if err != nil || !found || role != model.AppMemberRoleOwner {
		t.Fatalf("member role changed: %q (%v)", role, err)
	}
	var runs int64
	if err := db.Model(&model.PipelineRun{}).Where("pipeline_id = ?", beforeRun.PipelineID).Count(&runs).Error; err != nil || runs != 1 {
		t.Fatalf("rejected trigger created a run: count=%d err=%v", runs, err)
	}
	for _, pair := range []struct {
		id            string
		before, after any
	}{
		{runID.String(), &beforeRun, &model.PipelineRun{}}, {nodeID, &beforeNode, &model.PipelineRunNode{}},
		{beforePipeline.ID, &beforePipeline, &model.Pipeline{}}, {beforeDef.ID, &beforeDef, &model.PipelineNode{}},
		{approval.ID, &beforeApproval, &model.PipelineApproval{}}, {record.ID, beforeRecord, &model.DeploymentRecord{}},
	} {
		load(pair.after, pair.id)
		if !reflect.DeepEqual(pair.before, pair.after) {
			t.Errorf("cleanup rejection changed %T %s", pair.before, pair.id)
		}
	}
}

func assertRetryDeploymentAttempt(t *testing.T, db *gorm.DB, old *model.DeploymentRecord, nodeID string) {
	t.Helper()
	ctx := context.Background()
	var node model.PipelineRunNode
	if err := db.First(&node, "id = ?", nodeID).Error; err != nil || node.Attempt != 1 || node.Status != model.NodeStatusPending {
		t.Fatalf("重试后的节点状态 = %s/%d, err = %v; want pending/1", node.Status, node.Attempt, err)
	}
	if err := db.Model(&node).Update("status", model.NodeStatusRunning).Error; err != nil {
		t.Fatal(err)
	}
	candidate := &model.DeploymentRecord{ApplicationID: old.ApplicationID, EnvironmentID: old.EnvironmentID, ImageTag: "v2", Operator: "ut", Status: model.DeploymentStatusPendingApproval, IdempotencyKey: old.IdempotencyKey}
	buildApproval := func(rec *model.DeploymentRecord) *model.DeploymentApproval {
		return &model.DeploymentApproval{DeploymentID: rec.ID, Approvers: model.StringList{"alice"}, ExpiresAt: time.Now().Add(time.Hour)}
	}
	approvals := NewApprovalRepository(db)
	deploys := NewDeploymentRepository(db)
	if err := approvals.CreateWithDeploymentTx(ctx, candidate, buildApproval, nil, nil); !errors.Is(err, model.ErrObsoleteDAGDeployment) {
		t.Fatalf("过时代次不得创建审批部署，error = %v", err)
	}
	candidate.Status = model.DeploymentStatusPending
	if err := deploys.Create(ctx, candidate); !errors.Is(err, model.ErrObsoleteDAGDeployment) {
		t.Fatalf("过时代次不得受理免审批部署，error = %v", err)
	}
	key := "dag:" + node.ID + ":1"
	candidate.IdempotencyKey, candidate.Status = &key, model.DeploymentStatusPendingApproval
	if err := approvals.CreateWithDeploymentTx(ctx, candidate, buildApproval, nil, nil); err != nil {
		t.Fatalf("旧审批释放后，新代次应能在同一环境发起审批: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Where("deployment_id = ?", candidate.ID).Delete(&model.DeploymentApproval{}) })
	actor := &model.User{Username: "alice", Role: model.RoleOps}
	if err := db.Create(actor).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(actor) })
	if ok, err := approvals.ApproveTx(ctx, candidate.ID, actor.ID, ""); !ok || err != nil {
		t.Fatalf("批准新代次: (%v, %v)", ok, err)
	}
	if ok, err := deploys.TransitionApprovedToPending(ctx, candidate.ID, time.Now()); !ok || err != nil {
		t.Fatalf("领取新代次: (%v, %v)", ok, err)
	}
}
