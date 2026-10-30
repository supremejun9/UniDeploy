package service

import (
	"context"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func dagLogPtr(s string) *string { return &s }

// DAG 运行中日志全量返回：聚合文本随节点日志原位追加而非前缀稳定，
// 前序节点段变长后按旧游标续读仍能看到完整内容（不丢行、无乱码切片）
func TestGetRunLogsDAGRunningReturnsFullSnapshot(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()
	run := newPendingRun(t, repo, pipeline.ID)
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", run.ID).
		Updates(map[string]any{"provider": model.PipelineProviderDAG, "status": model.PipelineRunStatusRunning}).Error; err != nil {
		t.Fatalf("置为 DAG 运行中失败: %v", err)
	}
	defs, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("clone", model.NodeTypeGitClone, nil, 10),
		nodeInput("build", model.NodeTypeBuildKit, []string{"clone"}, 20),
	}, "")
	if err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	defByName := map[string]*model.PipelineNode{}
	for _, def := range defs.Nodes {
		defByName[def.NodeName] = def
	}
	clone := &model.PipelineRunNode{
		RunID: run.ID, NodeID: defByName["clone"].ID, NodeName: "clone", NodeType: model.NodeTypeGitClone,
		Status: model.NodeStatusSuccess, LogSnapshot: dagLogPtr("line-a1\nline-a2\n"),
	}
	build := &model.PipelineRunNode{
		RunID: run.ID, NodeID: defByName["build"].ID, NodeName: "build", NodeType: model.NodeTypeBuildKit,
		Status: model.NodeStatusRunning, LogSnapshot: dagLogPtr("line-b1\n"),
	}
	if err := db.Create([]*model.PipelineRunNode{clone, build}).Error; err != nil {
		t.Fatalf("初始化运行节点失败: %v", err)
	}

	first, err := svc.GetRunLogs(ctx, run.ID, 0)
	if err != nil {
		t.Fatalf("首次拉取日志失败: %v", err)
	}
	firstJoined := strings.Join(first.Lines, "\n")
	// 全量语义：两节点段头与全部日志行都在返回中（顺序按 created_at/node_name 排序，不敏感）
	for _, want := range []string{"===== 节点 clone（git_clone）=====", "line-a1", "line-a2", "===== 节点 build（buildkit）=====", "line-b1"} {
		if !strings.Contains(firstJoined, want) {
			t.Fatalf("首次应返回全量日志，缺 %q，实际 %v", want, first.Lines)
		}
	}

	// 模拟运行中原位刷盘：前序节点段变长，聚合文本前缀不再稳定
	clone.LogSnapshot = dagLogPtr("line-a1\nline-a2\nline-a3\n")
	if err := db.Save(clone).Error; err != nil {
		t.Fatalf("更新节点日志失败: %v", err)
	}

	second, err := svc.GetRunLogs(ctx, run.ID, first.Next)
	if err != nil {
		t.Fatalf("旧游标续读失败: %v", err)
	}
	joined := strings.Join(second.Lines, "\n")
	for _, want := range []string{"line-a1", "line-a2", "line-a3", "line-b1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("旧游标续读应含完整内容 %s，实际 %v", want, second.Lines)
		}
	}
	if strings.Contains(joined, "\ufffd") {
		t.Fatalf("不应出现乱码切片: %v", second.Lines)
	}
}

// DAG 终态落快照后走增量分支：since 为快照长度时返回空增量
func TestGetRunLogsDAGFinishedSnapshotIncrement(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()
	run := newPendingRun(t, repo, pipeline.ID)
	snapshot := "===== 节点 clone（git_clone）=====\nline-a1\n"
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", run.ID).
		Updates(map[string]any{
			"provider": model.PipelineProviderDAG, "status": model.PipelineRunStatusSuccess,
			"log_snapshot": snapshot,
		}).Error; err != nil {
		t.Fatalf("收敛终态失败: %v", err)
	}
	result, err := svc.GetRunLogs(ctx, run.ID, len(snapshot))
	if err != nil {
		t.Fatalf("终态增量读取失败: %v", err)
	}
	if len(result.Lines) != 0 || !result.Finished {
		t.Fatalf("快照已读完应返回空增量，实际 %v finished=%v", result.Lines, result.Finished)
	}
}
