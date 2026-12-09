package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

func timeoutPtr(seconds int) *int { return &seconds }

// 在途互斥：同应用已有 pending/running run 时触发构建应被拒绝；
// 仅有终态 run 时不拦截（测试库无 0070 唯一索引，此处覆盖应用层预检路径）
func TestTriggerBuildRejectedWhenActiveRunExists(t *testing.T) {
	repo, _, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	ctx := context.Background()

	active := &model.PipelineRun{
		PipelineID: pipeline.ID,
		Status:     model.PipelineRunStatusRunning,
		Provider:   model.PipelineProviderDAG,
		Parameters: model.ParamMap{},
	}
	if err := repo.CreateRun(ctx, active); err != nil {
		t.Fatalf("创建在途运行失败: %v", err)
	}

	svc := NewPipelineService(repository.NewApplicationRepository(db), repo, nil)
	_, err := svc.TriggerBuild(ctx, pipeline.ID, nil, "ut")
	if err == nil {
		t.Fatal("存在在途 run 时触发应被拒绝")
	}
	if !strings.Contains(err.Error(), "已有进行中") {
		t.Fatalf("拒绝原因应提示在途构建/发布，实际 %q", err.Error())
	}
}

func TestTriggerBuildAllowedWhenOnlyTerminalRuns(t *testing.T) {
	repo, _, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineRun{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	ctx := context.Background()

	done := &model.PipelineRun{
		PipelineID: pipeline.ID,
		Status:     model.PipelineRunStatusSuccess,
		Provider:   model.PipelineProviderDAG,
		Parameters: model.ParamMap{},
	}
	if err := repo.CreateRun(ctx, done); err != nil {
		t.Fatalf("创建终态运行失败: %v", err)
	}

	svc := NewPipelineService(repository.NewApplicationRepository(db), repo, nil)
	// 未装 DAG 引擎：通过互斥预检后应停在「引擎未就绪」，而非在途拒绝
	_, err := svc.TriggerBuild(ctx, pipeline.ID, nil, "ut")
	if err == nil {
		t.Fatal("未装引擎应报错")
	}
	if strings.Contains(err.Error(), "已有进行中") {
		t.Fatalf("终态 run 不应触发互斥拒绝，实际 %q", err.Error())
	}
}

// 触发 DAG run 时按编排定义 argocd_deploy 节点落目标环境快照（0071）：
// 部署执行前环境过滤即可归属构建中的 run
func TestTriggerDAGBuildSnapshotsEnvironmentIDs(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineNode{}, &model.PipelineRunNode{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移节点/环境表失败: %v", err)
	}
	ctx := context.Background()

	env := &model.Environment{
		Name:          "ut-env-" + uuid.NewString()[:8],
		K8sClusterURL: "https://k8s.example.com",
		K8sKubeconfig: "ut",
		ArgoCDURL:     "https://argocd.example.com",
		ArgoCDToken:   "ut",
		RegistryURL:   "registry.example.com/ut",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		nodeInput("build", model.NodeTypeBuildKit, nil, 120),
		{NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy, DependsOn: []string{"build"},
			Config: model.JSONMap{"app_name": "ut-app", "env_name": env.Name}, TimeoutSeconds: timeoutPtr(600)},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("provider", model.PipelineProviderDAG).Error; err != nil {
		t.Fatalf("切换 DAG 引擎失败: %v", err)
	}
	svc = NewPipelineService(repository.NewApplicationRepository(db), repo, nil)
	svc.SetEnvironments(repository.NewEnvironmentRepository(db))
	svc.SetDAGEngine(&fakeDAGEngine{runCalled: make(chan struct{}, 1)})

	run, err := svc.TriggerBuild(ctx, pipeline.ID, nil, "ut")
	if err != nil {
		t.Fatalf("触发 DAG 构建失败: %v", err)
	}
	if len(run.EnvironmentIDs) != 1 || run.EnvironmentIDs[0] != env.ID {
		t.Fatalf("run 应带目标环境快照 [%s]，实际 %v", env.ID, run.EnvironmentIDs)
	}
}

// 部署节点引用不存在的环境：触发即拒绝（编排错误提前暴露，而非执行期节点失败）
func TestTriggerDAGBuildRejectsUnknownEnvName(t *testing.T) {
	repo, svc, pipeline := seedNodesFixture(t)
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.PipelineNode{}, &model.PipelineRunNode{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移节点/环境表失败: %v", err)
	}
	ctx := context.Background()
	if _, err := svc.SavePipelineNodes(ctx, pipeline.ID, []SaveNodesInput{
		{NodeName: "deploy", NodeType: model.NodeTypeArgoCDDeploy,
			Config: model.JSONMap{"app_name": "ut-app", "env_name": "no-such-env"}, TimeoutSeconds: timeoutPtr(600)},
	}, ""); err != nil {
		t.Fatalf("保存编排失败: %v", err)
	}
	if err := db.Model(&model.Pipeline{}).Where("id = ?", pipeline.ID).
		Update("provider", model.PipelineProviderDAG).Error; err != nil {
		t.Fatalf("切换 DAG 引擎失败: %v", err)
	}
	svc = NewPipelineService(repository.NewApplicationRepository(db), repo, nil)
	svc.SetEnvironments(repository.NewEnvironmentRepository(db))
	svc.SetDAGEngine(&fakeDAGEngine{})

	_, err := svc.TriggerBuild(ctx, pipeline.ID, nil, "ut")
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("引用未知环境应触发即拒绝，实际 %v", err)
	}
}
