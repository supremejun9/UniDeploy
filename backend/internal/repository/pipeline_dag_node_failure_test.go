package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/pipeline"
)

// 节点级失败诊断回写：FinishRun 从首个失败节点日志提取 [失败] 摘要生成 FailureDetail 时，
// 须同步落失败节点的 failure_detail 列（前端节点详情/日志 Dock 的结构化摘要数据源）
func TestFinishRunWritesNodeFailureDetail(t *testing.T) {
	db := repoTestDB(t)
	repo := NewPipelineRepository(db)
	ctx := context.Background()

	app := &model.Application{Name: "ut-nodediag-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/nodediag.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-nodediag"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusRunning, Parameters: model.ParamMap{}}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("创建运行失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", run.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	def := &model.PipelineNode{PipelineID: pl.ID, NodeName: "shell-1", NodeType: "shell"}
	if err := db.Create(def).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}
	logText := "脚本 Job 已创建: sh-x\n/bin/sh: syntax error: unterminated quoted string\n[失败] 脚本 Job 失败（sh-x），详情见节点日志\n"
	node := &model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: "shell-1", NodeType: "shell",
		ConfigSnapshot: model.JSONMap{}, Status: model.NodeStatusFailed, LogSnapshot: &logText}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("创建失败节点失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", node.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("id = ?", def.ID).Delete(&model.PipelineNode{})
	})

	lease := pipeline.RunLease{Owner: "ut-owner", Generation: 1}
	if _, err := repo.ClaimRun(ctx, uuid.MustParse(run.ID), lease.Owner, time.Minute); err != nil {
		t.Fatalf("认领租约失败: %v", err)
	}
	if _, err := repo.FinishRun(ctx, uuid.MustParse(run.ID), model.PipelineRunStatusFailed, lease); err != nil {
		t.Fatalf("FinishRun 失败: %v", err)
	}

	var got model.PipelineRunNode
	if err := db.Where("id = ?", node.ID).First(&got).Error; err != nil {
		t.Fatalf("回读失败节点失败: %v", err)
	}
	if got.FailureDetail == nil {
		t.Fatalf("失败节点应回写 failure_detail")
	}
	if got.FailureDetail.Summary != "脚本 Job 失败（sh-x），详情见节点日志" {
		t.Errorf("节点诊断摘要应取日志末条 [失败] 行，实际 %q", got.FailureDetail.Summary)
	}
	if got.FailureDetail.Stage != "执行节点 shell-1" {
		t.Errorf("节点诊断 stage 应标识失败节点，实际 %q", got.FailureDetail.Stage)
	}
	var runGot model.PipelineRun
	if err := db.Where("id = ?", run.ID).First(&runGot).Error; err != nil {
		t.Fatalf("回读运行失败: %v", err)
	}
	if runGot.FailureDetail == nil || runGot.FailureDetail.Summary != got.FailureDetail.Summary {
		t.Errorf("运行级诊断应与节点级一致")
	}
}
