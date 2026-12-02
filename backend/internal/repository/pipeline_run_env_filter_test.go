package repository

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"

	"github.com/unideploy/unideploy/internal/model"
)

// 流水线环境过滤（应用详情环境选项卡）：run 经 argocd_deploy 节点的
// external_ref 关联部署记录推导目标环境；纯构建 run（无部署节点）不归属
// 任何环境，加环境过滤时不返回

func TestListRunsFiltersByDeploymentEnvironment(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Pipeline{}, &model.PipelineRun{}, &model.PipelineNode{}, &model.PipelineRunNode{}, &model.DeploymentRecord{}, &model.Environment{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewPipelineRepository(db)
	ctx := context.Background()

	envA, envB := uuid.NewString(), uuid.NewString()
	newEnv := func(id, name string) {
		t.Helper()
		e := &model.Environment{
			ID: id, Name: name, K8sClusterURL: "https://k8s.example", K8sKubeconfig: "ut",
			ArgoCDURL: "https://argocd.example", ArgoCDToken: "ut", RegistryURL: "https://registry.example",
		}
		if err := db.Create(e).Error; err != nil {
			t.Fatalf("创建环境 %s 失败: %v", name, err)
		}
		t.Cleanup(func() {
			db.Unscoped().Where("id = ?", id).Delete(&model.Environment{})
		})
	}
	newEnv(envA, "ut-pipe-env-a-"+uuid.NewString()[:8])
	newEnv(envB, "ut-pipe-env-b-"+uuid.NewString()[:8])
	app := &model.Application{Name: "ut-pipe-env-" + uuid.NewString()[:8], GitRepo: "https://git.example.com/ut/pipe-env.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "team/ut-pipe-env", Provider: model.PipelineProviderDAG}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineNode{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineRun{})
		db.Unscoped().Where("id = ?", pl.ID).Delete(&model.Pipeline{})
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})

	newDeployRecord := func(envID string) string {
		t.Helper()
		rec := &model.DeploymentRecord{
			ApplicationID: app.ID,
			EnvironmentID: envID,
			ImageTag:      "v1.0.0",
			Status:        model.DeploymentStatusSuccess,
			Operator:      "ut",
		}
		if err := db.Create(rec).Error; err != nil {
			t.Fatalf("创建部署记录失败: %v", err)
		}
		return rec.ID
	}
	newRun := func(name string, deployEnvID string) string {
		t.Helper()
		run := &model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusSuccess, Parameters: model.ParamMap{}}
		if err := db.Create(run).Error; err != nil {
			t.Fatalf("创建运行失败: %v", err)
		}
		def := &model.PipelineNode{PipelineID: pl.ID, NodeName: name, NodeType: model.NodeTypeArgoCDDeploy}
		if err := db.Create(def).Error; err != nil {
			t.Fatalf("创建节点定义失败: %v", err)
		}
		node := &model.PipelineRunNode{
			RunID: run.ID, NodeID: def.ID, NodeName: name, NodeType: model.NodeTypeArgoCDDeploy,
			ConfigSnapshot: model.JSONMap{}, Status: model.NodeStatusSuccess,
		}
		if deployEnvID != "" {
			node.ExternalRef = newDeployRecord(deployEnvID)
		}
		if err := db.Create(node).Error; err != nil {
			t.Fatalf("创建节点失败: %v", err)
		}
		return run.ID
	}
	runA := newRun("deploy-a", envA)
	runB := newRun("deploy-b", envB)
	buildOnly := newRun("build-only", "")

	assertRuns := func(envID string, wantIDs []string) {
		t.Helper()
		res, err := repo.ListRuns(ctx, PipelineRunListFilter{PipelineID: pl.ID, EnvironmentID: envID, Page: 1, PageSize: 20})
		if err != nil {
			t.Fatalf("ListRuns(env=%q) 失败: %v", envID, err)
		}
		got := make([]string, 0, len(res.Items))
		for _, r := range res.Items {
			got = append(got, r.ID)
		}
		sort.Strings(got)
		want := append([]string(nil), wantIDs...)
		sort.Strings(want)
		if res.Total != int64(len(wantIDs)) || !reflect.DeepEqual(got, want) {
			t.Errorf("ListRuns(env=%q) = %v (total %d), 期望 %v", envID, got, res.Total, wantIDs)
		}
	}
	assertRuns(envA, []string{runA})
	assertRuns(envB, []string{runB})
	// 不带环境过滤返回全部（含纯构建 run）
	assertRuns("", []string{runA, runB, buildOnly})
}
