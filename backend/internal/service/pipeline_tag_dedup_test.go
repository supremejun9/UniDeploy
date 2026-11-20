package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// FindLastBuildImageRef 同名 tag 防不滚动的去重依据：
// 取该流水线最近一次成功 buildkit 节点的 IMAGE_REF（排除当前 run，忽略失败节点）
func TestFindLastBuildImageRef(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移表失败: %v", err)
	}
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)

	mkRun := func(t *testing.T, status string) *model.PipelineRun {
		run := &model.PipelineRun{PipelineID: pipeline.ID, Provider: model.PipelineProviderDAG, Status: status}
		if err := db.Create(run).Error; err != nil {
			t.Fatalf("创建运行失败: %v", err)
		}
		return run
	}
	mkNode := func(t *testing.T, runID string, status string, ref string, finished *time.Time) {
		def := &model.PipelineNode{PipelineID: pipeline.ID, NodeName: "buildkit-" + model.NewUUID()[:8], NodeType: model.NodeTypeBuildKit}
		if err := db.Create(def).Error; err != nil {
			t.Fatalf("创建节点定义失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Where("id = ?", def.ID).Delete(&model.PipelineNode{}) })
		node := &model.PipelineRunNode{
			RunID: runID, NodeID: def.ID, NodeName: def.NodeName,
			NodeType: model.NodeTypeBuildKit, Status: status, FinishedAt: finished,
		}
		if ref != "" {
			node.Outputs = model.JSONMap{"IMAGE_REF": ref}
		}
		if err := db.Create(node).Error; err != nil {
			t.Fatalf("创建运行节点失败: %v", err)
		}
		t.Cleanup(func() { db.Unscoped().Where("run_id = ?", runID).Delete(&model.PipelineRunNode{}) })
	}
	old := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-time.Hour)

	runOld := mkRun(t, model.PipelineRunStatusSuccess)
	mkNode(t, runOld.ID, model.NodeStatusSuccess, "h/d/app:tag-old", &old)
	runNew := mkRun(t, model.PipelineRunStatusSuccess)
	mkNode(t, runNew.ID, model.NodeStatusSuccess, "h/d/app:tag-new", &newer)
	mkNode(t, runNew.ID, model.NodeStatusFailed, "h/d/app:tag-failed", &newer)
	runOther := mkRun(t, model.PipelineRunStatusSuccess)
	defer db.Unscoped().Where("id = ?", runOther.ID).Delete(&model.PipelineRun{})
	defer db.Unscoped().Where("id IN ?", []string{runOld.ID, runNew.ID}).Delete(&model.PipelineRun{})

	t.Run("取最近成功产物且忽略失败节点", func(t *testing.T) {
		ref, err := repo.FindLastBuildImageRef(context.Background(), pipeline.ID, runNew.ID)
		if err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if ref != "h/d/app:tag-old" {
			t.Fatalf("排除当前 run 后应取旧 run 的成功产物: %q", ref)
		}
	})
	t.Run("不排除当前 run 取最新成功产物", func(t *testing.T) {
		ref, err := repo.FindLastBuildImageRef(context.Background(), pipeline.ID, "")
		if err != nil {
			t.Fatalf("查询失败: %v", err)
		}
		if ref != "h/d/app:tag-new" {
			t.Fatalf("应取最新成功产物: %q", ref)
		}
	})
}
