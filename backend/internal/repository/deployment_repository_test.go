package repository

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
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
		if updated, err := r.TransitionToFailed(ctx, rec.ID, model.DeploymentStatusApproved, finishedAt); err != nil || !updated {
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
		if updated, err := r.TransitionToFailed(ctx, rec.ID, model.DeploymentStatusApproved, time.Now()); err != nil || updated {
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

func TestTakeoverDeploymentAdmissionUsesRecordedBinding(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	app, env, history := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	task := &model.TakeoverTask{EnvID: env.ID, Status: model.TakeoverStatusSuccess}
	if err := db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Delete(task).Error })
	original := model.TakeoverItem{
		TaskID: task.ID, ApplicationID: app.ID, AppName: app.Name, EnvironmentID: env.ID,
		Status: model.TakeoverStatusSuccess, Namespace: "existing", ArgoCDAppName: "existing-dev", ArgoProject: "dev",
		ArgoURL: "https://argo.example.test", ArgoUID: "original-uid", RepoURL: "https://git.example.test/config.git",
		Revision: "main", ChartPath: "templates/generic", ValuesPath: "apps/dev/existing/values.yaml",
	}
	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID:     app.ID,
		EnvironmentID:     env.ID,
		Namespace:         original.Namespace,
		RepoURL:           original.RepoURL,
		Revision:          original.Revision,
		KustomizePath:     "envs/dev/existing",
		ChartPath:         original.ChartPath,
		ValuesPath:        original.ValuesPath,
		WorkloadKind:      model.WorkloadKindDeployment,
		WorkloadName:      app.Name,
		TargetContainer:   app.Name,
		Origin:            model.GitOpsOriginImported,
		ArgoCDApplication: original.ArgoCDAppName,
		Project:           original.ArgoProject,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(bindingRow).Error })
	originalTarget := model.DeploymentTarget{
		ArgoURL: original.ArgoURL, ArgoUID: original.ArgoUID, Name: original.ArgoCDAppName, Namespace: original.Namespace,
		Project: original.ArgoProject, RepoURL: original.RepoURL, Revision: original.Revision, Path: original.ChartPath, ValuesPath: original.ValuesPath,
	}
	deployments := NewDeploymentRepository(db)
	approvals := NewApprovalRepository(db)
	approvals.SetEventSink(NewPlatformEventRepository(db))
	for _, path := range []string{"direct", "approval", "rollback"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				change func(*model.TakeoverItem, *model.DeploymentTarget)
				allow  bool
			}{
				{"matches", func(*model.TakeoverItem, *model.DeploymentTarget) {}, true},
				{"legacy_empty_fields", func(i *model.TakeoverItem, _ *model.DeploymentTarget) {
					i.ArgoUID, i.ArgoURL, i.EnvironmentID, i.ArgoProject = "", "", "", ""
					i.RepoURL, i.Revision, i.ChartPath, i.ValuesPath = "", "", "", ""
				}, true},
				{"different_uid", func(i *model.TakeoverItem, _ *model.DeploymentTarget) { i.ArgoUID = "different-uid" }, false},
				{"different_instance", func(i *model.TakeoverItem, _ *model.DeploymentTarget) { i.ArgoURL = "https://other-argo.example.test" }, false},
				{"different_recorded_branch", func(i *model.TakeoverItem, _ *model.DeploymentTarget) { i.Revision = "old-branch" }, false},
				{"different_values_file", func(_ *model.TakeoverItem, target *model.DeploymentTarget) {
					target.ValuesPath = "apps/different/values.yaml"
				}, false},
				{"missing_live_uid", func(_ *model.TakeoverItem, target *model.DeploymentTarget) { target.ArgoUID = "" }, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					item, target := original, originalTarget
					tc.change(&item, &target)
					if err := db.Create(&item).Error; err != nil {
						t.Fatal(err)
					}
					record := &model.DeploymentRecord{ID: model.NewUUID(), ApplicationID: app.ID, EnvironmentID: env.ID,
						ImageTag: "v2", Status: model.DeploymentStatusPending, Operator: "ut", Target: &target}
					t.Cleanup(func() {
						_ = db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{}).Error
						steps := db.Model(&model.DeploymentApproval{}).Select("id").Where("deployment_id = ?", record.ID)
						_ = db.Where("approval_id IN (?)", steps).Delete(&model.ApprovalStep{}).Error
						_ = db.Unscoped().Where("deployment_id = ?", record.ID).Delete(&model.DeploymentApproval{}).Error
						_ = db.Unscoped().Delete(record).Error
						_ = db.Delete(&item).Error
					})
					var err error
					switch path {
					case "direct":
						err = deployments.Create(ctx, record)
					case "approval":
						record.Status = model.DeploymentStatusPendingApproval
						err = approvals.CreateWithDeploymentTx(ctx, record, func(r *model.DeploymentRecord) *model.DeploymentApproval {
							return &model.DeploymentApproval{DeploymentID: r.ID, Approvers: model.StringList{"reviewer"}, ExpiresAt: time.Now().Add(time.Hour)}
						}, app, env, model.ApprovalStep{StepOrder: 1, ApproverRoles: model.StringList{model.RoleAdmin}})
					case "rollback":
						record.RollbackFrom = &history.ID
						err = deployments.CreateRollbackTx(ctx, record)
					}
					var deploymentsWant, approvalsWant, eventsWant int64
					if tc.allow {
						if err != nil {
							t.Fatalf("合法绑定不应被拒绝: %v", err)
						}
						deploymentsWant = 1
						if path == "approval" {
							approvalsWant, eventsWant = 1, 3
						}
					} else if errx.Code(err) != 40901 {
						t.Fatalf("不一致的归属必须拒绝受理: %v", err)
					}
					for _, check := range []struct {
						query *gorm.DB
						want  int64
					}{
						{db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID), deploymentsWant},
						{db.Model(&model.DeploymentApproval{}).Where("deployment_id = ?", record.ID), approvalsWant},
						{db.Model(&model.ApprovalStep{}).Where("approval_id IN (?)", db.Model(&model.DeploymentApproval{}).Select("id").Where("deployment_id = ?", record.ID)), approvalsWant},
						{db.Model(&model.PlatformEvent{}).Where("aggregate_id = ?", record.ID), eventsWant},
					} {
						var got int64
						if err := check.query.Count(&got).Error; err != nil || got != check.want {
							t.Fatalf("持久化行数=%d，期望 %d: %v", got, check.want, err)
						}
					}
					if got := reloadStateRecord(t, db, history.ID); got.Status != model.DeploymentStatusSuccess {
						t.Fatalf("受理不得改写发布历史: %s", got.Status)
					}
				})
			}
		})
	}
}

func TestDeploymentReconcileBatchesRotateAndRejectOldChecks(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	_, env, _ := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	const eligible = 52
	apps := make([]model.Application, eligible+4)
	ids := make([]string, len(apps))
	for i := range apps {
		ids[i] = model.NewUUID()
		apps[i] = model.Application{ID: ids[i], Name: "ut-recheck-" + ids[i], CreatedBy: "ut"}
	}
	if err := db.Create(&apps).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("application_id IN ?", ids).Delete(&model.DeploymentRecord{}).Error
		_ = db.Unscoped().Where("id IN ?", ids).Delete(&model.Application{}).Error
	})
	start := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	records := make([]model.DeploymentRecord, len(apps))
	for i, id := range ids {
		started := start.Add(time.Duration(i) * time.Second)
		records[i] = model.DeploymentRecord{ApplicationID: id, EnvironmentID: env.ID, Status: model.DeploymentStatusRunning,
			StartedAt: &started, AppliedAt: &started, Target: &model.DeploymentTarget{ArgoUID: "uid"}, ImageTag: "v1", Operator: "ut"}
	}
	records[eligible].AppliedAt = nil
	records[eligible+1].AppliedAt = nil
	records[eligible+1].Target.ArgoCreateState = model.ArgoCreateSent
	records[eligible+2].AppliedAt = nil
	records[eligible+2].RollbackSyncSentAt = &start
	records[eligible+3].StartedAt = nil
	if err := db.Create(&records).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewDeploymentRepository(db)
	cutoff := start.Add(2 * time.Minute)
	batch, err := repo.ListTrackableOverdue(ctx, cutoff)
	if err != nil || len(batch) != 50 {
		t.Fatalf("首批=%d，期望 50: %v", len(batch), err)
	}
	for i, row := range batch {
		if row.ID != records[i].ID || row.ReconcileCheckedAt != nil {
			t.Fatalf("首批位置 %d 未按最旧未检查记录排序: %s", i, row.ID)
		}
		if changed, err := repo.MarkReconcileChecked(ctx, row.ID, row.ReconcileCheckedAt); err != nil || !changed {
			t.Fatalf("首次领取 %s 失败: %v", row.ID, err)
		}
	}
	if changed, err := repo.MarkReconcileChecked(ctx, batch[0].ID, batch[0].ReconcileCheckedAt); err != nil || changed {
		t.Fatalf("上一轮快照不能重写领取: changed=%v err=%v", changed, err)
	}
	second, err := repo.ListTrackableOverdue(ctx, cutoff)
	if err != nil || len(second) != 50 || second[0].ID != records[50].ID || second[1].ID != records[51].ID {
		t.Fatalf("首批未收敛时，剩余未检查记录仍须优先进入下一批: len=%d err=%v", len(second), err)
	}
	for _, skipped := range records[eligible:] {
		if slices.ContainsFunc(second, func(r model.DeploymentRecord) bool { return r.ID == skipped.ID }) {
			t.Fatalf("未确认外部写入或未领取的部署不应进入对账: %s", skipped.ID)
		}
	}
}

func TestPublishDeploymentOnceConcurrentWithoutMergingApprovalSteps(t *testing.T) {
	db := repoTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, record := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	t.Cleanup(func() { _ = db.Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{}).Error })
	repo := NewPlatformEventRepository(db)
	const replicas = 12
	start, results := make(chan struct{}), make(chan error, replicas)
	var workers sync.WaitGroup
	for range replicas {
		workers.Go(func() {
			<-start
			results <- repo.PublishDeploymentOnce(ctx, model.TopicDeploymentSucceeded, record.ID, model.JSONValue{"status": model.DeploymentStatusSuccess})
		})
	}
	close(start)
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n, err := repo.CountByAggregate(ctx, model.TopicDeploymentSucceeded, model.AggregateDeployment, record.ID); err != nil || n != 1 {
		t.Fatalf("并发终态事件=%d，期望 1: %v", n, err)
	}
	for step := 1; step <= 2; step++ {
		if err := repo.Publish(ctx, model.TopicApprovalStepRequested, model.AggregateApproval, record.ID, model.JSONValue{"step": step}); err != nil {
			t.Fatal(err)
		}
	}
	var approvals []model.PlatformEvent
	if err := db.Where("aggregate_type = ? AND aggregate_id = ? AND topic = ?", model.AggregateApproval, record.ID, model.TopicApprovalStepRequested).
		Order("(payload->>'step')::int").Find(&approvals).Error; err != nil || len(approvals) != 2 || approvals[0].Payload["step"] != float64(1) || approvals[1].Payload["step"] != float64(2) {
		t.Fatalf("同一部署的两个独立审批步骤必须保留: len=%d err=%v", len(approvals), err)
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

// TestDeploymentAttachPipelineRunIDs：DAG 部署（幂等键 dag:<node_run_id>:<attempt>）
// 装配来源流水线运行 ID；人工部署与畸形键保持空值，查询失败降级不报错
func TestDeploymentAttachPipelineRunIDs(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{},
		&model.Pipeline{}, &model.PipelineNode{}, &model.PipelineRun{}, &model.PipelineRunNode{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	r := NewDeploymentRepository(db)

	app, _, _ := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	pipe := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "ut-job-" + time.Now().Format("150405.000000000"), Provider: "native"}
	if err := db.Create(pipe).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pipe.ID, Provider: "native", Status: "success", TriggeredBy: "ut"}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("创建流水线运行失败: %v", err)
	}
	nodeDef := &model.PipelineNode{PipelineID: pipe.ID, NodeName: "deploy-1", NodeType: "argocd_deploy"}
	if err := db.Create(nodeDef).Error; err != nil {
		t.Fatalf("创建节点定义失败: %v", err)
	}
	node := &model.PipelineRunNode{RunID: run.ID, NodeID: nodeDef.ID, NodeName: "deploy-1", NodeType: "argocd_deploy", Status: "success"}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("创建运行节点失败: %v", err)
	}

	dagKey := "dag:" + node.ID + ":0"
	_, _, dagRec := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", dagRec.ID).
		Update("idempotency_key", dagKey).Error; err != nil {
		t.Fatalf("写入幂等键失败: %v", err)
	}
	_, _, manualRec := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)

	items := []model.DeploymentRecord{
		{ID: dagRec.ID, IdempotencyKey: &dagKey},
		{ID: manualRec.ID},
		{ID: model.NewUUID(), IdempotencyKey: &[]string{"dag:malformed"}[0]},
	}
	r.AttachPipelineRunIDs(context.Background(), items)

	if items[0].PipelineRunID != run.ID {
		t.Fatalf("DAG 部署应装配来源运行 ID: 期望 %s 实际 %q", run.ID, items[0].PipelineRunID)
	}
	if items[1].PipelineRunID != "" || items[2].PipelineRunID != "" {
		t.Fatalf("人工部署/畸形键不应装配: %q %q", items[1].PipelineRunID, items[2].PipelineRunID)
	}
}

// 保留策略删终态部署记录时，审批链步骤行（approval_steps，无外键约束）
// 必须同批清理，否则成为永久孤儿堆积
func TestDeleteTerminalRecordsBeforeCleansApprovalSteps(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour)
	app, env, history := seedStateFixture(t, db, model.DeploymentStatusPendingApproval, &old, nil)
	// 夹具记录占用在途互斥唯一索引：先收敛为终态腾位
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", history.ID).
		Update("status", model.DeploymentStatusSuccess).Error; err != nil {
		t.Fatal(err)
	}
	deployments := NewDeploymentRepository(db)
	approvals := NewApprovalRepository(db)
	approvals.SetEventSink(NewPlatformEventRepository(db))
	record := &model.DeploymentRecord{ID: model.NewUUID(), ApplicationID: app.ID, EnvironmentID: env.ID,
		ImageTag: "v1", Status: model.DeploymentStatusPendingApproval, Operator: "ut", CreatedAt: old}
	if err := approvals.CreateWithDeploymentTx(ctx, record, func(r *model.DeploymentRecord) *model.DeploymentApproval {
		return &model.DeploymentApproval{DeploymentID: r.ID, Approvers: model.StringList{"rev"}, ExpiresAt: time.Now().Add(time.Hour)}
	}, app, env,
		model.ApprovalStep{StepOrder: 1, ApproverRoles: model.StringList{model.RoleAdmin}},
		model.ApprovalStep{StepOrder: 2, ApproverUserIDs: model.StringList{"alice"}}); err != nil {
		t.Fatalf("创建审批链部署失败: %v", err)
	}
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
		Update("status", model.DeploymentStatusSuccess).Error; err != nil {
		t.Fatal(err)
	}
	head, err := approvals.FindByDeploymentID(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("approval_id = ?", head.ID).Delete(&model.ApprovalStep{}).Error
		_ = db.Unscoped().Where("deployment_id = ?", record.ID).Delete(&model.DeploymentApproval{}).Error
		_ = db.Unscoped().Delete(&model.DeploymentRecord{}, "id = ?", record.ID).Error
	})

	n, err := deployments.DeleteTerminalRecordsBefore(ctx, time.Now().Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatalf("保留删除失败: %v", err)
	}
	if n == 0 {
		t.Fatal("终态记录应被删除")
	}
	var steps int64
	if err := db.Model(&model.ApprovalStep{}).Where("approval_id = ?", head.ID).Count(&steps).Error; err != nil {
		t.Fatal(err)
	}
	if steps != 0 {
		t.Fatalf("审批链步骤行应同批清理，残留 %d 行", steps)
	}
	var heads int64
	if err := db.Unscoped().Model(&model.DeploymentApproval{}).Where("id = ?", head.ID).Count(&heads).Error; err != nil {
		t.Fatal(err)
	}
	if heads != 0 {
		t.Fatal("审批单应同批删除")
	}
}

// 审批「已通过」Tab：部署审批通过后会立即流转 pending→running→success，
// 按 ApprovalStatus="approved" 筛选必须能查到已执行完成的部署，且非成员审批人可见自己参与审批的历史。
func TestDeploymentListFilterByApprovalStatus(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.DeploymentRecord{}, &model.DeploymentApproval{}, &model.ApplicationMember{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	ctx := context.Background()
	r := NewDeploymentRepository(db)

	app, env, rec := seedStateFixture(t, db, model.DeploymentStatusSuccess, nil, nil)
	approvedBy := "approver-bob"
	approval := &model.DeploymentApproval{
		DeploymentID: rec.ID,
		Status:       model.ApprovalStatusApproved,
		Approvers:    model.StringList{"approver-bob"},
		ApprovedBy:   &approvedBy,
		ExpiresAt:    time.Now().Add(time.Hour),
	}
	if err := db.Create(approval).Error; err != nil {
		t.Fatalf("创建审批单失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("id = ?", approval.ID).Delete(&model.DeploymentApproval{}).Error
	})

	// 1. 管理员按 ApprovalStatus="approved" 查询能命中 status=success 的已通过记录
	res, err := r.List(ctx, DeploymentListFilter{
		ApplicationID:  app.ID,
		EnvironmentID:  env.ID,
		ApprovalStatus: model.ApprovalStatusApproved,
		MemberIsAdmin:  true,
		Page:           1,
		PageSize:       20,
	})
	if err != nil {
		t.Fatalf("按 approval_status 列表查询失败: %v", err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].ID != rec.ID {
		t.Fatalf("应命中已通过且执行成功的部署记录，实际 total=%d items=%d", res.Total, len(res.Items))
	}

	// 2. 非成员但为审批人的用户也能看到自己通过的审批历史
	approverRes, err := r.List(ctx, DeploymentListFilter{
		ApplicationID:    app.ID,
		ApprovalStatus:   model.ApprovalStatusApproved,
		MemberUserID:     model.NewUUID(),
		MemberIsAdmin:    false,
		ApproverUsername: "approver-bob",
		ApproverRole:     "ops",
		Page:             1,
		PageSize:         20,
	})
	if err != nil {
		t.Fatalf("审批人查已通过历史失败: %v", err)
	}
	if approverRes.Total != 1 {
		t.Fatalf("非成员审批人应能看到自己通过的历史记录，实际 total=%d", approverRes.Total)
	}

	// 3. 无关非成员用户看不到该记录
	strangerRes, err := r.List(ctx, DeploymentListFilter{
		ApplicationID:    app.ID,
		ApprovalStatus:   model.ApprovalStatusApproved,
		MemberUserID:     model.NewUUID(),
		MemberIsAdmin:    false,
		ApproverUsername: "stranger",
		ApproverRole:     "developer",
		Page:             1,
		PageSize:         20,
	})
	if err != nil {
		t.Fatalf("陌生用户查询失败: %v", err)
	}
	if strangerRes.Total != 0 {
		t.Fatalf("陌生非成员不应看到他方审批历史，实际 total=%d", strangerRes.Total)
	}
}
