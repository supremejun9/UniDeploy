package service

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestRollbackTaskRejectsRunningTask(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.TakeoverTask{}, &model.TakeoverItem{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	repo := repository.NewTakeoverRepository(db)
	svc := NewTakeoverService(repository.NewEnvironmentRepository(db), nil, repo)
	ctx := context.Background()

	task := &model.TakeoverTask{ID: model.NewUUID(), EnvID: model.NewUUID(), Status: model.TakeoverStatusRunning, Total: 1, CreatedBy: "ut"}
	if err := repo.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(&model.TakeoverTask{}, "id = ?", task.ID) })

	_, err := svc.RollbackTask(ctx, task.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("running 任务应拒绝整批回滚(409),实际: %v", err)
	}
}
