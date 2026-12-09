package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// 环境过滤双路匹配：0071 目标环境快照在部署执行前即可归属 run（构建中可见），
// 旧路径（部署记录推导）保持兼容
func TestListRunsEnvironmentFilterMatchesSnapshot(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineRun{},
		&model.PipelineRunNode{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewPipelineRepository(db)
	ctx := context.Background()

	app := &model.Application{Name: "ut-envfilter-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/envfilter.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-envfilter"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	envA, envB := uuid.NewString(), uuid.NewString()

	// 构建中 run：仅有环境快照，无任何部署记录
	building := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG,
		Status: model.PipelineRunStatusRunning, Parameters: model.ParamMap{}, EnvironmentIDs: model.StringList{envA}}
	// 无部署节点 run：无快照、无部署记录
	pureBuild := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG,
		Status: model.PipelineRunStatusSuccess, Parameters: model.ParamMap{}}
	for _, run := range []*model.PipelineRun{building, pureBuild} {
		if err := repo.CreateRun(ctx, run); err != nil {
			t.Fatalf("创建运行失败: %v", err)
		}
	}

	result, err := repo.ListRuns(ctx, PipelineRunListFilter{PipelineID: pl.ID, EnvironmentID: envA, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("按快照环境过滤失败: %v", err)
	}
	if result.Total != 1 || len(result.Items) != 1 || result.Items[0].ID != building.ID {
		t.Fatalf("快照命中应仅返回构建中 run，实际 total=%d", result.Total)
	}

	result, err = repo.ListRuns(ctx, PipelineRunListFilter{PipelineID: pl.ID, EnvironmentID: envB, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("按未命中环境过滤失败: %v", err)
	}
	if result.Total != 0 {
		t.Fatalf("未命中环境不应返回任何 run，实际 total=%d", result.Total)
	}
}
