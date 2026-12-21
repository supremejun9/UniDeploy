package service

import (
	"context"
	"testing"
	"time"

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

	err := svc.RollbackTask(ctx, task.ID)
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
	if _, err := svc.RetryTask(context.Background(), task.ID, "ut", model.RoleAdmin, false); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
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

// 执行进程中断遗留的悬挂接管任务：超阈值 pending/running 任务收敛 failed、
// 未完结明细收敛 failed（可重试），已完成明细与新鲜任务不受影响
func TestRecoverStaleTakeoverTasks(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.TakeoverTask{}, &model.TakeoverItem{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	repo := repository.NewTakeoverRepository(db)
	svc := NewTakeoverService(repository.NewEnvironmentRepository(db), nil, repo)
	ctx := context.Background()

	stale := &model.TakeoverTask{EnvID: model.NewUUID(), Status: model.TakeoverStatusRunning, Total: 3, Completed: 0, CreatedBy: "ut"}
	if err := repo.CreateTask(ctx, stale); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(&model.TakeoverItem{}, "task_id = ?", stale.ID) })
	t.Cleanup(func() { _ = db.Unscoped().Delete(&model.TakeoverTask{}, "id = ?", stale.ID) })
	items := []model.TakeoverItem{
		{TaskID: stale.ID, AppName: "app-ok", Namespace: "ns", Status: model.TakeoverStatusSuccess},
		{TaskID: stale.ID, AppName: "app-running", Namespace: "ns", Status: model.TakeoverStatusRunning},
		{TaskID: stale.ID, AppName: "app-pending", Namespace: "ns", Status: model.TakeoverStatusPending},
	}
	for i := range items {
		items[i].ID = model.NewUUID()
		if err := db.Create(&items[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Model(&model.TakeoverTask{}).Where("id = ?", stale.ID).
		UpdateColumn("updated_at", time.Now().Add(-2*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}

	fresh := &model.TakeoverTask{EnvID: model.NewUUID(), Status: model.TakeoverStatusRunning, Total: 1, CreatedBy: "ut"}
	if err := repo.CreateTask(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(&model.TakeoverTask{}, "id = ?", fresh.ID) })

	if err := svc.RecoverStaleTasks(ctx); err != nil {
		t.Fatalf("RecoverStaleTasks error = %v", err)
	}

	gotTask, err := repo.FindTaskByID(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.Status != model.TakeoverStatusFailed || gotTask.FinishedAt == nil {
		t.Fatalf("悬挂任务应收敛 failed 且写 finished_at: status=%s finished=%v", gotTask.Status, gotTask.FinishedAt)
	}
	if gotTask.Completed != 1 || gotTask.Failed != 2 {
		t.Fatalf("计数应按明细重算: completed=%d failed=%d", gotTask.Completed, gotTask.Failed)
	}
	gotItems, err := repo.ListItemsByTask(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range gotItems {
		switch it.AppName {
		case "app-ok":
			if it.Status != model.TakeoverStatusSuccess {
				t.Errorf("已完成明细不应被改写: status=%s", it.Status)
			}
		case "app-running", "app-pending":
			if it.Status != model.TakeoverStatusFailed || it.Error == "" || it.FinishedAt == nil {
				t.Errorf("未完结明细应收敛 failed 并回填错误: app=%s status=%s err=%q", it.AppName, it.Status, it.Error)
			}
		}
	}
	freshGot, err := repo.FindTaskByID(ctx, fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshGot.Status != model.TakeoverStatusRunning {
		t.Fatalf("新鲜 running 任务不应被恢复: status=%s", freshGot.Status)
	}
}
