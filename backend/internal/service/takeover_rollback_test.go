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

func TestRetryTaskLimit(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.TakeoverTask{}, &model.TakeoverItem{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewTakeoverRepository(db)
	svc := NewTakeoverService(repository.NewEnvironmentRepository(db), nil, repo)
	task := &model.TakeoverTask{EnvID: "00000000-0000-0000-0000-00000000e101", Status: model.TakeoverStatusFailed, Total: 1, RetryCount: 3, CreatedBy: "ut"}
	if err := repo.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(&model.TakeoverTask{}, "id = ?", task.ID) })
	if _, err := svc.RetryTask(context.Background(), task.ID, "ut", false); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("重试 3 次后应拒绝(409),实际: %v", err)
	}
}

func TestEnvNameByIDReturnsError(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Environment{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	svc := NewTakeoverService(repository.NewEnvironmentRepository(db), nil, repository.NewTakeoverRepository(db))

	name, err := svc.envNameByID(context.Background(), "00000000-0000-0000-0000-00000000e404")
	if err == nil {
		t.Fatalf("环境不存在时 envNameByID 应返回错误,实际返回 %q", name)
	}
}
