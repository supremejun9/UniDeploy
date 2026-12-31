package repository

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// T5 验收用例 1：并发重试唯一化。
// 败者路径用行锁确定性制造（不依赖调度时序运气）：外部「赢家事务」先持有
// pipeline_runs 行锁并把状态改为 running（未提交），此时 repo.PrepareRunRetry
// 的状态预检读到 failed 放行、节点重置执行、主行 UPDATE 阻塞在行锁上——
// 用 pg_stat_activity 探测到锁等待后赢家提交，败者主行 CAS 命中 0 行。
// 断言：败者返回 false 且其事务回滚，不得动 winner 语义下的节点状态。
// 旧实现（节点重置无条件先行、主行更新不看 RowsAffected 且恒返回 true）：
// 败者返回 true 且把 b/c 重置为 pending，本用例 RED。
func TestPrepareRunRetry_ConcurrentWinnerOnly(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	repo := NewPipelineRepository(db)
	ctx := context.Background()

	// pipeline_runs.pipeline_id 有外键：落真实 pipeline 行
	app := &model.Application{Name: "ut-lease-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/lease.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-lease"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineNode{})
		db.Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Where("id = ?", app.ID).Delete(&model.Application{})
	})

	run := &model.PipelineRun{
		PipelineID: pl.ID,
		Status:     model.PipelineRunStatusFailed,
		Provider:   model.PipelineProviderDAG,
		Parameters: model.ParamMap{},
	}
	if err := repo.CreateRun(ctx, run); err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}

	seedNode := func(name, status string) {
		t.Helper()
		def := &model.PipelineNode{PipelineID: pl.ID, NodeName: name, NodeType: "shell"}
		if err := db.Create(def).Error; err != nil {
			t.Fatalf("创建节点定义 %s 失败: %v", name, err)
		}
		n := &model.PipelineRunNode{
			RunID:          run.ID,
			NodeID:         def.ID,
			NodeName:       name,
			NodeType:       "shell",
			ConfigSnapshot: model.JSONMap{},
			Status:         status,
		}
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点 %s 失败: %v", name, err)
		}
	}
	seedNode("a", model.NodeStatusSuccess)
	seedNode("b", model.NodeStatusFailed)
	seedNode("c", model.NodeStatusRunning)

	// 赢家事务：持有 run 行锁并把状态改为 running（未提交）——模拟并发赢家
	// 已越过主行 CAS 的瞬间；败者的主行 UPDATE 将阻塞在此锁上
	tx0 := db.Begin()
	if tx0.Error != nil {
		t.Fatalf("开启赢家事务失败: %v", tx0.Error)
	}
	if err := tx0.Model(&model.PipelineRun{}).
		Where("id = ?", run.ID).
		Update("status", model.PipelineRunStatusRunning).Error; err != nil {
		tx0.Rollback()
		t.Fatalf("赢家事务置 running 失败: %v", err)
	}

	done := make(chan bool, 1)
	go func() {
		ok, err := repo.PrepareRunRetry(ctx, uuid.MustParse(run.ID))
		if err != nil {
			t.Errorf("PrepareRunRetry error = %v（败者应返回 false 而非错误）", err)
			ok = false
		}
		done <- ok
	}()
	waitForPipelineRunsLockWaiter(t, db)
	if err := tx0.Commit().Error; err != nil {
		t.Fatalf("赢家事务提交失败: %v", err)
	}

	if ok := <-done; ok {
		t.Fatal("败者 PrepareRunRetry 必须返回 false（主行 CAS 0 行），实际 true")
	}

	var fresh model.PipelineRun
	if err := db.Where("id = ?", run.ID).First(&fresh).Error; err != nil {
		t.Fatalf("回读运行失败: %v", err)
	}
	if fresh.Status != model.PipelineRunStatusRunning {
		t.Errorf("run status = %q, want running（赢家语义）", fresh.Status)
	}
	var nodes []model.PipelineRunNode
	if err := db.Where("run_id = ?", run.ID).Order("node_name ASC").Find(&nodes).Error; err != nil {
		t.Fatalf("回读节点失败: %v", err)
	}
	byName := map[string]string{}
	for _, n := range nodes {
		byName[n.NodeName] = n.Status
	}
	if byName["a"] != model.NodeStatusSuccess {
		t.Errorf("a = %q, want success（败者不得触碰任何节点）", byName["a"])
	}
	for _, name := range []string{"b", "c"} {
		want := model.NodeStatusFailed
		if name == "c" {
			want = model.NodeStatusRunning
		}
		if byName[name] != want {
			t.Errorf("%s = %q, want %q（败者事务必须整体回滚，节点重置不得提交）", name, byName[name], want)
		}
	}
}

// waitForPipelineRunsLockWaiter 轮询 pg_stat_activity，直到出现阻塞在
// UPDATE "pipeline_runs" 上的锁等待会话（败者事务已越过预检与节点重置、
// 卡在主行 UPDATE）——确定性交错点，10s 内未出现即失败
func waitForPipelineRunsLockWaiter(t *testing.T, db *gorm.DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query ILIKE '%UPDATE "pipeline_runs"%'`).Scan(&n).Error; err == nil && n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("10s 内未观察到败者事务阻塞在 pipeline_runs 主行 UPDATE 上，交错点未达成")
}

// leaseFixture 租约用例共用底座：真实 DB + DAG run（可选节点行）
type leaseFixture struct {
	db    *gorm.DB
	repo  *PipelineRepository
	runID uuid.UUID
}

func newLeaseFixture(t *testing.T, runStatus string, nodeStatuses ...string) *leaseFixture {
	t.Helper()
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	repo := NewPipelineRepository(db)
	ctx := context.Background()

	app := &model.Application{Name: "ut-lease-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/lease.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-lease"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	run := &model.PipelineRun{
		PipelineID: pl.ID,
		Status:     runStatus,
		Provider:   model.PipelineProviderDAG,
		Parameters: model.ParamMap{},
	}
	if err := repo.CreateRun(ctx, run); err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	nodeIDs := make([]uuid.UUID, 0, len(nodeStatuses))
	for i, status := range nodeStatuses {
		name := fmt.Sprintf("n%d", i)
		def := &model.PipelineNode{PipelineID: pl.ID, NodeName: name, NodeType: "shell"}
		if err := db.Create(def).Error; err != nil {
			t.Fatalf("创建节点定义 %s 失败: %v", name, err)
		}
		n := &model.PipelineRunNode{
			RunID:          run.ID,
			NodeID:         def.ID,
			NodeName:       name,
			NodeType:       "shell",
			ConfigSnapshot: model.JSONMap{},
			Status:         status,
		}
		if err := db.Create(n).Error; err != nil {
			t.Fatalf("创建节点 %s 失败: %v", name, err)
		}
		nodeIDs = append(nodeIDs, uuid.MustParse(n.ID))
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineNode{})
		db.Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Where("id = ?", app.ID).Delete(&model.Application{})
	})
	return &leaseFixture{db: db, repo: repo, runID: uuid.MustParse(run.ID)}
}

// expireLease 用数据库时钟把租约拨到已过期（不依赖应用时钟判断）
func (f *leaseFixture) expireLease(t *testing.T) {
	t.Helper()
	if err := f.db.Exec(`UPDATE pipeline_runs SET lease_expires_at = now() - interval '1 second' WHERE id = ?`, f.runID.String()).Error; err != nil {
		t.Fatalf("拨过期租约失败: %v", err)
	}
}

// T5 验收用例 3：两实例认领同一 run，仅一方成功（调度权唯一）。
// owner-a 先认领成功；owner-b 在租约未过期时认领冲突（ErrLeaseHeld）；
// 过期后 owner-b 认领成功且代次 +1
func TestRunLease_TwoOwnersOneWinner(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusPending)

	leaseA, err := f.repo.ClaimRun(context.Background(), f.runID, "owner-a", 30*time.Second)
	if err != nil {
		t.Fatalf("owner-a 认领失败: %v", err)
	}
	if leaseA.Generation != 1 {
		t.Errorf("owner-a generation = %d, want 1", leaseA.Generation)
	}
	if _, err := f.repo.ClaimRun(context.Background(), f.runID, "owner-b", 30*time.Second); !errors.Is(err, pipeline.ErrLeaseHeld) {
		t.Fatalf("owner-b 认领 error = %v, want ErrLeaseHeld（仅一方可调度）", err)
	}
	f.expireLease(t)
	leaseB, err := f.repo.ClaimRun(context.Background(), f.runID, "owner-b", 30*time.Second)
	if err != nil {
		t.Fatalf("过期后 owner-b 接管失败: %v", err)
	}
	if leaseB.Generation != leaseA.Generation+1 {
		t.Errorf("接管 generation = %d, want %d（代次单调递增）", leaseB.Generation, leaseA.Generation+1)
	}
	if _, err := f.repo.ClaimRun(context.Background(), f.runID, "owner-a", 30*time.Second); !errors.Is(err, pipeline.ErrLeaseHeld) {
		t.Fatalf("owner-a 重认领 error = %v, want ErrLeaseHeld", err)
	}
	_ = leaseB
}

// T5 验收用例 4：A 停顿（租约过期）→ B 接管 → A 恢复后一切落库被拒（fencing），
// B 的写入成功、终态收敛且释放租约、清取消标志
func TestRunLease_StaleOwnerCannotPersist(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusRunning, model.NodeStatusRunning)

	ctx := context.Background()
	leaseA, err := f.repo.ClaimRun(ctx, f.runID, "owner-a", 30*time.Second)
	if err != nil {
		t.Fatalf("owner-a 认领失败: %v", err)
	}
	f.expireLease(t)
	leaseB, err := f.repo.ClaimRun(ctx, f.runID, "owner-b", 30*time.Second)
	if err != nil {
		t.Fatalf("owner-b 接管失败: %v", err)
	}

	var nodeIDStr string
	if err := f.db.Raw(`SELECT id FROM pipeline_run_nodes WHERE run_id = ? LIMIT 1`, f.runID.String()).Scan(&nodeIDStr).Error; err != nil || nodeIDStr == "" {
		t.Fatalf("读取节点行失败: %v (%s)", err, nodeIDStr)
	}
	nodeID := uuid.MustParse(nodeIDStr)
	now := time.Now()
	finishedAt := now
	// 失租旧主 A 的全部落库通道必须被拒
	if err := f.repo.UpdateNodeStatus(ctx, nodeID, model.NodeStatusSuccess, &now, &finishedAt, "", leaseA); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Errorf("A UpdateNodeStatus error = %v, want ErrLeaseLost", err)
	}
	if err := f.repo.AppendNodeLog(ctx, nodeID, "stale line\n", leaseA); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Errorf("A AppendNodeLog error = %v, want ErrLeaseLost", err)
	}
	if err := f.repo.SaveNodeOutputs(ctx, nodeID, model.JSONMap{"K": "stale"}, leaseA); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Errorf("A SaveNodeOutputs error = %v, want ErrLeaseLost", err)
	}
	if err := f.repo.MarkRunStarted(ctx, f.runID, now, leaseA); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Errorf("A MarkRunStarted error = %v, want ErrLeaseLost", err)
	}
	if _, err := f.repo.FinishRun(ctx, f.runID, model.PipelineRunStatusAborted, leaseA); !errors.Is(err, pipeline.ErrLeaseLost) {
		t.Errorf("A FinishRun error = %v, want ErrLeaseLost（旧主不得落终态）", err)
	}

	// 接管方 B 一切照常
	finishedAt = time.Now()
	if err := f.repo.UpdateNodeStatus(ctx, nodeID, model.NodeStatusSuccess, &now, &finishedAt, "", leaseB); err != nil {
		t.Errorf("B UpdateNodeStatus error = %v, want nil", err)
	}
	if ok, err := f.repo.RequestRunCancel(ctx, f.runID.String()); !ok || err != nil {
		t.Fatalf("B 侧落取消标志失败: %v", err)
	}
	renewed, cancelReq, err := f.repo.RenewRunLease(ctx, f.runID, leaseB, 30*time.Second)
	if err != nil || !renewed {
		t.Fatalf("B RenewRunLease = (%v, %v), want (true, nil)", renewed, err)
	}
	if !cancelReq {
		t.Error("B 续租应观察到 cancel_requested=true")
	}
	if committed, err := f.repo.FinishRun(ctx, f.runID, model.PipelineRunStatusSuccess, leaseB); err != nil || committed != model.PipelineRunStatusAborted {
		t.Fatalf("B FinishRun = (%q, %v), want aborted", committed, err)
	}

	var fresh model.PipelineRun
	if err := f.db.Where("id = ?", f.runID.String()).First(&fresh).Error; err != nil {
		t.Fatalf("回读运行失败: %v", err)
	}
	if fresh.Status != model.PipelineRunStatusAborted {
		t.Errorf("status = %q, want aborted", fresh.Status)
	}
	if fresh.CancelRequested {
		t.Error("FinishRun 应消费取消请求（cancel_requested 清 false）")
	}
	if fresh.LeaseOwner != "" || fresh.LeaseExpiresAt != nil {
		t.Errorf("FinishRun 应释放租约，实际 owner=%q expires=%v", fresh.LeaseOwner, fresh.LeaseExpiresAt)
	}
	if fresh.LeaseGeneration != leaseB.Generation {
		t.Errorf("generation 应保留供审计 = %d, want %d", fresh.LeaseGeneration, leaseB.Generation)
	}
}

// 续租协议：owner/generation 匹配才续租；失配（旧代次/旧 owner）renewed=false
func TestRunLease_RenewRequiresExactOwnerGeneration(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusRunning)
	ctx := context.Background()

	lease, err := f.repo.ClaimRun(ctx, f.runID, "owner-a", 30*time.Second)
	if err != nil {
		t.Fatalf("认领失败: %v", err)
	}
	renewed, _, err := f.repo.RenewRunLease(ctx, f.runID, lease, 30*time.Second)
	if err != nil || !renewed {
		t.Fatalf("持有者续租 = (%v, %v), want (true, nil)", renewed, err)
	}
	stale := pipeline.RunLease{Owner: lease.Owner, Generation: lease.Generation - 1}
	if renewed, _, err := f.repo.RenewRunLease(ctx, f.runID, stale, 30*time.Second); renewed || err != nil {
		t.Errorf("旧代次续租 = (%v, %v), want (false, nil)", renewed, err)
	}
	if renewed, _, err := f.repo.RenewRunLease(ctx, f.runID, pipeline.RunLease{Owner: "owner-z", Generation: lease.Generation}, 30*time.Second); renewed || err != nil {
		t.Errorf("他人续租 = (%v, %v), want (false, nil)", renewed, err)
	}
}

// 认领排除带取消请求的运行：取消是权威信号，接管/重放不得复活被取消的运行
func TestRunLease_ClaimExcludesCancelRequested(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusRunning)
	ctx := context.Background()

	if _, err := f.repo.ClaimRun(ctx, f.runID, "owner-a", 30*time.Second); err != nil {
		t.Fatalf("认领失败: %v", err)
	}
	f.expireLease(t)
	if ok, err := f.repo.RequestRunCancel(ctx, f.runID.String()); !ok || err != nil {
		t.Fatalf("落取消请求 = (%v, %v), want (true, nil)", ok, err)
	}
	if _, err := f.repo.ClaimRun(ctx, f.runID, "owner-b", 30*time.Second); !errors.Is(err, pipeline.ErrRunNotRunnable) {
		t.Errorf("带取消请求的运行认领 error = %v, want ErrRunNotRunnable", err)
	}
	// 幂等：重复请求不报错，语义仍是「取消请求在位」
	if ok, err := f.repo.RequestRunCancel(ctx, f.runID.String()); !ok || err != nil {
		t.Errorf("重复落取消请求应幂等无害 = (%v, %v), want (true, nil)", ok, err)
	}
}

// 接管扫描输入：仅列出 provider=dag、active 且租约过期（或超过宽限期仍未认领）的运行
func TestListStaleActiveDAGRuns(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusRunning)
	ctx := context.Background()

	// 刚创建的未认领运行处于宽限期内：不得被抢先接管
	runs, err := f.repo.ListStaleActiveDAGRuns(ctx)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	for _, r := range runs {
		if r.ID == f.runID.String() {
			t.Fatal("刚创建处于宽限期内的未认领运行不应出现在过期列表")
		}
	}

	// 新鲜租约：不列
	if _, err := f.repo.ClaimRun(ctx, f.runID, "owner-a", 30*time.Second); err != nil {
		t.Fatalf("认领失败: %v", err)
	}
	runs, err = f.repo.ListStaleActiveDAGRuns(ctx)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	for _, r := range runs {
		if r.ID == f.runID.String() {
			t.Fatal("新鲜租约的运行不应出现在过期列表")
		}
	}
	f.expireLease(t)
	runs, err = f.repo.ListStaleActiveDAGRuns(ctx)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	found := false
	for _, r := range runs {
		if r.ID == f.runID.String() {
			found = true
		}
	}
	if !found {
		t.Fatal("过期租约的运行应出现在接管扫描列表")
	}
}

// 重试代次：PrepareRunRetry 重置非 success 节点时 attempt+1（部署幂等键随代次
// 变化——重试生成新部署，不复用上一代失败记录）；success 节点保留原代次
func TestPrepareRunRetryBumpsAttempt(t *testing.T) {
	f := newLeaseFixture(t, model.PipelineRunStatusFailed,
		model.NodeStatusSuccess, model.NodeStatusFailed)

	ok, err := f.repo.PrepareRunRetry(context.Background(), f.runID)
	if err != nil || !ok {
		t.Fatalf("PrepareRunRetry = (%v, %v), want (true, nil)", ok, err)
	}
	var nodes []model.PipelineRunNode
	if err := f.db.Where("run_id = ?", f.runID.String()).Order("node_name ASC").Find(&nodes).Error; err != nil {
		t.Fatalf("回读节点失败: %v", err)
	}
	byName := map[string]int{}
	for _, n := range nodes {
		byName[n.NodeName] = n.Attempt
	}
	if byName["n0"] != 0 {
		t.Errorf("success 节点 attempt = %d, want 0（断点续跑不升代次）", byName["n0"])
	}
	if byName["n1"] != 1 {
		t.Errorf("重置节点 attempt = %d, want 1（幂等键随代次变化）", byName["n1"])
	}
}
