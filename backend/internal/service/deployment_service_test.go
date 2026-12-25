package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	argo, keeper := newFakeArgoWriter(t, "v2", "Progressing", "OutOfSync")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "v2", true), true)
	if err := db.Model(record).Update("status", model.DeploymentStatusPending).Error; err != nil {
		t.Fatal(err)
	}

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

func TestSyncDeploymentRejectsUnconfirmedOrChangedTarget(t *testing.T) {
	db := testServiceDB(t)
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
	for _, name := range []string{"missing-confirmation", "missing-uid", "object-replaced", "unexpected-tag", "finished-during-read", "environment-changed-during-read"} {
		t.Run(name, func(t *testing.T) {
			argo, keeper := newFakeArgoWriter(t, "v2", "Progressing", "OutOfSync")
			record := seedStartedFixture(t, db, argo.URL)
			uid := keeper.seedDeployment(t, db, record, "v2", true)
			if name == "missing-uid" {
				uid = ""
			}
			pinExistingDeploymentFixture(t, db, record, uid, name != "missing-confirmation")
			keeper.mu.Lock()
			switch name {
			case "object-replaced":
				keeper.apps[record.ArgoCDApplicationName]["metadata"].(map[string]any)["uid"] = "different-fixture-uid"
			case "finished-during-read", "environment-changed-during-read":
				keeper.beforeGet = func() {
					var err error
					if name == "finished-during-read" {
						err = db.Model(record).UpdateColumn("status", model.DeploymentStatusSuccess).Error
					} else {
						err = db.Model(&model.Environment{}).Where("id = ?", record.EnvironmentID).UpdateColumn("is_active", false).Error
					}
					if err != nil {
						t.Errorf("更新隔离测试记录失败: %v", err)
					}
				}
			}
			keeper.mu.Unlock()
			if name == "unexpected-tag" {
				keeper.setImageTag(t, record.ArgoCDApplicationName, "v3")
			}
			svc := newPollingTestService(t, db, nil)
			t.Cleanup(func() { svc.DrainPollers(context.Background()) })
			if result, err := svc.SyncDeployment(context.Background(), record.ID, user); err == nil || result != nil {
				t.Fatalf("不应同步: result=%v err=%v", result != nil, err)
			}
			if keeper.syncCount() != 0 {
				t.Fatal("拒绝的同步不能发送 ArgoCD POST")
			}
			if name == "finished-during-read" && recordStatus(t, db, record.ID) != model.DeploymentStatusSuccess {
				t.Fatal("同步不能覆盖已收敛的状态")
			}
		})
	}
}

func TestSyncDeploymentSingleWriterAcrossReplicas(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v2", "Progressing", "OutOfSync")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "v2", true), true)
	a, b := newPollingTestService(t, db, nil), newPollingTestService(t, db, nil)
	t.Cleanup(func() {
		a.DrainPollers(context.Background())
		b.DrainPollers(context.Background())
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, proceed := make(chan struct{}), make(chan struct{})
	keeper.mu.Lock()
	keeper.beforeGet = func() {
		close(entered)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}
	keeper.mu.Unlock()
	user := middleware.CurrentUser{Username: "admin", Role: model.RoleAdmin}
	first := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := a.SyncDeployment(ctx, record.ID, user)
		first <- err
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("首个副本未到达目标回查")
	}
	var denied *errx.AppError
	if _, err := b.SyncDeployment(ctx, record.ID, user); !errors.As(err, &denied) || denied.HTTPStatus != 409 {
		t.Fatalf("第二个副本应被领取互斥拒绝: %v", err)
	}
	if keeper.syncCount() != 0 {
		t.Fatal("另一个副本在领取持有期间发送了同步")
	}
	close(proceed)
	if err := <-first; err != nil {
		t.Fatalf("首个副本同步失败: %v", err)
	}
	if keeper.syncCount() != 1 {
		t.Fatalf("同步应仅发送一次，实际 %d", keeper.syncCount())
	}
}

// TestExecuteDeploymentSkipsConvergedRecord 执行前复核（排队窗口防误执行）：
// 记录在排队等待期间已脱离 pending（如 Webhook 携带外部 sync 旧终态误收敛）时，
// 获得执行槽位后放弃执行——不触达 ArgoCD、不写 started_at，防止终态记录被二次执行
func TestExecuteDeploymentSkipsConvergedRecord(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	// 模拟排队窗口内记录被误收敛为终态：status=success（started_at 仍为空）
	record := seedDeploymentFixture(t, db, model.DeploymentStatusSuccess, "ut-recheck", "", nil)
	argoCalls := 0
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		func(_ *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	if err := svc.executeDeployment(ctx, record.ID); err != nil {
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

	argoCalls := 0
	svc := NewDeploymentService(repository.NewApplicationRepository(db), repository.NewEnvironmentRepository(db),
		repo,
		func(_ *model.Environment) *argocd.Client {
			argoCalls++
			return nil
		},
		nil, nil, time.Hour)

	if err := svc.executeDeployment(ctx, record.ID); err != nil {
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
// 手动同步发布独立 deployment.synced 事件：同一记录的 created 已存在，
// PublishDeploymentOnce 按 (topic, aggregate) 去重会吞掉重复 created，
// 多副本非 leader 副本必须用独立主题才能唤醒 leader 轮询
func TestSyncDeploymentPublishesCreatedEvent(t *testing.T) {
	db := testServiceDB(t)
	argo, keeper := newFakeArgoWriter(t, "v2", "Progressing", "OutOfSync")
	record := seedStartedFixture(t, db, argo.URL)
	pinExistingDeploymentFixture(t, db, record, keeper.seedDeployment(t, db, record, "v2", true), true)
	if err := db.Model(record).Update("status", model.DeploymentStatusPending).Error; err != nil {
		t.Fatal(err)
	}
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
	if err := db.Where("topic = ? AND aggregate_id = ?", model.TopicDeploymentSynced, record.ID).
		First(&evt).Error; err != nil {
		t.Fatal("手动同步成功后应发布 deployment.synced 事件（created 已被 Once 去重占用）")
	}
	if evt.Payload["status"] != model.DeploymentStatusRunning {
		t.Fatalf("synced 事件 payload status 应为 running: %v", evt.Payload)
	}
	if evt.Payload["deployment_id"] != record.ID {
		t.Fatalf("synced 事件 payload deployment_id 不正确: %v", evt.Payload)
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
	_, err := svc.withEnvKubeconfig(context.Background(), record.ID, func(_ *model.Environment, _ []byte, ns string, _ string, _ *model.Application) (any, error) {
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
	_, err = svc.withEnvKubeconfig(context.Background(), record.ID, func(_ *model.Environment, _ []byte, ns string, _ string, _ *model.Application) (any, error) {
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

	// 毕业后 takeover 清空：误存应用名的旧记录按毕业 GitOps 绑定解析
	app.Takeover = nil
	app.GitOps = &model.GitOpsBinding{EnvironmentID: "bound-env", Namespace: "shared-ns"}
	record.EnvironmentID = "bound-env"
	if got := deploymentNamespace(record, app); got != "shared-ns" {
		t.Fatalf("毕业后旧记录应按 GitOps 绑定命名空间解析,实际: %q", got)
	}
	record.Target = &model.DeploymentTarget{}
	if got := deploymentNamespace(record, app); got != app.Name {
		t.Fatalf("有锁定 Target 的记录不得被静默纠正,实际: %q", got)
	}
	record.Target = nil
	record.EnvironmentID = "other-env"
	if got := deploymentNamespace(record, app); got != app.Name {
		t.Fatalf("其他环境的记录不能套用毕业绑定,实际: %q", got)
	}
}

// 毕业清空 takeover 后，旧记录（GitOpsImage 跟踪 / 误存应用名命名空间）
// 仍须按毕业 GitOps 绑定解析，不得判为归属漂移
func TestDeploymentObservationTargetGraduatedLegacyRecord(t *testing.T) {
	app := &model.Application{ID: "app-1", Name: "order-service"}
	env := &model.Environment{ID: "env-1", Name: "uat", IsActive: true, ArgoCDURL: "https://argo.example", K8sClusterURL: "https://k8s.example"}
	app.GitOps = &model.GitOpsBinding{EnvironmentID: "env-1", RepoURL: "https://git.example/config.git", Revision: "master",
		KustomizePath: "envs/uat/order-service", ValuesPath: "envs/uat/order-service/kustomization.yaml", Namespace: "shared-ns",
		Project: "uat", ArgoCDApplication: "order-service-legacy"}
	record := &model.DeploymentRecord{Application: app, Environment: env, ApplicationID: "app-1", EnvironmentID: "env-1",
		ArgoCDApplicationName: "order-service-legacy", Namespace: app.Name}

	record.GitOpsImage = "harbor.example/team/order-service:v1"
	target, err := deploymentObservationTarget(record, app.GitOps)
	if err != nil || target.Name != "order-service-legacy" || target.Namespace != "shared-ns" {
		t.Fatalf("毕业后 GitOpsImage 旧记录应按毕业绑定解析: %+v err=%v", target, err)
	}

	record.GitOpsImage = ""
	target, err = deploymentObservationTarget(record, app.GitOps)
	if err != nil || target.Namespace != "shared-ns" {
		t.Fatalf("误存应用名命名空间的旧记录毕业后应兼容: %+v err=%v", target, err)
	}

	app.GitOps.EnvironmentID = "other-env"
	if _, err := deploymentObservationTarget(record, app.GitOps); !errors.Is(err, errDeploymentTargetDrift) {
		t.Fatalf("其他环境的记录不得套用毕业绑定: %v", err)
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

	// running / pending 支持手动中止（释放 app×env 互斥，不自动回滚集群）：
	// 非生产环境发起人可中止，其他 developer 拒绝（403），admin/ops 可中止
	runningRec := seedDeploymentFixture(t, db, model.DeploymentStatusRunning, "ut-abort-run", "", nil)
	if _, err := svc.CancelDeployment(ctx, runningRec.ID, middleware.CurrentUser{Username: "other-dev", Role: model.RoleDeveloper}); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("非发起人 developer 不应中止他人 running 部署(403), 实际: %v", err)
	}
	abortedRun, err := svc.CancelDeployment(ctx, runningRec.ID, middleware.CurrentUser{Username: runningRec.Operator, Role: model.RoleDeveloper})
	if err != nil {
		t.Fatalf("非生产环境发起人应可中止 running 部署, 实际: %v", err)
	}
	if abortedRun.Status != model.DeploymentStatusFailed || abortedRun.FinishedAt == nil || !strings.Contains(abortedRun.ErrorMessage, "手动中止部署") {
		t.Fatalf("中止后应落 failed+finished_at+中止说明, 实际: %+v", abortedRun)
	}

	// 生产环境 running 部署：即使发起人本人（developer）也拒绝（403），管理员/运维可中止
	prodRunning := seedDeploymentFixture(t, db, model.DeploymentStatusPending, "ut-abort-prod", "", nil)
	if err := db.Model(&model.Environment{}).Where("id = ?", prodRunning.EnvironmentID).Update("is_production", true).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CancelDeployment(ctx, prodRunning.ID, middleware.CurrentUser{Username: prodRunning.Operator, Role: model.RoleDeveloper}); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("生产环境进行中部署不应允许 developer 中止(403), 实际: %v", err)
	}
	abortedProd, err := svc.CancelDeployment(ctx, prodRunning.ID, middleware.CurrentUser{Username: "ops-user", Role: model.RoleOps})
	if err != nil {
		t.Fatalf("生产环境运维应可中止 pending 部署, 实际: %v", err)
	}
	if abortedProd.Status != model.DeploymentStatusFailed || abortedProd.FinishedAt == nil {
		t.Fatalf("中止生产环境 pending 部署后应为 failed, 实际: %+v", abortedProd)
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
		svc := NewDeploymentService(nil, envRepo,
			repository.NewDeploymentRepository(db),
			func(env *model.Environment) *argocd.Client {
				argoCalls++
				return nil
			},
			nil, nil, time.Hour)
		svc.pollInterval = time.Hour
		return svc
	}
	drain := func(svc *DeploymentService) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		svc.DrainPollers(ctx)
	}

	record := seedStartedFixture(t, db, "")

	// gate=false：非 leader 副本，不拉起、不构造 ArgoCD client
	blocked := newSvc()
	blocked.SetPollingGate(func() bool { return false })
	blocked.startPolling(record)
	if got := blocked.pollers.ActiveCount(); got != 0 {
		t.Fatalf("gate=false 不应拉起轮询，实际在途 %d", got)
	}
	if argoCalls != 0 {
		t.Fatalf("gate 拦截应先于 ArgoCD client 构造，实际已构造 %d 次", argoCalls)
	}

	// gate=true：leader，正常拉起
	leader := newSvc()
	leader.SetPollingGate(func() bool { return true })
	leader.startPolling(record)
	if got := leader.pollers.ActiveCount(); got != 1 {
		t.Fatalf("gate=true 应拉起轮询，实际在途 %d", got)
	}
	drain(leader)

	// 未装配 gate：单实例行为不变
	solo := newSvc()
	solo.startPolling(record)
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

	svc.pollInterval = time.Hour
	record := seedStartedFixture(t, db, "")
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
	if argoCalls != 0 {
		t.Fatalf("首次轮询节拍前不应构造 ArgoCD client，实际 %d", argoCalls)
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
