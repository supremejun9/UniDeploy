package repository

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestBaseImageRepositoryCRUD(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.BaseImage{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBaseImageRepository(db)

	image := &model.BaseImage{
		Name:      "ut-jdk21",
		ImageRef:  "harbor.example.com/base/jdk:21",
		Remarks:   "单测夹具",
		CreatedBy: "ut",
	}
	if err := repo.Create(context.Background(), image); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(image) })

	got, err := repo.FindByID(context.Background(), image.ID)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if got.ImageRef != image.ImageRef {
		t.Fatalf("回读不一致: %q", got.ImageRef)
	}

	exists, err := repo.ExistsByName(context.Background(), "ut-jdk21", "")
	if err != nil || !exists {
		t.Fatalf("同名镜像应存在: exists=%v err=%v", exists, err)
	}
	exists, err = repo.ExistsByName(context.Background(), "ut-jdk21", image.ID)
	if err != nil || exists {
		t.Fatalf("排除自身后不应存在: exists=%v err=%v", exists, err)
	}

	got.Remarks = "已更新"
	if err := repo.Update(context.Background(), got); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if err := repo.Delete(context.Background(), image.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := repo.FindByID(context.Background(), image.ID); err != model.ErrBaseImageNotFound {
		t.Fatalf("软删后应返回 NotFound，实际: %v", err)
	}
}

func TestBaseImageRepositoryCountBoundPipelines(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineNode{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBaseImageRepository(db)

	const ref = "harbor.example.com/base/ut-jdk:21"
	app := &model.Application{Name: "ut-bi-bound-app", GitRepo: "https://git.example.com/team/app", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	pl := &model.Pipeline{
		ApplicationID: app.ID,
		JenkinsJob:    "ut-bi-job",
		NativeConfig:  model.ParamMap{"base_image": ref},
	}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(pl) })

	n, err := repo.CountBoundPipelines(context.Background(), ref)
	if err != nil {
		t.Fatalf("CountBoundPipelines 失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("按地址匹配应命中 1，实际 %d", n)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), "harbor.example.com/base/other:1"); err != nil || n != 0 {
		t.Fatalf("未引用镜像应返回 0: n=%d err=%v", n, err)
	}

	// 软删流水线不计为引用：应用删除级联软删后，残留快照不得锁死镜像删除
	if err := db.Delete(pl).Error; err != nil {
		t.Fatalf("软删流水线失败: %v", err)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), ref); err != nil || n != 0 {
		t.Fatalf("软删流水线不应计入引用: n=%d err=%v", n, err)
	}
}

// DAG buildkit 节点级镜像覆盖（base_image/runtime_base_image）同样构成引用；
// 归档节点不计，软删流水线下的节点不计
func TestBaseImageRepositoryCountBoundPipelinesDAGNodes(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineNode{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBaseImageRepository(db)

	const ref = "harbor.example.com/base/ut-node-jdk:21"
	app := &model.Application{Name: "ut-bi-node-app", GitRepo: "https://git.example.com/team/app", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	pl := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "ut-bi-node-job"}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(pl) })
	node := &model.PipelineNode{
		PipelineID: pl.ID, NodeName: "build", NodeType: model.NodeTypeBuildKit,
		Config: model.JSONMap{"runtime_base_image": ref},
	}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(node) })

	if n, err := repo.CountBoundPipelines(context.Background(), ref); err != nil || n != 1 {
		t.Fatalf("DAG 节点覆盖引用应命中 1: n=%d err=%v", n, err)
	}

	// 归档节点（历史运行占位）不计为引用
	node.Archived = true
	if err := db.Save(node).Error; err != nil {
		t.Fatalf("归档节点失败: %v", err)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), ref); err != nil || n != 0 {
		t.Fatalf("归档节点不应计入引用: n=%d err=%v", n, err)
	}
}
