package repository

import (
	"context"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
)

// seedStateFixture 创建 应用+环境+指定状态的部署记录 夹具（含清理）。
// createdAt/startedAt 为 nil 时交给 GORM 默认值
func seedStateFixture(t *testing.T, db *gorm.DB, status string, createdAt *time.Time, startedAt *time.Time) (*model.Application, *model.Environment, *model.DeploymentRecord) {
	t.Helper()
	app := &model.Application{Name: "ut-dsm-app-" + time.Now().Format("150405.000000000"), GitRepo: "https://git.example.com/team/dsm", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	env := &model.Environment{
		Name:          "ut-dsm-env-" + time.Now().Format("150405.000000000"),
		K8sClusterURL: "https://k8s-ut.example.com:6443",
		K8sKubeconfig: "fake-kubeconfig",
		IsActive:      true,
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	record := &model.DeploymentRecord{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v1.0.0",
		Status:        status,
		Operator:      "ut",
	}
	if createdAt != nil {
		record.CreatedAt = *createdAt
	}
	record.StartedAt = startedAt
	if err := db.Create(record).Error; err != nil {
		t.Fatalf("创建部署记录失败(status=%s): %v", status, err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})
	return app, env, record
}

func reloadStateRecord(t *testing.T, db *gorm.DB, id string) *model.DeploymentRecord {
	t.Helper()
	var got model.DeploymentRecord
	if err := db.Where("id = ?", id).First(&got).Error; err != nil {
		t.Fatalf("回读部署记录失败: %v", err)
	}
	return &got
}

func mustCreateActiveUniqueIndex(t *testing.T, db *gorm.DB) {
	t.Helper()
	// 与 migrations/0012_deployment_active_mutex.sql 同构的部分唯一索引（幂等创建）
	err := db.Exec(
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_deployments_active_app_env " +
			"ON deployment_records (application_id, environment_id) " +
			"WHERE status IN ('pending_approval','approved','pending','running')",
	).Error
	if err != nil {
		t.Skipf("在途互斥唯一索引创建失败（测试库存量数据冲突？），跳过冲突用例: %v", err)
	}
}

func TestDeploymentUpdateStatusIfActive(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	t.Run("pending到running推进且不落终态字段", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusPending, nil, nil)
		updated, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusRunning, nil)
		if err != nil || !updated {
			t.Fatalf("updated=%v err=%v，期望 true/nil", updated, err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.Status != model.DeploymentStatusRunning || got.FinishedAt != nil || got.DurationSeconds != nil {
			t.Fatalf("pending→running 不应落终态字段: %+v", got)
		}
	})

	t.Run("running到success计算耗时", func(t *testing.T) {
		started := time.Now().Add(-90 * time.Second)
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, &started)
		finished := time.Now()
		updated, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusSuccess, &finished)
		if err != nil || !updated {
			t.Fatalf("updated=%v err=%v，期望 true/nil", updated, err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.Status != model.DeploymentStatusSuccess || got.FinishedAt == nil || got.DurationSeconds == nil {
			t.Fatalf("终态字段缺失: %+v", got)
		}
		if d := *got.DurationSeconds; d < 89 || d > 91 {
			t.Fatalf("duration_seconds=%d，期望约 90", d)
		}
	})

	t.Run("未开跑即终态则耗时为NULL", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, nil)
		finished := time.Now()
		if _, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusFailed, &finished); err != nil {
			t.Fatalf("running→failed 兜底收敛应合法: %v", err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.Status != model.DeploymentStatusFailed || got.FinishedAt == nil || got.DurationSeconds != nil {
			t.Fatalf("started_at 为 NULL 时 duration 应为 NULL: %+v", got)
		}
	})

	t.Run("非法目标状态被状态机拒绝且不落库", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusPending, nil, nil)
		updated, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusPendingApproval, nil)
		if err != model.ErrIllegalDeploymentTransition || updated {
			t.Fatalf("err=%v updated=%v，期望 ErrIllegalDeploymentTransition/false", err, updated)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.Status != model.DeploymentStatusPending {
			t.Fatalf("非法转移不应改库: %s", got.Status)
		}
	})

	t.Run("终态记录不可被推进", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
		updated, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusRunning, nil)
		if err != nil || updated {
			t.Fatalf("success 记录应命中 0 行: updated=%v err=%v", updated, err)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.Status != model.DeploymentStatusSuccess {
			t.Fatalf("终态记录不应被改: %s", got.Status)
		}
	})

	t.Run("approved不在CAS在途集合", func(t *testing.T) {
		// approved 的推进由执行链 UpdateStartedAtIfPending/TransitionStatus 负责，
		// UpdateStatusIfActive 仅保护 pending/running
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		updated, err := r.UpdateStatusIfActive(ctx, rec.ID, model.DeploymentStatusRunning, nil)
		if err != nil || updated {
			t.Fatalf("approved 应命中 0 行: updated=%v err=%v", updated, err)
		}
	})
}

func TestDeploymentTransitionStatus(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	t.Run("approved到pending审批执行放行", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		if err := r.TransitionStatus(ctx, rec.ID, []string{model.DeploymentStatusApproved}, model.DeploymentStatusPending); err != nil {
			t.Fatalf("approved→pending 应放行: %v", err)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.Status != model.DeploymentStatusPending {
			t.Fatalf("状态应为 pending: %s", got.Status)
		}
	})

	t.Run("from集合任一非法即整体拒绝", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		err := r.TransitionStatus(ctx, rec.ID,
			[]string{model.DeploymentStatusApproved, model.DeploymentStatusPendingApproval},
			model.DeploymentStatusRejected)
		if err != model.ErrIllegalDeploymentTransition {
			t.Fatalf("approved→rejected 不合法应整体拒绝: %v", err)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.Status != model.DeploymentStatusApproved {
			t.Fatalf("整体拒绝不应改库: %s", got.Status)
		}
	})

	t.Run("条件不命中静默通过不改库", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, nil)
		// to=failed 恒合法，但 running 不在 from 集合，0 行命中且无错误
		if err := r.TransitionStatus(ctx, rec.ID, []string{model.DeploymentStatusApproved}, model.DeploymentStatusFailed); err != nil {
			t.Fatalf("0 行命中应静默通过: %v", err)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.Status != model.DeploymentStatusRunning {
			t.Fatalf("条件不命中不应改库: %s", got.Status)
		}
	})
}

func TestDeploymentTransitionToFailed(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	t.Run("approved收敛failed必落终态时间", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		finishedAt := time.Now().Add(-time.Second)
		if err := r.TransitionToFailed(ctx, rec.ID, []string{model.DeploymentStatusApproved}, finishedAt); err != nil {
			t.Fatalf("approved→failed 应成功: %v", err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.Status != model.DeploymentStatusFailed || got.FinishedAt == nil {
			t.Fatalf("终态时间缺失: %+v", got)
		}
		if got.FinishedAt.Sub(finishedAt) > time.Second {
			t.Fatalf("finished_at 应为调用方给定的 finishedAt: %v vs %v", *got.FinishedAt, finishedAt)
		}
	})

	t.Run("不在from集合不误伤", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, nil)
		if err := r.TransitionToFailed(ctx, rec.ID, []string{model.DeploymentStatusApproved}, time.Now()); err != nil {
			t.Fatalf("0 行命中不应报错: %v", err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.Status != model.DeploymentStatusRunning || got.FinishedAt != nil {
			t.Fatalf("running 不应被 approved 收敛误伤: %+v", got)
		}
	})
}

func TestDeploymentUpdateStartedAtIfPending(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	t.Run("pending未开跑写入成功", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusPending, nil, nil)
		started := time.Now()
		ok, err := r.UpdateStartedAtIfPending(ctx, rec.ID, started)
		if err != nil || !ok {
			t.Fatalf("ok=%v err=%v，期望 true/nil", ok, err)
		}
		got := reloadStateRecord(t, db, rec.ID)
		if got.StartedAt == nil || got.StartedAt.Sub(started).Abs() > time.Second {
			t.Fatalf("started_at 未正确写入: %+v", got.StartedAt)
		}
	})

	t.Run("已开跑TOCTOU拒绝", func(t *testing.T) {
		first := time.Now().Add(-time.Minute)
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusPending, nil, &first)
		ok, err := r.UpdateStartedAtIfPending(ctx, rec.ID, time.Now())
		if err != nil || ok {
			t.Fatalf("started_at 非空应拒绝: ok=%v err=%v", ok, err)
		}
		if got := reloadStateRecord(t, db, rec.ID); got.StartedAt.Sub(first).Abs() > time.Second {
			t.Fatalf("started_at 不应被覆盖: %v", got.StartedAt)
		}
	})

	t.Run("非pending拒绝", func(t *testing.T) {
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, nil)
		ok, err := r.UpdateStartedAtIfPending(ctx, rec.ID, time.Now())
		if err != nil || ok {
			t.Fatalf("running 应拒绝: ok=%v err=%v", ok, err)
		}
	})
}

func TestDeploymentExpireStaleApproved(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	// 直接压 updated_at 以控制超时判定基准
	setUpdatedAt := func(id string, at time.Time) {
		t.Helper()
		if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", id).
			Updates(map[string]any{"updated_at": at}).Error; err != nil {
			t.Fatalf("压 updated_at 失败: %v", err)
		}
	}

	t.Run("超时approved收敛为failed", func(t *testing.T) {
		_, _, stale := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		_, _, fresh := seedStateFixture(t, db, model.DeploymentStatusApproved, nil, nil)
		_, _, running := seedStateFixture(t, db, model.DeploymentStatusRunning, nil, nil)
		setUpdatedAt(stale.ID, time.Now().Add(-2*time.Hour))
		setUpdatedAt(running.ID, time.Now().Add(-2*time.Hour))

		n, err := r.ExpireStaleApproved(ctx, time.Now().Add(-1*time.Hour))
		if err != nil {
			t.Fatalf("ExpireStaleApproved 失败: %v", err)
		}
		if n < 1 {
			t.Fatalf("至少应收敛 1 条超时 approved，实际 %d", n)
		}
		if got := reloadStateRecord(t, db, stale.ID); got.Status != model.DeploymentStatusFailed || got.FinishedAt == nil {
			t.Fatalf("超时 approved 应收敛为 failed 并落终态时间: %+v", got)
		}
		if got := reloadStateRecord(t, db, fresh.ID); got.Status != model.DeploymentStatusApproved {
			t.Fatalf("未超时 approved 不应被收敛: %s", got.Status)
		}
		if got := reloadStateRecord(t, db, running.ID); got.Status != model.DeploymentStatusRunning {
			t.Fatalf("running 不应被 ExpireStaleApproved 误伤: %s", got.Status)
		}
	})
}

func TestDeploymentListStaleActive(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	old := time.Now().Add(-8 * 24 * time.Hour)
	pendingIDs := map[string]bool{}
	for _, status := range []string{
		model.DeploymentStatusPending, model.DeploymentStatusRunning,
		model.DeploymentStatusApproved, model.DeploymentStatusPendingApproval,
	} {
		_, _, rec := seedStateFixture(t, db, status, &old, nil)
		pendingIDs[rec.ID] = true
	}

	items, err := r.ListStaleActive(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("ListStaleActive 失败: %v", err)
	}
	found := map[string]string{}
	for i := range items {
		found[items[i].ID] = items[i].Status
	}
	for _, want := range []string{model.DeploymentStatusPending, model.DeploymentStatusRunning, model.DeploymentStatusApproved} {
		hit := false
		for id := range pendingIDs {
			if found[id] == want {
				hit = true
			}
		}
		if !hit {
			t.Fatalf("超期 %s 记录应被清理目标命中", want)
		}
	}
	for id, status := range found {
		if status == model.DeploymentStatusPendingApproval {
			t.Fatalf("pending_approval 不在 StaleActive 集合（由审批超时扫描负责），但 %s 被返回", id)
		}
	}
}

func TestDeploymentQueuePositions(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	base := time.Now().Add(-time.Minute)
	var queuedIDs []string
	for i := 0; i < 3; i++ {
		created := base.Add(time.Duration(i) * time.Second)
		_, _, rec := seedStateFixture(t, db, model.DeploymentStatusPending, &created, nil)
		queuedIDs = append(queuedIDs, rec.ID)
	}
	// 非排队样本：running 与已开跑 pending 不参与位次
	_, _, startedPending := seedStateFixture(t, db, model.DeploymentStatusPending, &base, &base)
	_, _, runningRec := seedStateFixture(t, db, model.DeploymentStatusRunning, &base, nil)

	positions, err := r.QueuePositions(ctx)
	if err != nil {
		t.Fatalf("QueuePositions 失败: %v", err)
	}
	for i, id := range queuedIDs {
		if positions[id] != i+1 {
			t.Fatalf("FIFO 位次不符: %s 期望 %d 实际 %d", id, i+1, positions[id])
		}
	}
	if positions[startedPending.ID] != 0 || positions[runningRec.ID] != 0 {
		t.Fatalf("已开跑/running 记录不应有排队位次: %+v", positions)
	}
}

func TestDeploymentCreateRollbackTx(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	t.Run("只建回滚记录，不预写历史（3.1）", func(t *testing.T) {
		app, env, before := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
		// after 记录：晚于 before 的成功部署——回滚尚未发生，必须保持 success
		afterCreated := time.Now()
		after := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: "v1.0.2", Status: model.DeploymentStatusSuccess, Operator: "ut", CreatedAt: afterCreated,
		}
		if err := db.Create(after).Error; err != nil {
			t.Fatalf("创建 after 成功记录失败: %v", err)
		}

		rb := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: before.ImageTag, Status: model.DeploymentStatusPending,
			Operator: "ut", Description: "rollback to v1.0.0",
		}
		if err := r.CreateRollbackTx(ctx, rb); err != nil {
			t.Fatalf("CreateRollbackTx 失败: %v", err)
		}
		if got := reloadStateRecord(t, db, rb.ID); got.Status != model.DeploymentStatusPending {
			t.Fatalf("回滚记录应落库为 pending: %+v", got)
		}
		if got := reloadStateRecord(t, db, after.ID); got.Status != model.DeploymentStatusSuccess {
			t.Fatalf("回滚未收敛前历史不得预写（3.1）: %s", got.Status)
		}
	})

	t.Run("互斥冲突落库失败不留痕", func(t *testing.T) {
		mustCreateActiveUniqueIndex(t, db)

		app, env, before := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
		afterCreated := time.Now()
		after := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: "v1.0.2", Status: model.DeploymentStatusSuccess, Operator: "ut", CreatedAt: afterCreated,
		}
		if err := db.Create(after).Error; err != nil {
			t.Fatalf("创建 after 成功记录失败: %v", err)
		}
		// 占用 app+env 在途互斥：另一条 pending 在途记录
		blocker := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: "v1.0.3", Status: model.DeploymentStatusPending, Operator: "ut",
		}
		if err := db.Create(blocker).Error; err != nil {
			t.Fatalf("创建占位 pending 失败: %v", err)
		}

		rb := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: before.ImageTag, Status: model.DeploymentStatusPending, Operator: "ut",
		}
		if err := r.CreateRollbackTx(ctx, rb); err == nil {
			t.Fatalf("占用在途互斥时应冲突失败")
		}
		if got := reloadStateRecord(t, db, after.ID); got.Status != model.DeploymentStatusSuccess {
			t.Fatalf("历史不应被改写: %s", got.Status)
		}
		var cnt int64
		db.Model(&model.DeploymentRecord{}).Where("id = ?", rb.ID).Count(&cnt)
		if cnt != 0 {
			t.Fatalf("回滚记录不应落库")
		}
	})

	t.Run("MarkLaterSuccessAsRolledBack 收敛后改写且排除自身", func(t *testing.T) {
		app, env, before := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
		later := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: "v1.0.2", Status: model.DeploymentStatusSuccess, Operator: "ut", CreatedAt: time.Now(),
		}
		if err := db.Create(later).Error; err != nil {
			t.Fatalf("创建 later 失败: %v", err)
		}
		// 回滚记录自身：晚于 target 创建且已 success——必须被排除，否则自我改写
		self := &model.DeploymentRecord{
			ApplicationID: app.ID, EnvironmentID: env.ID,
			ImageTag: before.ImageTag, Status: model.DeploymentStatusSuccess, Operator: "ut", CreatedAt: time.Now(),
		}
		if err := db.Create(self).Error; err != nil {
			t.Fatalf("创建回滚记录失败: %v", err)
		}

		if err := r.MarkLaterSuccessAsRolledBack(ctx, app.ID, env.ID, before, self.ID); err != nil {
			t.Fatalf("MarkLaterSuccessAsRolledBack 失败: %v", err)
		}
		if got := reloadStateRecord(t, db, later.ID); got.Status != model.DeploymentStatusRollback {
			t.Fatalf("回滚目标之后的历史应标记 rollback: %s", got.Status)
		}
		if got := reloadStateRecord(t, db, self.ID); got.Status != model.DeploymentStatusSuccess {
			t.Fatalf("回滚记录自身不得被改写（excludeID）: %s", got.Status)
		}
		if got := reloadStateRecord(t, db, before.ID); got.Status != model.DeploymentStatusSuccess {
			t.Fatalf("回滚目标本身不应被标 rollback: %s", got.Status)
		}
	})
}
