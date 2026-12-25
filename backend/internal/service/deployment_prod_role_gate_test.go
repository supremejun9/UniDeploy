package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// B9 自定义角色生产部署门禁测试：
// 生产环境的部署/回滚发起授权此前只对内置 developer 收紧，其余角色值
// （含任意自定义角色）一律放行——本组测试按行为矩阵锁定 fail-closed 语义。

// seedProdGateFixture 创建生产环境（含审批开关）+ 应用 + 指定状态部署记录，
// 返回部署记录；生产环境默认配置审批人（default_approvers）以满足审批流校验
func seedProdGateFixture(
	t *testing.T,
	db *gorm.DB,
	status string,
	requireApproval bool,
	rollbackRequireApproval bool,
) *model.DeploymentRecord {
	t.Helper()
	fixtureSeq++
	app := &model.Application{
		Name:      fmt.Sprintf("prod-gate-app-%d-%d", fixtureSeq, time.Now().UnixNano()),
		GitRepo:   "https://git.example.com/team/prod-gate-app.git",
		CreatedBy: "prod-gate-op",
	}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("seed prod app: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	argo, argoState := newFakeArgoWriter(t, "v0.0.1", "Healthy", "Synced")
	env := &model.Environment{
		Name:                    fmt.Sprintf("prod-gate-env-%d-%d", fixtureSeq, time.Now().UnixNano()),
		K8sClusterURL:           "https://k8s-ut.example.com:6443",
		K8sKubeconfig:           "fake-kubeconfig",
		ArgoCDURL:               argo.URL,
		ArgoCDToken:             "fake-token",
		RegistryURL:             "registry.example.com/team",
		IsActive:                true,
		RequireApproval:         requireApproval,
		DefaultApprovers:        model.StringList{"prod-gate-approver"},
		RollbackRequireApproval: rollbackRequireApproval,
		IsProduction:            true,
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("seed prod env: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})
	record := &model.DeploymentRecord{
		ApplicationID:         app.ID,
		EnvironmentID:         env.ID,
		ImageTag:              "v0.0.1",
		Status:                status,
		Operator:              "prod-gate-op",
		ArgoCDApplicationName: ArgoCDApplicationName(app.Name, env.Name),
	}
	if err := db.Create(record).Error; err != nil {
		t.Fatalf("seed prod deployment: %v", err)
	}
	// 综合清理：回滚/部署会派生引用同 app+env 的新记录（如回滚意图记录），
	// 先删审批与派生记录再删环境，避免 FK 违规导致环境残留污染唯一名
	t.Cleanup(func() {
		db.Unscoped().Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (SELECT id FROM deployment_records WHERE environment_id = ?)`, env.ID)
		db.Unscoped().Where("environment_id = ?", env.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	uid := argoState.seedDeployment(t, db, record, "v0.0.1", true)
	if status == model.DeploymentStatusSuccess {
		pinExistingDeploymentFixture(t, db, record, uid, true)
	}
	return record
}

// seedCustomRoleUser 落库一个自定义角色（指定权限集）并绑定到全新用户，
// 返回与 user_roles 显式分配匹配的 CurrentUser（ID 为 UUID，可经 PermissionService 查询）
func seedCustomRoleUser(t *testing.T, db *gorm.DB, roleName string, perms []string) middleware.CurrentUser {
	t.Helper()
	role := &model.Role{
		Name:        fmt.Sprintf("%s-%d", roleName, time.Now().UnixNano()),
		Description: "B9 gate fixture",
		Permissions: model.StringList(perms),
	}
	if err := db.Create(role).Error; err != nil {
		t.Fatalf("seed custom role: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("role_id = ?", role.ID).Delete(&model.UserRole{})
		db.Unscoped().Where("id = ?", role.ID).Delete(&model.Role{})
	})
	user := model.User{Username: "custom-" + role.Name, Role: model.RoleDeveloper}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", user.ID).Delete(&model.User{})
	})
	if err := db.Create(&model.UserRole{UserID: user.ID, RoleID: role.ID}).Error; err != nil {
		t.Fatalf("bind user role: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("user_id = ?", user.ID).Delete(&model.UserRole{})
	})
	return middleware.CurrentUser{ID: user.ID, Username: user.Username, Role: role.Name}
}

func newProdGateService(db *gorm.DB, perms *PermissionService) *DeploymentService {
	svc := NewDeploymentService(repository.NewApplicationRepository(db),
		repository.NewEnvironmentRepository(db),
		repository.NewDeploymentRepository(db),
		DefaultArgoCDClientFactory,
		repository.NewApprovalRepository(db),
		repository.NewPlatformEventRepository(db), time.Hour)
	if perms != nil {
		svc.SetPermissionService(perms)
	}
	return svc
}

func assertForbidden(t *testing.T, err error, stage string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: 应拒绝（403），实际放行", stage)
	}
	if errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("%s: 应为 403 Forbidden，实际: %v", stage, err)
	}
}

func newGatePermService(db *gorm.DB) *PermissionService {
	return NewPermissionService(repository.NewRoleRepository(db))
}

func cleanupGateEvents(db *gorm.DB, deploymentIDs ...string) {
	for _, id := range deploymentIDs {
		db.Unscoped().Where("aggregate_id = ?", id).Delete(&model.PlatformEvent{})
	}
}

// --- 部署发起：自定义角色三态 ---

// 自定义角色（权限集为空）对生产环境发起部署 → 403（修复前会放行，RED）
func TestProdCreateCustomRoleNoPermDenied(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
	user := seedCustomRoleUser(t, db, "gate-empty", nil)
	svc := newProdGateService(db, newGatePermService(db))

	_, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, user)
	assertForbidden(t, err, "空权限自定义角色生产部署")
}

// 自定义角色 + 显式 deployments:create + RequireApproval=true → 允许发起且进入审批流
func TestProdCreateCustomRoleWithPermApprovalAllowed(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, true, false)
	user := seedCustomRoleUser(t, db, "gate-deploy", []string{model.PermDeploymentsCreate})
	svc := newProdGateService(db, newGatePermService(db))

	created, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, user)
	if err != nil {
		t.Fatalf("显式 deployments:create + 审批开启应允许发起，实际: %v", err)
	}
	if created.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("应进入审批流（pending_approval），实际 %s", created.Status)
	}
	cleanupGateEvents(db, created.ID)
}

// 自定义角色 + 显式权限 + RequireApproval=false → 403
func TestProdCreateCustomRoleWithPermNoApprovalDenied(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
	user := seedCustomRoleUser(t, db, "gate-deploy-noap", []string{model.PermDeploymentsCreate})
	svc := newProdGateService(db, newGatePermService(db))

	_, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, user)
	assertForbidden(t, err, "审批关闭时显式权限自定义角色生产部署")
}

// --- 回滚发起：自定义角色三态 ---

func prodGateRollback(t *testing.T, db *gorm.DB, rollbackRequireApproval bool, perms []string, roleName string) error {
	t.Helper()
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, rollbackRequireApproval)
	user := seedCustomRoleUser(t, db, roleName, perms)
	svc := newProdGateService(db, newGatePermService(db))
	_, err := svc.RollbackDeployment(context.Background(), record.ID, RollbackInput{Reason: "B9 gate"}, user)
	cleanupGateEvents(db, record.ID)
	return err
}

// 自定义角色（权限集为空）对生产环境发起回滚 → 403（修复前会放行，RED）
func TestProdRollbackCustomRoleNoPermDenied(t *testing.T) {
	db := testServiceDB(t)
	err := prodGateRollback(t, db, false, nil, "gate-rb-empty")
	assertForbidden(t, err, "空权限自定义角色生产回滚")
}

// 自定义角色 + 显式 deployments:rollback + RollbackRequireApproval=true → 允许发起且进入审批流
func TestProdRollbackCustomRoleWithPermApprovalAllowed(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, true)
	user := seedCustomRoleUser(t, db, "gate-rollback", []string{model.PermDeploymentsRollback})
	svc := newProdGateService(db, newGatePermService(db))

	created, err := svc.RollbackDeployment(context.Background(), record.ID, RollbackInput{Reason: "B9 gate"}, user)
	if err != nil {
		t.Fatalf("显式 deployments:rollback + 回滚审批开启应允许发起，实际: %v", err)
	}
	if created.Status != model.DeploymentStatusPendingApproval {
		t.Fatalf("回滚应进入审批流（pending_approval），实际 %s", created.Status)
	}
	cleanupGateEvents(db, created.ID, record.ID)
}

// 自定义角色 + 显式权限 + RollbackRequireApproval=false → 403
func TestProdRollbackCustomRoleWithPermNoApprovalDenied(t *testing.T) {
	db := testServiceDB(t)
	err := prodGateRollback(t, db, false, []string{model.PermDeploymentsRollback}, "gate-rb-noap")
	assertForbidden(t, err, "回滚审批关闭时显式权限自定义角色生产回滚")
}

// --- 内置角色回归：与现状一致 ---

func TestProdGateBuiltinRolesUnchanged(t *testing.T) {
	db := testServiceDB(t)

	// developer + 审批开启：允许发起（现状语义）
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, true, false)
	developer := middleware.CurrentUser{ID: model.NewUUID(), Username: "gate-dev", Role: model.RoleDeveloper}
	svc := newProdGateService(db, newGatePermService(db))
	created, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, developer)
	if err != nil {
		t.Fatalf("developer + 审批开启应允许发起（回归），实际: %v", err)
	}
	cleanupGateEvents(db, created.ID)

	// developer + 审批关闭：403（现状语义）——使用审批关闭的独立环境
	noApRecord := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
	_, err = svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: noApRecord.ApplicationID,
		EnvironmentID: noApRecord.EnvironmentID,
		ImageTag:      "v0.0.3",
	}, developer)
	assertForbidden(t, err, "developer 审批关闭生产部署（回归）")

	// admin / ops：允许受理，审批前只读目标。
	for _, role := range []string{model.RoleAdmin, model.RoleOps} {
		r := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, true, false)
		u := middleware.CurrentUser{ID: model.NewUUID(), Username: "gate-" + role, Role: role}
		rec, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
			ApplicationID: r.ApplicationID,
			EnvironmentID: r.EnvironmentID,
			ImageTag:      "v0.0.2",
		}, u)
		if err != nil {
			t.Fatalf("%s 生产部署应放行（回归），实际: %v", role, err)
		}
		cleanupGateEvents(db, rec.ID)
	}

	// ops 回滚放行（现状：非 developer 非生产限制不生效）
	r := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
	ops := middleware.CurrentUser{ID: model.NewUUID(), Username: "gate-ops-rb", Role: model.RoleOps}
	svc.SetPollingGate(func() bool { return false })
	rolledBack, err := svc.RollbackDeployment(context.Background(), r.ID, RollbackInput{Reason: "回归"}, ops)
	if err != nil {
		t.Fatalf("ops 生产回滚应放行：%v", err)
	}
	t.Cleanup(func() { cleanupGateEvents(db, r.ID, rolledBack.ID) })
	// 回滚执行链已异步化：等后台链结束后断言 ArgoCD 写入已确认
	waitForBackgroundChain(t, svc, rolledBack.ID)
	saved, err := repository.NewDeploymentRepository(db).FindByID(context.Background(), rolledBack.ID)
	if err != nil || saved.AppliedAt == nil {
		t.Fatalf("免审批回滚应确认写入：record=%+v err=%v", saved, err)
	}
}

// --- 非生产环境回归：自定义角色行为不变 ---

func TestProdGateNonProductionCustomRoleUnchanged(t *testing.T) {
	db := testServiceDB(t)
	// 非生产 + 审批开启：自定义角色（无显式权限）照常可发起（现状不变）
	fixtureSeq++
	argo, _ := newFakeArgoWriter(t, "", "", "")
	app := &model.Application{Name: fmt.Sprintf("nonprod-gate-app-%d-%d", fixtureSeq, time.Now().UnixNano()), GitRepo: "https://git.example.com/team/np.git", CreatedBy: "np-op"}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })
	env := &model.Environment{
		Name: fmt.Sprintf("nonprod-gate-env-%d-%d", fixtureSeq, time.Now().UnixNano()), K8sClusterURL: "https://k8s-ut.example.com:6443",
		K8sKubeconfig: newMockOnboardCluster(t, nil, nil), ArgoCDURL: argo.URL,
		ArgoCDToken: "fake-token", RegistryURL: "registry.example.com/team",
		IsActive: true, RequireApproval: true, DefaultApprovers: model.StringList{"np-approver"},
		IsProduction: false,
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Exec(`DELETE FROM deployment_approvals WHERE deployment_id IN (SELECT id FROM deployment_records WHERE environment_id = ?)`, env.ID)
		db.Unscoped().Where("environment_id = ?", env.ID).Delete(&model.DeploymentRecord{})
		db.Unscoped().Where("id = ?", env.ID).Delete(&model.Environment{})
	})

	user := seedCustomRoleUser(t, db, "gate-nonprod", nil)
	svc := newProdGateService(db, newGatePermService(db))
	created, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		ImageTag:      "v0.0.1",
	}, user)
	if err != nil {
		t.Fatalf("非生产环境自定义角色发起不应受限（回归），实际: %v", err)
	}
	cleanupGateEvents(db, created.ID)
}

func TestPermissionAssignmentRollsBackWhenPrimaryRoleWriteFails(t *testing.T) {
	tx := testServiceDB(t).Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	ctx := context.Background()
	roles := repository.NewRoleRepository(tx)
	start := model.Role{Name: "atomic-role-original", Permissions: model.StringList{model.PermApplicationsView}}
	blocked := model.Role{Name: "atomic-role-blocked", Permissions: model.StringList{model.PermApplicationsDelete}}
	user := model.User{Username: "atomic-role-user", Role: model.RoleDeveloper, Email: "fixture@example.test"}
	for _, row := range []any{&start, &blocked, &user} {
		if err := tx.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := roles.SetUserRoles(ctx, user.ID, []string{start.Name}, "fixture-admin"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("ALTER TABLE users ADD CONSTRAINT fixture_role_write_failure CHECK (role <> 'atomic-role-blocked')").Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := roles.SetUserRoles(ctx, user.ID, []string{blocked.Name}, "fixture-admin"); err == nil {
		t.Fatal("应拒绝主角色写入")
	}
	stored, err := repository.NewUserRepository(tx).FindByID(ctx, user.ID)
	if err != nil || stored.Role != start.Name || stored.Email != user.Email {
		t.Fatalf("主角色或邮箱被部分写入: user=%+v err=%v", stored, err)
	}
	links, err := roles.UserRoleIDs(ctx, user.ID)
	if err != nil || len(links) != 1 || links[0] != start.ID {
		t.Fatalf("关联表未与主角色一并回滚: %v, err=%v", links, err)
	}
}

// --- fail-closed：PermissionService 未装配 ---

func TestProdGateNilPermissionServiceDenied(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, true, true)
	user := seedCustomRoleUser(t, db, "gate-nil-svc", []string{model.PermDeploymentsCreate, model.PermDeploymentsRollback})
	// 不装配 PermissionService：即使显式持权也必须拒绝（漏装配不得静默放行）
	svc := newProdGateService(db, nil)

	_, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, user)
	assertForbidden(t, err, "PermissionService 未装配时生产部署")

	r := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, true)
	_, err = svc.RollbackDeployment(context.Background(), r.ID, RollbackInput{Reason: "nil svc"}, user)
	assertForbidden(t, err, "PermissionService 未装配时生产回滚")
	cleanupGateEvents(db, r.ID)
}

// --- fail-closed：HasPermission 查询失败（DB 错误）不得放行 ---

func TestProdGatePermQueryErrorDenied(t *testing.T) {
	db := testServiceDB(t)
	record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, true, true)
	user := seedCustomRoleUser(t, db, "gate-dberr", []string{model.PermDeploymentsCreate, model.PermDeploymentsRollback})

	// 已回滚的事务句柄：后续查询必然报错（模拟 DB 故障）
	tx := db.Begin()
	_ = tx.Rollback()
	permSvc := NewPermissionService(repository.NewRoleRepository(tx))
	svc := newProdGateService(db, permSvc)

	_, err := svc.CreateDeployment(context.Background(), CreateDeploymentInput{
		ApplicationID: record.ApplicationID,
		EnvironmentID: record.EnvironmentID,
		ImageTag:      "v0.0.2",
	}, user)
	assertForbidden(t, err, "权限查询失败时生产部署")

	r := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, true)
	_, err = svc.RollbackDeployment(context.Background(), r.ID, RollbackInput{Reason: "db err"}, user)
	assertForbidden(t, err, "权限查询失败时生产回滚")
	cleanupGateEvents(db, r.ID)
}

// 多角色用户主角色为 developer、有效角色并集含 admin/ops 时，
// 生产部署门禁应按有效角色放行（审计 P1-19 multi-role isAdmin）
func TestProdGateMultiRoleEffectiveAdmin(t *testing.T) {
	db := testServiceDB(t)
	svc := newProdGateService(db, newGatePermService(db))
	ctx := context.Background()

	for _, extra := range []string{model.RoleAdmin, model.RoleOps} {
		record := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
		user := middleware.CurrentUser{
			ID: model.NewUUID(), Username: "gate-multi-" + extra, Role: model.RoleDeveloper,
			Roles: []string{model.RoleDeveloper, extra},
		}
		created, err := svc.CreateDeployment(ctx, CreateDeploymentInput{
			ApplicationID: record.ApplicationID,
			EnvironmentID: record.EnvironmentID,
			ImageTag:      "v0.0.2",
		}, user)
		if err != nil {
			t.Fatalf("多角色含 %s 应在生产部署门禁放行，实际: %v", extra, err)
		}
		cleanupGateEvents(db, created.ID)

		rbRecord := seedProdGateFixture(t, db, model.DeploymentStatusSuccess, false, false)
		svc.SetPollingGate(func() bool { return false })
		rolledBack, err := svc.RollbackDeployment(ctx, rbRecord.ID, RollbackInput{Reason: "multi-role"}, user)
		if err != nil {
			t.Fatalf("多角色含 %s 应在生产回滚门禁放行，实际: %v", extra, err)
		}
		cleanupGateEvents(db, rbRecord.ID, rolledBack.ID)
		waitForBackgroundChain(t, svc, rolledBack.ID)
	}
}
