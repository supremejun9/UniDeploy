package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// T5 验收用例 6：周期接管扫描（leader ticker 驱动 TakeOverStaleDAGRuns）。
// owner 副本死亡、leader 存活时：
//   - 租约过期的在途 run → 引擎重放接管（taken）
//   - 已带持久化取消请求的 stale run → 直接落 aborted（取消是权威信号，不复活）
//   - 新鲜租约的 run → 不动（owner 还活着）
func TestRunRecovery_PeriodicTakeover(t *testing.T) {
	repo, svc, _ := seedDAGRunFixture(t, model.PipelineRunStatusRunning)
	db := testServiceDB(t)

	// 共享测试库：先清掉其他用例遗留的 active DAG run（未认领即视为 stale，
	// 不清扫会让 taken 计数不可确定）
	if err := db.Exec(`DELETE FROM pipeline_run_nodes WHERE run_id IN (SELECT id FROM pipeline_runs WHERE provider = ? AND status IN (?, ?))`, model.PipelineProviderDAG, model.PipelineRunStatusPending, model.PipelineRunStatusRunning).Error; err != nil {
		t.Fatalf("清扫遗留节点失败: %v", err)
	}
	if err := db.Unscoped().Where("provider = ? AND status IN ?", model.PipelineProviderDAG, []string{
		model.PipelineRunStatusPending, model.PipelineRunStatusRunning,
	}).Delete(&model.PipelineRun{}).Error; err != nil {
		t.Fatalf("清扫遗留运行失败: %v", err)
	}

	seed := func(status string) *model.PipelineRun {
		t.Helper()
		_, pl := seedPipelineFixture(t, db, nil)
		run := &model.PipelineRun{
			PipelineID: pl.ID,
			Status:     status,
			Provider:   model.PipelineProviderDAG,
			Parameters: model.ParamMap{},
		}
		if err := repo.CreateRun(context.Background(), run); err != nil {
			t.Fatalf("创建运行失败: %v", err)
		}
		return run
	}
	stale := seed(model.PipelineRunStatusRunning)
	cancelled := seed(model.PipelineRunStatusRunning)
	fresh := seed(model.PipelineRunStatusRunning)

	// stale / cancelled：租约拨过期（owner 视同已死）；cancelled 另落取消请求
	if err := db.Exec(`UPDATE pipeline_runs SET lease_owner = 'dead-replica', lease_expires_at = now() - interval '1 second' WHERE id IN (?, ?)`, stale.ID, cancelled.ID).Error; err != nil {
		t.Fatalf("拨过期租约失败: %v", err)
	}
	if err := db.Exec(`UPDATE pipeline_runs SET cancel_requested = TRUE WHERE id = ?`, cancelled.ID).Error; err != nil {
		t.Fatalf("落取消请求失败: %v", err)
	}
	// fresh：新鲜租约（owner 存活）
	if err := db.Exec(`UPDATE pipeline_runs SET lease_owner = 'live-replica', lease_expires_at = now() + interval '30 seconds' WHERE id = ?`, fresh.ID).Error; err != nil {
		t.Fatalf("落新鲜租约失败: %v", err)
	}

	engine := &fakeDAGEngine{runCalled: make(chan struct{}, 2)}
	svc.SetDAGEngine(engine)

	taken, aborted, err := svc.TakeOverStaleDAGRuns(context.Background(), context.Background())
	if err != nil {
		t.Fatalf("TakeOverStaleDAGRuns error = %v", err)
	}
	if taken != 1 || aborted != 1 {
		t.Fatalf("taken/aborted = %d/%d, want 1/1", taken, aborted)
	}

	// 接管走异步重放 goroutine：等 Run 真正被调用再断言
	select {
	case <-engine.runCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("过期租约的运行未被引擎重放接管")
	}
	if len(engine.runned) != 1 || engine.runned[0].String() != stale.ID {
		t.Errorf("引擎应仅重放 stale 运行, got %v（want [%s]）", engine.runned, stale.ID)
	}

	var freshRow model.PipelineRun
	if err := db.Where("id = ?", fresh.ID).First(&freshRow).Error; err != nil {
		t.Fatalf("回读 fresh 运行失败: %v", err)
	}
	if freshRow.Status != model.PipelineRunStatusRunning {
		t.Errorf("fresh status = %q, want running（owner 存活不得接管）", freshRow.Status)
	}
	var cancelledRow model.PipelineRun
	if err := db.Where("id = ?", cancelled.ID).First(&cancelledRow).Error; err != nil {
		t.Fatalf("回读 cancelled 运行失败: %v", err)
	}
	if cancelledRow.Status != model.PipelineRunStatusAborted {
		t.Errorf("cancelled status = %q, want aborted（取消权威，接管不复活）", cancelledRow.Status)
	}
}
