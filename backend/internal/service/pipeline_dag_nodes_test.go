package service

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// seedNodesFixture 迁移节点表并复用应用+流水线夹具
func seedNodesFixture(t *testing.T) (*repository.PipelineRepository, *PipelineService, *model.Pipeline) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineNode{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移节点表失败: %v", err)
	}
	repo := repository.NewPipelineRepository(db)
	_, pipeline := seedPipelineFixture(t, db, nil)
	return repo, NewPipelineService(nil, repo, nil), pipeline
}

func nodeInput(name string, nodeType string, deps []string, x float64) SaveNodesInput {
	timeout := 600
	return SaveNodesInput{
		NodeName:       name,
		NodeType:       nodeType,
		Config:         model.JSONMap{"script": "echo " + name},
		DependsOn:      deps,
		TimeoutSeconds: &timeout,
		PositionX:      &x,
		PositionY:      &x,
	}
}

// 合法 DAG 保存成功：返回定义带落库 ID，坐标取整落库，依赖保序
func TestSavePipelineNodesValid(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	saved, err := svc.SavePipelineNodes(context.Background(), pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 120.7),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 240.2),
	})
	if err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	if len(saved) != 2 {
		t.Fatalf("期望 2 个节点，实际 %d", len(saved))
	}
	byName := map[string]*model.PipelineNode{}
	for _, n := range saved {
		byName[n.NodeName] = n
	}
	if byName["build"].ID == "" || byName["deploy"].ID == "" {
		t.Fatal("保存后的节点应带落库 ID")
	}
	if byName["build"].PositionX == nil || *byName["build"].PositionX != 120 {
		t.Fatalf("坐标应取整落库，实际 %v", *byName["build"].PositionX)
	}
	if len(byName["deploy"].DependsOn) != 1 || byName["deploy"].DependsOn[0] != "build" {
		t.Fatalf("依赖应保序保存，实际 %v", byName["deploy"].DependsOn)
	}
}

// 成环 / 幽灵依赖 / 重名 / 非法类型 / 非法节点名：整体拒绝，不落库
func TestSavePipelineNodesValidation(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	cases := []struct {
		name  string
		nodes []SaveNodesInput
	}{
		{"成环", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, []string{"b"}, 0),
			nodeInput("b", model.NodeTypeShell, []string{"a"}, 0),
		}},
		{"幽灵依赖", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, []string{"ghost"}, 0),
		}},
		{"重名", []SaveNodesInput{
			nodeInput("a", model.NodeTypeShell, nil, 0),
			nodeInput("a", model.NodeTypeShell, nil, 0),
		}},
		{"非法类型", []SaveNodesInput{
			nodeInput("a", "kubectl", nil, 0),
		}},
		{"非法节点名", []SaveNodesInput{
			nodeInput("a b!", model.NodeTypeShell, nil, 0),
		}},
		{"空编排", nil},
	}
	for _, tc := range cases {
		if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, tc.nodes); err == nil {
			t.Fatalf("%s: 应拒绝保存", tc.name)
		} else if errx.Code(err) != 40001 {
			t.Fatalf("%s: 应为参数错误，实际 %v", tc.name, err)
		}
	}
	if nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID); err != nil || len(nodes) != 0 {
		t.Fatalf("校验失败不应落库，实际 %d 个节点 (err=%v)", len(nodes), err)
	}
}

// 全量保存的替换语义：同名节点沿用旧 ID；无引用的删除节点物理消失
func TestSavePipelineNodesReplaceSemantics(t *testing.T) {
	_, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	first, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 0),
		nodeInput("old-deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 0),
	})
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	oldID := map[string]string{}
	for _, n := range first {
		oldID[n.NodeName] = n.ID
	}

	second, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 50), // 同名：ID 不变
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 0), // 新增
		// old-deploy 消失：无运行节点引用 → 物理删除
	})
	if err != nil {
		t.Fatalf("二次保存失败: %v", err)
	}
	byName := map[string]*model.PipelineNode{}
	for _, n := range second {
		byName[n.NodeName] = n
	}
	if byName["build"].ID != oldID["build"] {
		t.Fatalf("同名节点应沿用旧 ID：%s → %s", oldID["build"], byName["build"].ID)
	}
	if _, exists := byName["old-deploy"]; exists {
		t.Fatal("无引用的删除节点应物理消失")
	}
	nodes, err := svc.ListPipelineNodes(ctx, pipeline.ID)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("替换后应只剩 2 个节点，实际 %d (err=%v)", len(nodes), err)
	}
}

// 运行节点视图：状态 + 定义侧 depends_on/坐标一次返回；NodeID 对不上时回退同名匹配
func TestGetRunNodeViews(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 10),
		nodeInput("deploy", model.NodeTypeArgoCDDeploy, []string{"build"}, 20),
	}); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingRun(t, repo, pipeline.ID)
	defs, err := repo.FindNodesByPipeline(ctx, pipeline.ID)
	if err != nil {
		t.Fatalf("加载节点定义失败: %v", err)
	}
	// 模拟引擎初始化 run_nodes 快照
	created := make([]*model.PipelineRunNode, 0, len(defs))
	for _, def := range defs {
		created = append(created, &model.PipelineRunNode{
			RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType,
			ConfigSnapshot: def.Config, Status: model.NodeStatusSuccess,
		})
	}
	if err := db.Create(&created).Error; err != nil {
		t.Fatalf("初始化运行节点失败: %v", err)
	}

	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("节点视图查询失败: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("期望 2 个节点视图，实际 %d", len(views))
	}
	byName := map[string]RunNodeView{}
	for _, v := range views {
		byName[v.NodeName] = v
	}
	if byName["build"].Status != model.NodeStatusSuccess {
		t.Fatalf("视图应携带运行状态，实际 %s", byName["build"].Status)
	}
	if len(byName["deploy"].DependsOn) != 1 || byName["deploy"].DependsOn[0] != "build" {
		t.Fatalf("视图应携带定义侧依赖，实际 %v", byName["deploy"].DependsOn)
	}
	if byName["deploy"].PositionX == nil || *byName["deploy"].PositionX != 20 {
		t.Fatalf("视图应携带画布坐标，实际 %v", byName["deploy"].PositionX)
	}
}

// 非 DAG 运行（run_nodes 为空）返回空数组而非 404；不存在的运行返回 404
func TestGetRunNodeViewsEmptyAndMissing(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	ctx := context.Background()
	run := newPendingRun(t, repo, pipeline.ID)
	views, err := svc.GetRunNodeViews(ctx, run.ID)
	if err != nil {
		t.Fatalf("run_nodes 为空应返回空数组，实际 err=%v", err)
	}
	if len(views) != 0 {
		t.Fatalf("期望空数组，实际 %d", len(views))
	}
	if _, err := svc.GetRunNodeViews(ctx, "00000000-0000-0000-0000-000000000000"); errx.Code(err) != 40401 {
		t.Fatalf("不存在的运行应 404，实际 %v", err)
	}
}
