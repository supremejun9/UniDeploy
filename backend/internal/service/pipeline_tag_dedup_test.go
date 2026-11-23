package service

import (
	"fmt"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/migrations"
)

func TestReserveHistoricalBuildImagesMigration(t *testing.T) {
	db := testServiceDB(t)
	_, pl := seedPipelineFixture(t, db, nil)
	ref := fmt.Sprintf("registry.example.test/team/legacy-%s:v1", pl.ID)
	run := model.PipelineRun{PipelineID: pl.ID, Provider: model.PipelineProviderDAG, Status: model.PipelineRunStatusSuccess}
	if err := db.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("image_ref = ?", ref).Delete(&model.BuildImageReservation{})
		db.Unscoped().Where("run_id = ?", run.ID).Delete(&model.PipelineRunNode{})
		db.Unscoped().Where("pipeline_id = ?", pl.ID).Delete(&model.PipelineNode{})
	})
	for i := range 2 {
		def := model.PipelineNode{PipelineID: pl.ID, NodeName: fmt.Sprintf("legacy-build-%d", i), NodeType: model.NodeTypeBuildKit}
		if err := db.Create(&def).Error; err != nil {
			t.Fatal(err)
		}
		node := model.PipelineRunNode{RunID: run.ID, NodeID: def.ID, NodeName: def.NodeName, NodeType: def.NodeType, Status: model.NodeStatusSuccess, Outputs: model.JSONMap{"IMAGE_REF": ref}}
		if err := db.Create(&node).Error; err != nil {
			t.Fatal(err)
		}
	}
	sql, err := migrations.FS.ReadFile("0060_build_image_reservations.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.Exec(string(sql)).Error; err != nil {
			t.Fatal(err)
		}
	}
	var history model.BuildImageReservation
	if err := db.Take(&history, "image_ref = ?", ref).Error; err != nil {
		t.Fatal(err)
	}
	if history.NodeRunID != nil || history.Attempt != nil {
		t.Fatal("历史镜像只能保留引用，不应推断最后的推送尝试归属")
	}
}
