package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// A5 DAG 不可变运行快照：首次 LoadRunGraph 之后，节点定义被编辑 / 归档 / 删除、
// 图级变量被修改，都不应影响已触发运行的图拓扑、超时、配置与变量基底。

// 首次加载后修改定义 config/type/depends_on/timeout、归档并新增节点，再 LoadRunGraph：
// 返回的 defs 与 run_nodes 快照必须与首次完全一致（重放图不可漂移）
func TestLoadRunGraphSnapshotImmutableAfterDefEdit(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()

	buildTimeout, deployTimeout := 600, 300
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "build", NodeType: model.NodeTypeBuildKit, Config: model.JSONMap{"script": "echo build"}, DependsOn: nil, TimeoutSeconds: &buildTimeout},
		{NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy, Config: model.JSONMap{"script": "echo deploy"}, DependsOn: []string{"build"}, TimeoutSeconds: &deployTimeout},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}

	_, defs1, nodes1, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}
	if len(defs1) != 2 || len(nodes1) != 2 {
		t.Fatalf("首次加载应有 2 节点，实际 defs=%d nodes=%d", len(defs1), len(nodes1))
	}
	byName1 := map[string]*model.PipelineNode{}
	for _, d := range defs1 {
		byName1[d.NodeName] = d
	}
	// 快照列应已随首次初始化落库：空依赖是真实「根节点」快照（非 NULL），不可与历史行混淆
	snapByNode := map[string]*model.PipelineRunNode{}
	for _, rn := range nodes1 {
		snapByNode[rn.NodeName] = rn
		if rn.DependsOnSnapshot == nil {
			t.Fatalf("节点 %s 首次初始化应写入依赖快照，实际 nil（历史行语义）", rn.NodeName)
		}
	}
	if got := *snapByNode["build"].DependsOnSnapshot; len(got) != 0 {
		t.Fatalf("build 根节点依赖快照应为空数组，实际 %v", got)
	}
	if got := *snapByNode["deploy"].DependsOnSnapshot; len(got) != 1 || got[0] != "build" {
		t.Fatalf("deploy 依赖快照应为 [build]，实际 %v", got)
	}
	if snapByNode["build"].TimeoutSecondsSnapshot == nil || *snapByNode["build"].TimeoutSecondsSnapshot != 600 {
		t.Fatalf("build 超时快照应为 600，实际 %v", snapByNode["build"].TimeoutSecondsSnapshot)
	}

	// 定义漂移：build 改类型/配置，deploy 断开依赖并改超时，deploy 归档，新增 extra 节点
	if err := db.Model(&model.PipelineNode{}).Where("pipeline_id = ? AND node_name = ?", pipeline.ID, "build").
		Updates(map[string]any{"node_type": model.NodeTypeShell, "config": model.JSONMap{"script": "hacked"}}).Error; err != nil {
		t.Fatalf("篡改 build 定义失败: %v", err)
	}
	if err := db.Model(&model.PipelineNode{}).Where("pipeline_id = ? AND node_name = ?", pipeline.ID, "deploy").
		Updates(map[string]any{"depends_on": model.StringSlice{}, "timeout_seconds": 99, "archived": true}).Error; err != nil {
		t.Fatalf("篡改 deploy 定义失败: %v", err)
	}
	extra := &model.PipelineNode{
		PipelineID: pipeline.ID, NodeName: "extra", NodeType: model.NodeTypeShell,
		Config: model.JSONMap{"script": "echo extra"}, DependsOn: model.StringSlice{},
	}
	if err := db.Create(extra).Error; err != nil {
		t.Fatalf("新增 extra 节点失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", extra.ID).Delete(&model.PipelineNode{})
	})

	_, defs2, nodes2, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("重放加载失败: %v", err)
	}
	if len(defs2) != 2 {
		t.Fatalf("重放应基于快照返回原 2 节点（归档/新增不可见），实际 %d: %v", len(defs2), nodeNames(defs2))
	}
	byName2 := map[string]*model.PipelineNode{}
	for _, d := range defs2 {
		byName2[d.NodeName] = d
		if n1 := byName1[d.NodeName]; n1 == nil {
			t.Fatalf("重放出现基线之外的节点 %q", d.NodeName)
		} else {
			assertDefEquals(t, n1, d)
		}
	}
	if byName2["deploy"] == nil {
		t.Fatalf("重放 defs 缺少 deploy（归档定义对已触发运行不可见才对）: %v", nodeNames(defs2))
	}
	snap2 := map[string]*model.PipelineRunNode{}
	for _, rn := range nodes2 {
		snap2[rn.NodeName] = rn
	}
	for name, n1 := range snapByNode {
		n2 := snap2[name]
		if n2 == nil {
			t.Fatalf("重放丢失运行节点 %q", name)
		}
		if n2.NodeType != n1.NodeType || n2.ConfigSnapshot["script"] != n1.ConfigSnapshot["script"] {
			t.Fatalf("节点 %s 快照被定义漂移污染: %v vs 基线 %v", name, n2.ConfigSnapshot, n1.ConfigSnapshot)
		}
	}
	// 已被篡改的定义：build 类型应为原 buildkit、config 原 script
	if byName2["build"].NodeType != model.NodeTypeBuildKit {
		t.Fatalf("重放 defs 应保留快照类型 buildkit，实际 %q", byName2["build"].NodeType)
	}
	if got := byName2["build"].Config["script"]; got != "echo build" {
		t.Fatalf("重放 defs 应保留快照配置，实际 %v", got)
	}
	// deploy 依赖/超时应为快照值（依赖 [build]、超时 300），而非篡改后的（[]、99）
	if got := byName2["deploy"].DependsOn; len(got) != 1 || got[0] != "build" {
		t.Fatalf("重放 defs 应保留快照依赖 [build]，实际 %v", got)
	}
	if byName2["deploy"].TimeoutSeconds == nil || *byName2["deploy"].TimeoutSeconds != 300 {
		t.Fatalf("重放 defs 应保留快照超时 300，实际 %v", byName2["deploy"].TimeoutSeconds)
	}
}

// 迁移前历史行（depends_on/timeout 快照列为 NULL）重放时回退定义行：
// 依赖与超时取自 pipeline_nodes 原值，含 archived 化石行
func TestLoadRunGraphLegacyNullSnapshotFallsBackToLiveDef(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()

	buildTimeout := 600
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "build", NodeType: model.NodeTypeShell, Config: model.JSONMap{"script": "echo build"}, DependsOn: nil, TimeoutSeconds: &buildTimeout},
		{NodeName: "deploy", NodeType: model.NodeTypeShell, Config: model.JSONMap{"script": "echo deploy"}, DependsOn: []string{"build"}},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}
	if _, _, _, err := repo.LoadRunGraph(ctx, runID); err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}
	// 模拟迁移前历史行：抹掉快照列
	if err := db.Exec("UPDATE pipeline_run_nodes SET depends_on = NULL, timeout_seconds = NULL WHERE run_id = ?", run.ID).Error; err != nil {
		t.Fatalf("抹除快照列失败: %v", err)
	}

	_, defs, _, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("历史行重放应回退定义而非失败: %v", err)
	}
	byName := map[string]*model.PipelineNode{}
	for _, d := range defs {
		byName[d.NodeName] = d
	}
	if got := byName["deploy"].DependsOn; len(got) != 1 || got[0] != "build" {
		t.Fatalf("历史行 deploy 依赖应回退定义值 [build]，实际 %v", got)
	}
	if byName["build"].TimeoutSeconds == nil || *byName["build"].TimeoutSeconds != 600 {
		t.Fatalf("历史行 build 超时应回退定义值 600，实际 %v", byName["build"].TimeoutSeconds)
	}
	if byName["deploy"].TimeoutSeconds != nil {
		t.Fatalf("历史行 deploy 超时应回退定义值 nil（无超时），实际 %v", *byName["deploy"].TimeoutSeconds)
	}
}

// 历史行（NULL 快照）的定义已被删除：必须明确失败，禁止默默构造空图成功
func TestLoadRunGraphLegacyNullSnapshotDeletedDefFails(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()

	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "build", NodeType: model.NodeTypeShell, Config: model.JSONMap{"script": "echo build"}, DependsOn: nil},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}
	if _, _, _, err := repo.LoadRunGraph(ctx, runID); err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}
	if err := db.Exec("UPDATE pipeline_run_nodes SET depends_on = NULL WHERE run_id = ?", run.ID).Error; err != nil {
		t.Fatalf("抹除快照列失败: %v", err)
	}
	// 模拟历史脏数据：定义行不可物理删除（node_id 外键），改以「node_id 指向
	// 异流水线定义」复现同一状态——本流水线中该节点定义已不存在
	_, pipe2 := seedPipelineFixture(t, db, nil)
	ghost := &model.PipelineNode{
		PipelineID: pipe2.ID, NodeName: "ghost", NodeType: model.NodeTypeShell,
		Config: model.JSONMap{"script": "echo ghost"}, DependsOn: model.StringSlice{},
	}
	if err := db.Create(ghost).Error; err != nil {
		t.Fatalf("创建异流水线定义失败: %v", err)
	}
	if err := db.Exec("UPDATE pipeline_run_nodes SET depends_on = NULL, node_id = ? WHERE run_id = ?", ghost.ID, run.ID).Error; err != nil {
		t.Fatalf("篡改 node_id 失败: %v", err)
	}

	_, defs, _, err := repo.LoadRunGraph(ctx, runID)
	if err == nil {
		t.Fatalf("历史快照缺失且定义已缺失应明确失败，实际成功返回 %d 节点", len(defs))
	}
	if !errors.Is(err, repository.ErrRunSnapshotIncomplete) {
		t.Fatalf("错误应可 errors.Is 判定 ErrRunSnapshotIncomplete: %v", err)
	}
	t.Logf("缺失定义的明确失败信息: %v", err)
}

// 图级变量冻结：已触发运行不再吸收 pipeline.variables 的后续修改；
// 历史 pending 运行（触发时未合并变量）在首次加载时冻结合并结果
func TestLoadRunGraphFreezesGraphVariables(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()

	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("variables", model.JSONMap{"A": "1"}).Error; err != nil {
		t.Fatalf("预置全局变量失败: %v", err)
	}
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "build", NodeType: model.NodeTypeShell, Config: model.JSONMap{"script": "echo build"}, DependsOn: nil},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}

	// 触发路径（startDAGBuild）已在 CreateRun 时合并 variables 进 run.Parameters
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}
	if err := db.Model(&model.PipelineRun{}).Where("id = ?", run.ID).
		Update("parameters", model.ParamMap{"A": "1", "BRANCH": "main"}).Error; err != nil {
		t.Fatalf("模拟触发参数失败: %v", err)
	}

	got1, _, _, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}
	if got1.Parameters["A"] != "1" || got1.Parameters["BRANCH"] != "main" {
		t.Fatalf("首次加载参数应为触发合并结果，实际 %v", got1.Parameters)
	}

	// 图级变量漂移：改值 + 新增键，重放不得吸收
	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("variables", model.JSONMap{"A": "2", "B": "3"}).Error; err != nil {
		t.Fatalf("篡改全局变量失败: %v", err)
	}
	got2, _, _, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("重放加载失败: %v", err)
	}
	if got2.Parameters["A"] != "1" {
		t.Fatalf("重放应保留冻结变量 A=1，实际 %q", got2.Parameters["A"])
	}
	if _, ok := got2.Parameters["B"]; ok {
		t.Fatalf("重放不应吸收新增图级变量 B，实际 %v", got2.Parameters)
	}
}

// 历史 pending 运行（触发时未合并 variables 的旧数据）：首次加载冻结合并结果进 run.Parameters，
// 后续图级变量修改不再生效
func TestLoadRunGraphFreezesVariablesAtFirstLoad(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	ctx := context.Background()

	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("variables", model.JSONMap{"A": "1"}).Error; err != nil {
		t.Fatalf("预置全局变量失败: %v", err)
	}
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "build", NodeType: model.NodeTypeShell, Config: model.JSONMap{"script": "echo build"}, DependsOn: nil},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	// newPendingDAGRun 的 Parameters 只有 BRANCH（模拟旧触发路径未合并图级变量）
	run := newPendingDAGRun(t, repo, pipeline.ID)
	runID, err := uuid.Parse(run.ID)
	if err != nil {
		t.Fatalf("运行 ID 非法: %v", err)
	}

	got1, _, _, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}
	if got1.Parameters["A"] != "1" {
		t.Fatalf("首次加载应合并图级变量，实际 %v", got1.Parameters)
	}
	// 冻结结果应落库进 run.Parameters
	var stored model.PipelineRun
	if err := db.Where("id = ?", run.ID).First(&stored).Error; err != nil {
		t.Fatalf("回读运行失败: %v", err)
	}
	if stored.Parameters["A"] != "1" {
		t.Fatalf("合并结果应冻结进 run.Parameters，实际 %v", stored.Parameters)
	}

	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("variables", model.JSONMap{"A": "2"}).Error; err != nil {
		t.Fatalf("篡改全局变量失败: %v", err)
	}
	got2, _, _, err := repo.LoadRunGraph(ctx, runID)
	if err != nil {
		t.Fatalf("重放加载失败: %v", err)
	}
	if got2.Parameters["A"] != "1" {
		t.Fatalf("冻结后重放不应吸收图级变量修改，实际 A=%q", got2.Parameters["A"])
	}
}

// svcForNodes 已移除：直接使用 seedNodesFixture 返回的 svc

func nodeNames(defs []*model.PipelineNode) []string {
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.NodeName)
	}
	return out
}

func assertDefEquals(t *testing.T, want, got *model.PipelineNode) {
	t.Helper()
	if want.NodeType != got.NodeType {
		t.Fatalf("节点 %s 类型漂移: want %s got %s", want.NodeName, want.NodeType, got.NodeType)
	}
	if want.Config["script"] != got.Config["script"] {
		t.Fatalf("节点 %s 配置漂移: want %v got %v", want.NodeName, want.Config["script"], got.Config["script"])
	}
	if len(want.DependsOn) != len(got.DependsOn) {
		t.Fatalf("节点 %s 依赖漂移: want %v got %v", want.NodeName, want.DependsOn, got.DependsOn)
	}
	for i := range want.DependsOn {
		if want.DependsOn[i] != got.DependsOn[i] {
			t.Fatalf("节点 %s 依赖漂移: want %v got %v", want.NodeName, want.DependsOn, got.DependsOn)
		}
	}
	if (want.TimeoutSeconds == nil) != (got.TimeoutSeconds == nil) ||
		(want.TimeoutSeconds != nil && *want.TimeoutSeconds != *got.TimeoutSeconds) {
		t.Fatalf("节点 %s 超时漂移: want %v got %v", want.NodeName, want.TimeoutSeconds, got.TimeoutSeconds)
	}
}
