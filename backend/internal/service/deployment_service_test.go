package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"gorm.io/gorm"
)

// TestSyncDeploymentRejectsNonInFlightStatuses 状态机准入：
// 仅在途（pending/running）与 approved（审批已通过待执行）允许手动同步；
// rejected / pending_approval（未获执行授权，同步即绕过审批流）与
// 终态（success/failed/rollback）一律拒绝，且拦截不得触达 ArgoCD
func TestSyncDeploymentRejectsNonInFlightStatuses(t *testing.T) {
	db := testServiceDB(t)
	deployRepo := repository.NewDeploymentRepository(db)

	argoCalls := 0
	svc := NewDeploymentService(nil,
		repository.NewEnvironmentRepository(db),
		deployRepo,
		func(env *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	user := middleware.CurrentUser{ID: "00000000-0000-0000-0000-00000000f003", Username: "sync-user", Role: model.RoleAdmin}
	blocked := []string{
		model.DeploymentStatusRejected,
		model.DeploymentStatusPendingApproval,
		model.DeploymentStatusSuccess,
		model.DeploymentStatusFailed,
		model.DeploymentStatusRollback,
	}
	for _, status := range blocked {
		record := seedDeploymentFixture(t, db, status, "sync-user", "", nil)

		updated, err := svc.SyncDeployment(context.Background(), record.ID, user)
		if updated != nil {
			t.Fatalf("%s 状态同步应被拒绝，实际返回记录", status)
		}
		var appErr *errx.AppError
		if !errors.As(err, &appErr) {
			t.Fatalf("%s 状态期望 errx.AppError，实际 %T: %v", status, err, err)
		}
		if appErr.HTTPStatus != 409 {
			t.Fatalf("%s 状态应拒绝同步（409），实际 HTTP %d", status, appErr.HTTPStatus)
		}
	}
	if argoCalls != 0 {
		t.Fatalf("状态拦截应发生在 ArgoCD 调用之前，实际已调用 %d 次", argoCalls)
	}
}

// TestSyncDeploymentAllowsPending 在途记录（pending）不被新拦截误伤：
// 同步走通 ArgoCD 并将记录推进为 running
func TestSyncDeploymentAllowsPending(t *testing.T) {
	db := testServiceDB(t)
	argo := startFakeArgoCDInstantSuccess(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending,
		"sync-user", argo.URL, nil)

	svc := NewDeploymentService(repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory, nil, nil, time.Hour)

	user := middleware.CurrentUser{ID: "00000000-0000-0000-0000-00000000f003", Username: "sync-user", Role: model.RoleAdmin}
	updated, err := svc.SyncDeployment(context.Background(), record.ID, user)
	if err != nil {
		t.Fatalf("在途记录应允许同步，实际: %v", err)
	}
	if updated.Status != model.DeploymentStatusRunning {
		t.Fatalf("同步后记录应为 running，实际 %s", updated.Status)
	}
	stored, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("查询部署记录失败: %v", err)
	}
	if stored.Status != model.DeploymentStatusRunning {
		t.Fatalf("库中记录应为 running，实际 %s", stored.Status)
	}

	// 收尾：取消轮询 goroutine 并等待退出，避免污染后续用例
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc.DrainPollers(ctx)
}

// TestExecuteDeploymentSkipsConvergedRecord 执行前复核（排队窗口防误执行）：
// 记录在排队等待期间已脱离 pending（如 Webhook 携带外部 sync 旧终态误收敛）时，
// 获得执行槽位后放弃执行——不触达 ArgoCD、不写 started_at，防止终态记录被二次执行
func TestExecuteDeploymentSkipsConvergedRecord(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	// 模拟排队窗口内记录被误收敛为终态：status=success（started_at 仍为空）
	record := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-recheck", "", nil)
	app, err := repository.NewApplicationRepository(db).FindByID(ctx, record.ApplicationID)
	if err != nil {
		t.Fatalf("加载应用失败: %v", err)
	}
	env, err := repository.NewEnvironmentRepository(db).FindByID(ctx, record.EnvironmentID)
	if err != nil {
		t.Fatalf("加载环境失败: %v", err)
	}
	argoCalls := 0
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		func(_ *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	err = svc.executeDeployment(ctx, record.ID, app, env, argocd.ApplicationSpec{Name: record.ArgoCDApplicationName})
	if err != nil {
		t.Fatalf("复核放弃执行应静默返回，实际: %v", err)
	}
	if argoCalls != 0 {
		t.Fatalf("放弃执行不应触达 ArgoCD，实际构造 client %d 次", argoCalls)
	}
	var after model.DeploymentRecord
	if err := db.First(&after, "id = ?", record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.DeploymentStatusSuccess {
		t.Fatalf("终态记录不应被改写，实际 %s", after.Status)
	}
	if after.StartedAt != nil {
		t.Fatalf("放弃执行不应写 started_at，实际 %v", after.StartedAt)
	}
}

// TestExecuteDeploymentAbortsWhenConditionWriteMisses TOCTOU 条件写兜底（第二道防线）：
// FindByID 复核通过（status=pending）但复核后记录已脱离可执行态时，
// UpdateStartedAtIfPending 按 status='pending' AND started_at IS NULL 条件写
// 命中 0 行 → 放弃执行，不触达 ArgoCD、不 finish、不写 started_at。
// repo 层前置断言：终态记录（Webhook 竞态窗口的收敛结果）条件写必返回 0 行
func TestExecuteDeploymentAbortsWhenConditionWriteMisses(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	repo := repository.NewDeploymentRepository(db)

	// 终态记录（模拟复核通过后、ArgoCD 写入前 Webhook 误收敛）：条件写命中 0 行
	converged := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-ifpending", "", nil)
	started, err := repo.UpdateStartedAtIfPending(ctx, converged.ID, time.Now())
	if err != nil {
		t.Fatalf("终态记录条件写不应报错: %v", err)
	}
	if started {
		t.Fatal("终态记录条件写应命中 0 行（返回 false）")
	}

	// 主用例：status=pending 但 started_at 已被并发路径写入（复核与条件写之间的
	// 竞态窗口产物）——复核放行、条件写 0 行，executeDeployment 放弃执行
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-ifpending", "", nil)
	if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).
		Update("started_at", time.Now()).Error; err != nil {
		t.Fatalf("预置并发窗口 started_at 失败: %v", err)
	}
	started, err = repo.UpdateStartedAtIfPending(ctx, record.ID, time.Now())
	if err != nil {
		t.Fatalf("started_at 已写记录条件写不应报错: %v", err)
	}
	if started {
		t.Fatal("started_at 已写记录条件写应命中 0 行（返回 false）")
	}

	app, err := repository.NewApplicationRepository(db).FindByID(ctx, record.ApplicationID)
	if err != nil {
		t.Fatalf("加载应用失败: %v", err)
	}
	env, err := repository.NewEnvironmentRepository(db).FindByID(ctx, record.EnvironmentID)
	if err != nil {
		t.Fatalf("加载环境失败: %v", err)
	}
	argoCalls := 0
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repo,
		func(_ *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	err = svc.executeDeployment(ctx, record.ID, app, env, argocd.ApplicationSpec{Name: record.ArgoCDApplicationName})
	if err != nil {
		t.Fatalf("条件写未命中应静默放弃执行，实际: %v", err)
	}
	if argoCalls != 0 {
		t.Fatalf("条件写未命中放弃执行不应触达 ArgoCD，实际构造 client %d 次", argoCalls)
	}
	var after model.DeploymentRecord
	if err := db.First(&after, "id = ?", record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.DeploymentStatusPending {
		t.Fatalf("放弃执行不应改写状态，实际 %s", after.Status)
	}
}

// TestSyncDeploymentPublishesCreatedEvent 手动同步成功发起 ArgoCD 写入后
// 与受理路径同构发布 deployment.created：多副本非 leader 副本 startPolling
// 被 gate 拦截，轮询由 leader 消费该事件拉起，记录不悬挂
func TestSyncDeploymentPublishesCreatedEvent(t *testing.T) {
	db := testServiceDB(t)
	argo := startFakeArgoCDInstantSuccess(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending,
		"sync-user", argo.URL, nil)
	db.Unscoped().Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})

	svc := NewDeploymentService(repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory, nil, repository.NewPlatformEventRepository(db), time.Hour)

	user := middleware.CurrentUser{ID: "00000000-0000-0000-0000-00000000f003", Username: "sync-user", Role: model.RoleAdmin}
	updated, err := svc.SyncDeployment(context.Background(), record.ID, user)
	if err != nil {
		t.Fatalf("在途记录应允许同步，实际: %v", err)
	}
	if updated.Status != model.DeploymentStatusRunning {
		t.Fatalf("同步后记录应为 running，实际 %s", updated.Status)
	}

	var evt model.PlatformEvent
	if err := db.Where("topic = ? AND aggregate_id = ?", model.TopicDeploymentCreated, record.ID).
		First(&evt).Error; err != nil {
		t.Fatal("手动同步成功后应发布 deployment.created 事件")
	}
	if evt.Payload["status"] != model.DeploymentStatusRunning {
		t.Fatalf("created 事件 payload status 应为 running: %v", evt.Payload)
	}
	if evt.Payload["deployment_id"] != record.ID {
		t.Fatalf("created 事件 payload deployment_id 不正确: %v", evt.Payload)
	}

	// 收尾：取消轮询 goroutine 并清理事件，避免污染共享测试库
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc.DrainPollers(ctx)
	db.Unscoped().Where("aggregate_id = ?", record.ID).Delete(&model.PlatformEvent{})
}

// markAppTakeover takeover 化 seedDeploymentFixture 建出的应用：写入 registered 绑定
func markAppTakeover(t *testing.T, db *gorm.DB, appID string, envID string) {
	t.Helper()
	var app model.Application
	if err := db.First(&app, "id = ?", appID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	binding := model.TakeoverBinding{Status: "registered", EnvironmentID: envID, Namespace: "ns-ut", ArgoCDApplication: app.Name + "-env-ut"}
	if err := db.Model(&app).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatalf("写入接管绑定失败: %v", err)
	}
}

func TestRollbackRejectsLegacyTakeoverRecord(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-takeover", "", nil)
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.RollbackDeployment(context.Background(), record.ID,
		RollbackInput{Reason: "ut"}, middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("旧部署记录不能用于接管应用回滚(409),实际: %v", err)
	}
}

func TestSyncRejectsLegacyTakeoverRecord(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-takeover", "", nil)
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.SyncDeployment(context.Background(), record.ID,
		middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("旧部署记录不能用于接管应用同步(409),实际: %v", err)
	}
}

func TestExecuteApprovedRejectsLegacyTakeoverRecord(t *testing.T) {
	db := testServiceDB(t)
	record := seedDeploymentFixture(t, db, model.DeploymentStatusApproved, "ut-takeover", "", model.StringList{"ut-approver"})
	markAppTakeover(t, db, record.ApplicationID, record.EnvironmentID)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	_, err := svc.ExecuteApprovedDeployment(context.Background(), record.ID)
	if err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("旧部署记录不能用于接管应用审批执行(409),实际: %v", err)
	}
	var after model.DeploymentRecord
	if err := db.First(&after, "id = ?", record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Status != model.DeploymentStatusFailed {
		t.Fatalf("拒绝后记录应收敛为 failed,实际: %s", after.Status)
	}
}

func TestWithEnvKubeconfigNamespaceFromRecord(t *testing.T) {
	db := testServiceDB(t)
	// 新记录:namespace 已落库
	record := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-ns", "", nil)
	if err := db.Model(record).Update("namespace", "custom-ns").Error; err != nil {
		t.Fatal(err)
	}
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)

	var got string
	_, err := svc.withEnvKubeconfig(context.Background(), record.ID, func(_ []byte, ns string) (any, error) {
		got = ns
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "custom-ns" {
		t.Fatalf("应读记录 namespace,实际: %q", got)
	}

	// 旧记录:namespace 为空,回退应用名
	if err := db.Model(record).Update("namespace", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Preload("Application").First(record, "id = ?", record.ID).Error; err != nil {
		t.Fatal(err)
	}
	_, err = svc.withEnvKubeconfig(context.Background(), record.ID, func(_ []byte, ns string) (any, error) {
		got = ns
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != record.Application.Name {
		t.Fatalf("旧记录应回退应用名 %q,实际: %q", record.Application.Name, got)
	}
}

func TestDeploymentNamespaceHelper(t *testing.T) {
	app := &model.Application{Name: "order-service"}
	if got := deploymentNamespace(&model.DeploymentRecord{Namespace: "legacy-ns"}, app); got != "legacy-ns" {
		t.Fatalf("记录值优先,实际: %q", got)
	}
	if got := deploymentNamespace(&model.DeploymentRecord{}, app); got != "order-service" {
		t.Fatalf("空记录回退应用名,实际: %q", got)
	}
	app.Takeover = &model.TakeoverBinding{Status: "registered", EnvironmentID: "bound-env", ArgoCDApplication: "bound-argo", Namespace: "shared-ns"}
	record := &model.DeploymentRecord{EnvironmentID: "bound-env", ArgoCDApplicationName: "bound-argo", Namespace: app.Name}
	if got := deploymentNamespace(record, app); got != "shared-ns" {
		t.Fatalf("接管历史记录应使用绑定命名空间,实际: %q", got)
	}
	record.EnvironmentID = "other-env"
	if got := deploymentNamespace(record, app); got != app.Name {
		t.Fatalf("其他环境的记录不能套用接管绑定,实际: %q", got)
	}
}

// TestFailStaleActiveDeployments 在途部署清理（第二步 C）：
// 超过阈值的 pending/running/approved 强制收敛 failed 并发终态事件；
// 最近的在途记录、终态记录、pending_approval（审批流自有超时链路）不受影响
func TestFailStaleActiveDeployments(t *testing.T) {
	db := testServiceDB(t)
	eventRepo := repository.NewPlatformEventRepository(db)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, eventRepo, time.Hour)
	ctx := context.Background()

	// 回写记录时间为 age 之前（UpdateColumn 绕过 hooks，不触碰 updated_at）
	ageRecord := func(t *testing.T, record *model.DeploymentRecord, age time.Duration, started bool) {
		t.Helper()
		past := time.Now().Add(-age)
		updates := map[string]any{"created_at": past}
		if started {
			updates["started_at"] = past
		}
		if err := db.Model(&model.DeploymentRecord{}).Where("id = ?", record.ID).UpdateColumns(updates).Error; err != nil {
			t.Fatalf("回写记录时间失败: %v", err)
		}
	}
	cleanupEvents := func(t *testing.T, deploymentID string) {
		t.Helper()
		t.Cleanup(func() {
			db.Unscoped().Where("aggregate_id = ?", deploymentID).Delete(&model.PlatformEvent{})
		})
	}

	// 超期 7 天的在途三条（覆盖三种目标状态；pending 无 started_at，验证 COALESCE 兜底）
	stalePending := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-stale", "", nil)
	ageRecord(t, stalePending, 8*24*time.Hour, false)
	staleRunning := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "ut-stale", "", nil)
	ageRecord(t, staleRunning, 8*24*time.Hour, true)
	staleApproved := seedDeploymentFixture(t, db, model.DeploymentStatusApproved, "ut-stale", "", nil)
	ageRecord(t, staleApproved, 8*24*time.Hour, false)
	cleanupEvents(t, stalePending.ID)
	cleanupEvents(t, staleRunning.ID)
	cleanupEvents(t, staleApproved.ID)

	// 最近在途（不受影响）
	recentPending := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-stale", "", nil)

	// 超期终态（不受影响）
	oldSuccess := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-stale", "", nil)
	ageRecord(t, oldSuccess, 8*24*time.Hour, true)

	// 超期 pending_approval（审批流由 AutoExpire 按审批时限收敛，不在本清理范围）
	oldPendingApproval := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval, "ut-stale", "", model.StringList{"ut-approver"})
	ageRecord(t, oldPendingApproval, 8*24*time.Hour, false)

	converged, err := svc.FailStaleActiveDeployments(ctx, 7*24*time.Hour)
	if err != nil {
		t.Fatalf("在途清理失败: %v", err)
	}
	if converged != 3 {
		t.Fatalf("应收敛 3 条超期在途记录,实际: %d", converged)
	}

	statusOf := func(t *testing.T, id string) model.DeploymentRecord {
		t.Helper()
		var rec model.DeploymentRecord
		if err := db.Where("id = ?", id).First(&rec).Error; err != nil {
			t.Fatalf("查询部署记录失败: %v", err)
		}
		return rec
	}
	for _, id := range []string{stalePending.ID, staleRunning.ID, staleApproved.ID} {
		rec := statusOf(t, id)
		if rec.Status != model.DeploymentStatusFailed {
			t.Fatalf("超期记录 %s 应为 failed,实际: %s", id, rec.Status)
		}
		if rec.FinishedAt == nil {
			t.Fatalf("超期记录 %s 应落 finished_at", id)
		}
		var events int64
		if err := db.Model(&model.PlatformEvent{}).
			Where("aggregate_id = ? AND topic = ?", id, model.TopicDeploymentFailed).
			Count(&events).Error; err != nil {
			t.Fatal(err)
		}
		if events != 1 {
			t.Fatalf("超期记录 %s 应发布 1 条 deployment.failed 事件,实际: %d", id, events)
		}
	}

	if rec := statusOf(t, recentPending.ID); rec.Status != model.DeploymentStatusPending {
		t.Fatalf("最近在途记录不应被清理,实际: %s", rec.Status)
	}
	if rec := statusOf(t, oldSuccess.ID); rec.Status != model.DeploymentStatusSuccess {
		t.Fatalf("终态记录不应被清理,实际: %s", rec.Status)
	}
	if rec := statusOf(t, oldPendingApproval.ID); rec.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("pending_approval 不在清理范围,实际: %s", rec.Status)
	}

	// 阈值 <=0 视为配置关闭，直接空转
	n, err := svc.FailStaleActiveDeployments(ctx, 0)
	if err != nil || n != 0 {
		t.Fatalf("阈值 0 应关闭清理,实际: n=%d err=%v", n, err)
	}
}

// TestCancelDeployment 取消在途部署：
// pending_approval → rejected（释放 app+env 在途互斥）；终态记录拒绝取消（409）
func TestCancelDeployment(t *testing.T) {
	db := testServiceDB(t)
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)
	ctx := context.Background()

	// pending_approval → rejected
	record := seedDeploymentFixture(t, db, model.DeploymentStatusPendingApproval, "ut-cancel", "", model.StringList{"ut-approver"})
	got, err := svc.CancelDeployment(ctx, record.ID, middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("待审批部署应可取消,实际: %v", err)
	}
	if got.Status != model.DeploymentStatusRejected {
		t.Fatalf("取消后应为 rejected,实际: %s", got.Status)
	}

	// 审批单本身不删（孤儿清理兜底），仅状态收敛
	var approvals int64
	if err := db.Model(&model.DeploymentApproval{}).Where("deployment_id = ?", record.ID).Count(&approvals).Error; err != nil {
		t.Fatal(err)
	}
	if approvals != 1 {
		t.Fatalf("取消后审批单应保留,实际: %d", approvals)
	}

	// approved → failed：终态落 finished_at（耗时统计依据，与 failApprovalExecution 对齐）
	approved := seedDeploymentFixture(t, db, model.DeploymentStatusApproved, "ut-cancel", "", model.StringList{"ut-approver"})
	gotApproved, err := svc.CancelDeployment(ctx, approved.ID, middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin})
	if err != nil {
		t.Fatalf("已批准部署应可取消,实际: %v", err)
	}
	if gotApproved.Status != model.DeploymentStatusFailed {
		t.Fatalf("取消已批准部署后应为 failed,实际: %s", gotApproved.Status)
	}
	if gotApproved.FinishedAt == nil {
		t.Fatalf("取消已批准部署后应落 finished_at")
	}

	// 终态拒绝
	done := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-cancel", "", nil)
	if _, err := svc.CancelDeployment(ctx, done.ID, middleware.CurrentUser{Username: "ut", Role: model.RoleAdmin}); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("终态部署应拒绝取消(409),实际: %v", err)
	}
}

// TestStartPollingGate 轮询准入 gate（D8 轮询收敛 leader 单点）：
// gate 返回 false（多副本非 leader 副本）不本地拉起轮询，且拦截先于
// ArgoCD client 构造；gate 返回 true（leader）或未装配（单实例）照常拉起
func TestStartPollingGate(t *testing.T) {
	db := testServiceDB(t)
	envRepo := repository.NewEnvironmentRepository(db)
	argoCalls := 0
	newSvc := func() *DeploymentService {
		return NewDeploymentService(nil, envRepo,
			repository.NewDeploymentRepository(db),
			func(env *model.Environment) *argocd.Client {
				argoCalls++
				return nil
			},
			nil, nil, time.Hour)
	}
	drain := func(svc *DeploymentService) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		svc.DrainPollers(ctx)
	}

	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-gate", "", nil)
	env, err := envRepo.FindByID(context.Background(), record.EnvironmentID)
	if err != nil {
		t.Fatalf("加载环境失败: %v", err)
	}

	// gate=false：非 leader 副本，不拉起、不构造 ArgoCD client
	blocked := newSvc()
	blocked.SetPollingGate(func() bool { return false })
	blocked.startPolling(record.ID, record.ArgoCDApplicationName, env)
	if got := blocked.pollers.ActiveCount(); got != 0 {
		t.Fatalf("gate=false 不应拉起轮询，实际在途 %d", got)
	}
	if argoCalls != 0 {
		t.Fatalf("gate 拦截应先于 ArgoCD client 构造，实际已构造 %d 次", argoCalls)
	}

	// gate=true：leader，正常拉起
	leader := newSvc()
	leader.SetPollingGate(func() bool { return true })
	leader.startPolling(record.ID, record.ArgoCDApplicationName, env)
	if got := leader.pollers.ActiveCount(); got != 1 {
		t.Fatalf("gate=true 应拉起轮询，实际在途 %d", got)
	}
	drain(leader)

	// 未装配 gate：单实例行为不变
	solo := newSvc()
	solo.startPolling(record.ID, record.ArgoCDApplicationName, env)
	if got := solo.pollers.ActiveCount(); got != 1 {
		t.Fatalf("未装配 gate 应保持本地轮询现状，实际在途 %d", got)
	}
	drain(solo)
}

// TestEnsurePollingIdempotent EnsurePolling 幂等（leader 事件订阅入口）：
// 同一记录重复拉起仅存活一个轮询；在途守卫使命中时不再重启（ArgoCD client
// 不重复构造——替换式重启会重置超时窗口与轮询节拍，属于可观测副作用）
func TestEnsurePollingIdempotent(t *testing.T) {
	db := testServiceDB(t)
	envRepo := repository.NewEnvironmentRepository(db)
	argoCalls := 0
	svc := NewDeploymentService(nil, envRepo,
		repository.NewDeploymentRepository(db),
		func(env *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	record := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-ensure", "", nil)
	ctx := context.Background()

	if err := svc.EnsurePolling(ctx, record.ID); err != nil {
		t.Fatalf("EnsurePolling 应成功，实际: %v", err)
	}
	if got := svc.pollers.ActiveCount(); got != 1 {
		t.Fatalf("首次 EnsurePolling 后应在途 1 个轮询，实际 %d", got)
	}
	if !svc.pollers.Running(record.ID) {
		t.Fatalf("轮询应按记录 ID 在途")
	}

	if err := svc.EnsurePolling(ctx, record.ID); err != nil {
		t.Fatalf("重复 EnsurePolling 应幂等成功，实际: %v", err)
	}
	if got := svc.pollers.ActiveCount(); got != 1 {
		t.Fatalf("重复 EnsurePolling 后仍应在途 1 个轮询，实际 %d", got)
	}
	if argoCalls != 1 {
		t.Fatalf("在途守卫应跳过重启，ArgoCD client 应仅构造 1 次，实际 %d", argoCalls)
	}

	ctx2, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc.DrainPollers(ctx2)
}

// TestCreateDeploymentWarnsOnRecreatedEnvironment 同集群同名环境软删重建检测：
// 旧环境软删后同名重建，新旧记录 argoName/path 完全相同，检测应命中；
// 环境名不同/集群 URL 不同/argoName 不同均不命中
func TestCreateDeploymentWarnsOnRecreatedEnvironment(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db), DefaultArgoCDClientFactory, nil, nil, time.Hour)

	fixtureSeq++
	app := &model.Application{
		Name:      fmt.Sprintf("ut-app-%d", fixtureSeq),
		GitRepo:   "https://git.example.com/team/ut-app.git",
		CreatedBy: "ut-recreated",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})

	envName := fmt.Sprintf("ut-env-%d", fixtureSeq)
	clusterURL := "https://k8s-recreated.example.com:6443"
	argoName := ArgoCDApplicationName(app.Name, envName)

	// 旧环境 + 历史部署记录，随后软删旧环境
	oldEnv := &model.Environment{
		Name:          envName,
		K8sClusterURL: clusterURL,
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     "https://argocd.example.com",
		ArgoCDToken:   "fake-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := db.Create(oldEnv).Error; err != nil {
		t.Fatalf("创建旧环境失败: %v", err)
	}
	oldPath := "k8s/" + envName
	oldRecord := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         oldEnv.ID,
		ImageTag:              "v0.0.1",
		Status:                model.DeploymentStatusSuccess,
		Operator:              "ut-recreated",
		ArgoCDApplicationName: argoName,
		Path:                  &oldPath,
	}
	if err := db.Create(oldRecord).Error; err != nil {
		t.Fatalf("创建历史部署记录失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", oldRecord.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", oldEnv.ID).Delete(&model.Environment{})
	})
	if err := db.Delete(oldEnv).Error; err != nil {
		t.Fatalf("软删旧环境失败: %v", err)
	}

	// 同名环境重建（同集群 URL），历史记录应命中检测
	recreated := &model.Environment{
		Name:          envName,
		K8sClusterURL: clusterURL,
		K8sKubeconfig: "fake-kubeconfig",
		ArgoCDURL:     "https://argocd.example.com",
		ArgoCDToken:   "fake-token",
		RegistryURL:   "registry.example.com/team",
		IsActive:      true,
	}
	if err := db.Create(recreated).Error; err != nil {
		t.Fatalf("重建环境失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", recreated.ID).Delete(&model.Environment{})
	})

	hit, err := svc.recreatedEnvHistoryExists(ctx, recreated, argoName)
	if err != nil {
		t.Fatalf("检测失败: %v", err)
	}
	if !hit {
		t.Fatalf("同名软删重建应命中检测，实际未命中")
	}

	// 反例：环境名不同 / 集群 URL 不同 / argoName 不同 → 不命中
	otherName := *recreated
	otherName.Name = envName + "-other"
	if hit, err := svc.recreatedEnvHistoryExists(ctx, &otherName, argoName); err != nil || hit {
		t.Fatalf("环境名不同不应命中, hit=%v err=%v", hit, err)
	}
	otherCluster := *recreated
	otherCluster.K8sClusterURL = clusterURL + "-x"
	if hit, err := svc.recreatedEnvHistoryExists(ctx, &otherCluster, argoName); err != nil || hit {
		t.Fatalf("集群 URL 不同不应命中, hit=%v err=%v", hit, err)
	}
	if hit, err := svc.recreatedEnvHistoryExists(ctx, recreated, argoName+"-x"); err != nil || hit {
		t.Fatalf("argoName 不同不应命中, hit=%v err=%v", hit, err)
	}
}
