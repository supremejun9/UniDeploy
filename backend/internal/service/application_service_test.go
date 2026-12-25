package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestValidateAppName(t *testing.T) {
	// 63 字符合法名称
	longest := "a" + strings.Repeat("b-c0", 15) + "yz"
	if len(longest) != 63 {
		t.Fatalf("测试用例构造错误：期望 63 字符，实际 %d", len(longest))
	}
	cases := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{"单个字母", "a", false},
		{"单个数字", "0", false},
		{"常规名称", "user-service", false},
		{"字母开头数字结尾", "app2", false},
		{"数字开头", "2fast2furious", false},
		{"连续中划线", "a--b", false},
		{"63 字符上限", longest, false},
		{"空名称", "", true},
		{"大写字母", "UserService", true},
		{"下划线", "user_service", true},
		{"点号", "user.service", true},
		{"中文", "用户服务", true},
		{"中划线开头", "-app", true},
		{"中划线结尾", "app-", true},
		{"空格", "user service", true},
		{"64 字符超限", longest + "x", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAppName(tc.value)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateAppName(%q) = %v，期望错误存在=%v", tc.value, err, tc.wantErr)
			}
			if err != nil && errx.Code(err) != 40001 {
				t.Fatalf("校验失败应返回 400 校验错误，实际 code=%d", errx.Code(err))
			}
		})
	}
}

// Create / Update 入口对非法名称拒绝（400 校验错误），合法名称放行
func TestApplicationServiceRejectsInvalidName(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.ApplicationMember{}); err != nil {
		t.Fatalf("迁移应用表失败: %v", err)
	}
	repo := repository.NewApplicationRepository(db)
	memberRepo := repository.NewApplicationMemberRepository(db)
	svc := NewApplicationService(repo, registry.NewManager("", "", "", ""), nil, nil, nil, memberRepo, nil)

	for _, bad := range []string{"My_App", "user.service", "-app", "app-", strings.Repeat("a", 64)} {
		if _, err := svc.Create(context.Background(), CreateApplicationInput{
			Name:    bad,
			GitRepo: "https://git.example.com/team/demo.git",
		}, "ut", "00000000-0000-0000-0000-00000000d001"); err == nil {
			t.Fatalf("Create 应拒绝非法名称 %q", bad)
		} else if errx.Code(err) != 40001 {
			t.Fatalf("非法名称 %q 应返回 400 校验错误，实际 code=%d", bad, errx.Code(err))
		}
	}

	app, err := svc.Create(context.Background(), CreateApplicationInput{
		Name:    "good-app",
		GitRepo: "https://git.example.com/team/demo.git",
	}, "ut", "00000000-0000-0000-0000-00000000d001")
	if err != nil {
		t.Fatalf("合法名称创建失败: %v", err)
	}
	t.Cleanup(func() { _ = svc.Delete(context.Background(), app.ID, DeleteApplicationInput{}) })

	// 更新为非法名称被拒绝，原名保留
	for _, bad := range []string{"Bad_Name", "x-", "a b"} {
		if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{Name: &bad}); err == nil {
			t.Fatalf("Update 应拒绝非法名称 %q", bad)
		}
	}
	fresh, err := svc.Get(context.Background(), app.ID)
	if err != nil {
		t.Fatalf("查询应用失败: %v", err)
	}
	if fresh.Name != "good-app" {
		t.Fatalf("非法名称被拒后原名应保留，实际 %s", fresh.Name)
	}

	// 更新为另一个合法名称放行
	renamed := "good-app-2"
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{Name: &renamed}); err != nil {
		t.Fatalf("合法重命名失败: %v", err)
	}
}

// 详情接口必须返回全部环境绑定：多绑定环境下前端按页签选择，
// 只回主绑定会导致非主绑定环境误显示“暂无 GitOps 绑定”
func TestApplicationGetIncludesEnvGitOpsBindings(t *testing.T) {
	db := testServiceDB(t)
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, nil, nil, repository.NewApplicationMemberRepository(db), nil)
	bindingRepo := repository.NewApplicationGitOpsBindingRepository(db)
	svc.SetGitOpsBindingRepo(bindingRepo)
	ctx := context.Background()

	suffix := model.NewUUID()[:8]
	app := &model.Application{Name: "ut-bindings-" + suffix, GitRepo: "https://git.example.com/t/b.git", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })

	envA := &model.Environment{Name: "ut-bind-a-" + suffix}
	envB := &model.Environment{Name: "ut-bind-b-" + suffix}
	for _, env := range []*model.Environment{envA, envB} {
		if err := db.Create(env).Error; err != nil {
			t.Fatalf("创建环境失败: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(env).Error })
	}
	for _, row := range []*model.ApplicationGitOpsBinding{
		{ApplicationID: app.ID, EnvironmentID: envA.ID, RepoURL: "https://git.example.com/a.git", Revision: "main", ChartPath: "charts/a", ValuesPath: "values/a.yaml"},
		{ApplicationID: app.ID, EnvironmentID: envB.ID, RepoURL: "https://git.example.com/b.git", Revision: "release", ChartPath: "charts/b", ValuesPath: "values/b.yaml"},
	} {
		if err := bindingRepo.Save(ctx, row); err != nil {
			t.Fatalf("写入环境绑定失败: %v", err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(row).Error })
	}

	got, err := svc.Get(ctx, app.ID)
	if err != nil {
		t.Fatalf("查询应用详情失败: %v", err)
	}
	if len(got.GitOpsBindings) != 2 {
		t.Fatalf("详情应返回 2 条环境绑定，实际 %d", len(got.GitOpsBindings))
	}
	byEnv := map[string]*model.GitOpsBinding{}
	for _, b := range got.GitOpsBindings {
		byEnv[b.EnvironmentID] = b
	}
	if byEnv[envA.ID] == nil || byEnv[envA.ID].Revision != "main" ||
		byEnv[envB.ID] == nil || byEnv[envB.ID].Revision != "release" {
		t.Fatalf("环境绑定内容不正确: %+v", got.GitOpsBindings)
	}
}

func TestDeleteApplicationTakeoverGuards(t *testing.T) {
	db := testServiceDB(t)
	migrate := func() {
		if err := db.AutoMigrate(&model.Application{}, &model.ApplicationMember{}); err != nil {
			t.Fatalf("迁移失败: %v", err)
		}
	}
	migrate()
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, nil, nil, repository.NewApplicationMemberRepository(db), nil)
	ctx := context.Background()

	app, err := svc.Create(ctx, CreateApplicationInput{Name: "ut-tk-del", GitRepo: "https://git.example.com/t/del.git"}, "ut", "00000000-0000-0000-0000-00000000d009")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })

	binding := model.TakeoverBinding{Status: "registered", EnvironmentID: "env-x", Namespace: "ns", ArgoCDApplication: "ut-tk-del-zh"}
	if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatal(err)
	}
	// 批次 B 放开：registered 不勾清理与普通应用同语义软删（ArgoCD 资源留孤儿）
	if err := svc.Delete(ctx, app.ID, DeleteApplicationInput{}); err != nil {
		t.Fatalf("registered 不勾清理应允许软删: %v", err)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-tk-del", ""); exists {
		t.Fatal("删除后应用名应已释放")
	}

	// 没有原接管快照的 registered 应用只能走纯软删。
	app2, err := svc.Create(ctx, CreateApplicationInput{Name: "ut-tk-del2", GitRepo: "https://git.example.com/t/del2.git"}, "ut", "00000000-0000-0000-0000-00000000d009")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app2.ID).Delete(&model.Application{}) })
	if err := db.Model(app2).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatal(err)
	}
	if preview, err := svc.ManagedArgoApplications(ctx, app2.ID); err != nil || preview.InProgress || len(preview.Items) != 0 || preview.Confirmation != "" {
		t.Fatalf("没有历史清单不应生成外部清理计划: %+v (%v)", preview, err)
	}
	if err := svc.Delete(ctx, app2.ID, DeleteApplicationInput{CleanupArgo: true}); errx.Code(err) != 40001 {
		t.Fatalf("缺少清理确认时应拒绝删除: %v", err)
	}

	rolled := model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-x", Namespace: "ns", ArgoCDApplication: "ut-tk-del2-zh"}
	if err := db.Model(app2).Select("takeover").Updates(&model.Application{Takeover: &rolled}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, app2.ID, DeleteApplicationInput{}); err != nil {
		t.Fatalf("rolled_back 应用应允许删除释放应用名: %v", err)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-tk-del2", ""); exists {
		t.Fatal("删除后应用名应已释放")
	}
}

type applicationDeleteFixture struct {
	svc         *ApplicationService
	record      *model.DeploymentRecord
	pipeline    *model.Pipeline
	requests    atomic.Int32
	deletes     atomic.Int32
	absent      atomic.Bool
	projectOnly atomic.Bool
	onRead      func(context.Context)
	admin       middleware.CurrentUser
}

func seedTwoPhaseDeleteFixture(t *testing.T) *applicationDeleteFixture {
	t.Helper()
	db := testServiceDB(t)
	ctx := context.Background()
	name := "ut-two-phase-" + model.NewUUID()[:8]
	target := &model.DeploymentTarget{
		Name: name + "-dev", Project: "dev", ArgoUID: model.NewUUID(), Namespace: name,
		Server: "https://k8s.example.test", ClusterURL: "https://k8s.example.test",
		RepoURL: "https://git.example.test/team/source.git", Revision: "main", Path: "k8s/dev",
	}
	fx := &applicationDeleteFixture{admin: seedApprovalActor(t, db, name, model.RoleAdmin)}
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.requests.Add(1)
		if r.URL.Path != "/api/v1/applications/"+target.Name {
			t.Errorf("unexpected ArgoCD path: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodGet {
			if r.Method == http.MethodDelete {
				fx.deletes.Add(1)
			}
			t.Errorf("unexpected ArgoCD write: %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if fx.onRead != nil && r.URL.Query().Get("project") == target.Project {
			fx.onRead(r.Context())
		}
		if fx.projectOnly.Load() && r.URL.Query().Get("project") == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if fx.absent.Load() {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":5,"message":"application not found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"name": target.Name, "uid": target.ArgoUID},
			"spec": map[string]any{
				"project":     target.Project,
				"destination": map[string]string{"namespace": target.Namespace, "server": target.Server},
				"source":      map[string]string{"repoURL": target.RepoURL, "targetRevision": target.Revision, "path": target.Path},
			},
		})
	}))
	t.Cleanup(argoSrv.Close)
	target.ArgoURL = argoSrv.URL
	env := &model.Environment{Name: "ut-del-" + model.NewUUID()[:8], K8sClusterURL: target.ClusterURL, K8sKubeconfig: "test", ArgoCDURL: argoSrv.URL}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env).Error })

	fx.svc = NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, repository.NewEnvironmentRepository(db), repository.NewDeploymentRepository(db),
		repository.NewApplicationMemberRepository(db), DefaultArgoCDClientFactory)
	app, err := fx.svc.Create(ctx, CreateApplicationInput{Name: name, GitRepo: target.RepoURL}, fx.admin.Username, fx.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationMember{}).Error
		_ = db.Unscoped().Delete(app).Error
	})

	now := time.Now()
	fx.record = &model.DeploymentRecord{
		ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "1.0", Status: model.DeploymentStatusSuccess, Operator: "ut",
		ArgoCDApplicationName: target.Name, Namespace: target.Namespace, Target: target, AppliedAt: &now,
	}
	if err := db.Create(fx.record).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(fx.record).Error })
	fx.pipeline = &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "ut-two-phase-job"}
	if err := db.Create(fx.pipeline).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(fx.pipeline).Error })
	return fx
}

func (fx *applicationDeleteFixture) seedPlan(t *testing.T) DeleteApplicationInput {
	t.Helper()
	plan := []model.ApplicationDeletionTarget{{EnvironmentID: fx.record.EnvironmentID, Target: *fx.record.Target, State: model.ApplicationDeleteSent}}
	if err := testServiceDB(t).Model(&model.Application{ID: fx.record.ApplicationID}).Select("DeletionPlan").Updates(&model.Application{DeletionPlan: plan}).Error; err != nil {
		t.Fatal(err)
	}
	preview, err := fx.svc.ManagedArgoApplications(context.Background(), fx.record.ApplicationID)
	if err != nil || !preview.InProgress || len(preview.Items) != 1 || preview.Items[0].Name != fx.record.Target.Name ||
		preview.Items[0].Project != fx.record.Target.Project || preview.Items[0].EnvironmentName == "" || preview.Confirmation == "" {
		t.Fatalf("unexpected cleanup preview: %+v (%v)", preview, err)
	}
	return DeleteApplicationInput{CleanupArgo: true, Confirmation: preview.Confirmation, User: fx.admin, Reason: "UT-101 已核对原请求"}
}

func (fx *applicationDeleteFixture) requireCleanupAudits(t *testing.T, want int64) {
	t.Helper()
	db := testServiceDB(t)
	q := db.Where("action = ? AND resource_id = ?", model.AuditApplicationResumeDelete, fx.record.ApplicationID)
	var count int64
	if err := q.Model(&model.AuditLog{}).Count(&count).Error; err != nil || count != want {
		t.Fatalf("cleanup audits = %d, want %d (%v)", count, want, err)
	}
	if want == 1 {
		var audit model.AuditLog
		if err := q.Take(&audit).Error; err != nil || audit.ActorID == nil || *audit.ActorID != fx.admin.ID || audit.Detail["reason"] != "UT-101 已核对原请求" || audit.Detail["targets"] == nil {
			t.Fatalf("missing original evidence in audit: %+v (%v)", audit, err)
		}
		t.Cleanup(func() { _ = db.Delete(&audit).Error })
	}
}

func (fx *applicationDeleteFixture) requireLocalRows(t *testing.T, want int64) {
	t.Helper()
	db := testServiceDB(t)
	for _, row := range []struct {
		model  any
		column string
	}{
		{&model.Application{}, "id"}, {&model.ApplicationMember{}, "application_id"}, {&model.Pipeline{}, "application_id"},
	} {
		var count int64
		if err := db.Model(row.model).Where(row.column+" = ?", fx.record.ApplicationID).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%T active rows = %d, want %d (%v)", row.model, count, want, err)
		}
	}
	if err := db.Take(&model.DeploymentRecord{}, "id = ?", fx.record.ID).Error; err != nil {
		t.Fatalf("deployment history must be retained: %v", err)
	}
}

func TestDeleteApplicationWithoutHistoricalPlan(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	ctx, id := context.Background(), fx.record.ApplicationID
	preview, err := fx.svc.ManagedArgoApplications(ctx, id)
	if err != nil || preview.InProgress || len(preview.Items) != 0 || preview.Confirmation != "" {
		t.Fatalf("deployment history must not create a new cleanup plan: %+v (%v)", preview, err)
	}
	if err := fx.svc.Delete(ctx, id, DeleteApplicationInput{CleanupArgo: true, Confirmation: "old-client", User: fx.admin, Reason: "UT-101"}); errx.Code(err) != 40901 {
		t.Fatalf("new external cleanup must be rejected: %v", err)
	}
	if err := fx.svc.Delete(ctx, id, DeleteApplicationInput{}); err != nil || fx.requests.Load() != 0 {
		t.Fatalf("local-only deletion must not reach ArgoCD: %v", err)
	}
	fx.requireLocalRows(t, 0)
	fx.requireCleanupAudits(t, 0)
}

func TestDeleteApplicationRejectsStalePlan(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	ctx, db, id := context.Background(), testServiceDB(t), fx.record.ApplicationID
	input := fx.seedPlan(t)
	target := *fx.record.Target
	target.ArgoUID = model.NewUUID()
	plan := []model.ApplicationDeletionTarget{{EnvironmentID: fx.record.EnvironmentID, Target: target, State: model.ApplicationDeleteSent}}
	if err := db.Model(&model.Application{ID: id}).Select("DeletionPlan").Updates(&model.Application{DeletionPlan: plan}).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.Delete(ctx, id, input); errx.Code(err) != 40901 || fx.requests.Load() != 0 {
		t.Fatalf("changed historical plan must not reach ArgoCD: %v", err)
	}
	fx.requireLocalRows(t, 1)
	fx.requireCleanupAudits(t, 0)
}

func TestDeleteApplicationReadBackWithoutResending(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	ctx, id := context.Background(), fx.record.ApplicationID
	input := fx.seedPlan(t)
	if err := fx.svc.Delete(ctx, id, input); errx.Code(err) != 40901 || fx.requests.Load() != 1 {
		t.Fatalf("an existing object must not permit local deletion: %v", err)
	}
	preview, err := fx.svc.ManagedArgoApplications(ctx, id)
	if err != nil || !preview.InProgress || len(preview.Items) != 1 || preview.Items[0].State != model.ApplicationDeleteSent || preview.Confirmation != input.Confirmation {
		t.Fatalf("original plan must remain resumable: %+v (%v)", preview, err)
	}
	fx.absent.Store(true)
	fx.projectOnly.Store(true)
	if err := fx.svc.Delete(ctx, id, input); errx.Code(err) != 40901 || fx.requests.Load() != 3 || fx.deletes.Load() != 0 {
		t.Fatalf("scoped 404 + unscoped 403 must not settle a lost receipt: %v", err)
	}
	if err := fx.svc.Delete(ctx, id, DeleteApplicationInput{}); errx.Code(err) != 40901 {
		t.Fatalf("local-only deletion must not bypass unresolved cleanup: %v", err)
	}
	fx.requireLocalRows(t, 1)
	fx.requireCleanupAudits(t, 0)
	fx.projectOnly.Store(false)
	if err := fx.svc.Delete(ctx, id, input); err != nil || fx.requests.Load() != 5 || fx.deletes.Load() != 0 {
		t.Fatalf("two confirmed absence reads must allow local completion without external writes: %v", err)
	}
	fx.requireLocalRows(t, 0)
	fx.requireCleanupAudits(t, 1)
}

func TestDeleteApplicationSingleClaimAcrossReplicas(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	id := fx.record.ApplicationID
	input := fx.seedPlan(t)
	fx.absent.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered, release, first := make(chan struct{}), make(chan struct{}, 1), make(chan error, 1)
	finished := make(chan struct{})
	notifyEntered := sync.OnceFunc(func() { close(entered) })
	fx.onRead = func(ctx context.Context) {
		notifyEntered()
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	defer func() {
		cancel()
		<-finished
	}()
	go func() {
		defer close(finished)
		first <- fx.svc.Delete(ctx, id, input)
	}()
	select {
	case <-entered:
	case err := <-first:
		t.Fatalf("first request did not reach ArgoCD: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	replica := &ApplicationService{apps: repository.NewApplicationRepository(testServiceDB(t)), envs: fx.svc.envs, argo: fx.svc.argo}
	secondCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err := replica.Delete(secondCtx, id, input); errx.Code(err) != 40901 || fx.requests.Load() != 1 || fx.deletes.Load() != 0 {
		t.Fatalf("another replica must promptly reject before issuing another read: %v", err)
	}
	select {
	case err := <-first:
		t.Fatalf("first request unexpectedly completed: %v", err)
	default:
	}
	changedRepo := "https://git.example.test/team/new-source.git"
	if _, err := replica.Update(ctx, id, UpdateApplicationInput{GitRepo: &changedRepo}); errx.Code(err) != 40901 {
		t.Fatalf("cleanup must block application configuration changes: %v", err)
	}
	if _, err := replica.SaveValues(ctx, id, SaveApplicationValues{Content: "replicas: 2"}, "ut", ""); errx.Code(err) != 40901 {
		t.Fatalf("cleanup must block values writes before reaching GitLab: %v", err)
	}
	app, err := replica.apps.FindByID(ctx, id)
	if err != nil || app.GitRepo != fx.record.Target.RepoURL {
		t.Fatalf("rejected configuration change must not be persisted: %v", err)
	}
	release <- struct{}{}
	if err := <-first; err != nil {
		t.Fatalf("first deletion should finish: %v", err)
	}
	fx.requireLocalRows(t, 0)
}

func TestRegistryRefreshBlocksDeletionAcrossReplicas(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	id := fx.record.ApplicationID
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := testServiceDB(t)
	if err := fx.svc.apps.UpdateDeploymentConfigSnapshot(ctx, id, &model.ApplicationDeploymentConfig{Replicas: 1}); err != nil {
		t.Fatal(err)
	}
	cred := &model.RegistryCredential{Name: "ut-registry-" + id, Type: model.CredentialTypeHarbor, RegistryURL: "https://registry.example.test"}
	if err := db.Create(cred).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(cred).Error })
	fx.svc.creds = repository.NewRegistryCredentialRepository(db)
	type refreshState struct {
		ctx          context.Context
		credentialID string
	}
	entered := make(chan refreshState, 1)
	finish := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(finish) })
	defer unblock()
	fx.svc.SetPullSecretRefresher(func(refreshCtx context.Context, saved *model.Application) {
		entered <- refreshState{ctx: refreshCtx, credentialID: saved.ID}
		select {
		case <-finish:
		case <-refreshCtx.Done():
		}
	})
	requestCtx, finishRequest := context.WithCancel(ctx)
	env := &model.Environment{Name: "ut-refresh-env-" + model.NewUUID()[:8]}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(env) })
	fx.svc.envs = repository.NewEnvironmentRepository(db)
	fx.svc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))
	registryType, registryURL := model.CredentialTypeHarbor, cred.RegistryURL+"/team"
	_, err := fx.svc.SaveBuildConfig(requestCtx, id, env.ID, SaveApplicationBuildConfig{
		RegistryType: registryType, RegistryURL: registryURL, RegistryCredentialID: cred.ID,
	}, "admin")
	finishRequest()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case refresh := <-entered:
		if refresh.ctx.Err() != nil || refresh.credentialID != id {
			t.Fatalf("refresh should use the saved binding and outlive the request: %v", refresh.ctx.Err())
		}
	case <-ctx.Done():
		t.Fatal("credential refresh did not start")
	}
	replica := &ApplicationService{apps: repository.NewApplicationRepository(db), envs: fx.svc.envs, argo: fx.svc.argo}
	if err := replica.Delete(ctx, id, DeleteApplicationInput{}); errx.Code(err) != 40901 || fx.requests.Load() != 0 {
		t.Fatalf("deletion must wait for refresh without reaching ArgoCD: %v", err)
	}
	savedCfg, err := repository.NewApplicationBuildConfigRepository(db).Find(ctx, id, env.ID)
	app, err := replica.apps.FindByID(ctx, id)
	if err != nil || savedCfg == nil || savedCfg.RegistryCredentialID != cred.ID || app.ExternalWriteUntil == nil || app.DeletionPlan != nil {
		t.Fatalf("refresh must retain its claim without leaving a deletion plan: %v", err)
	}
	unblock()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for app.ExternalWriteUntil != nil {
		select {
		case <-ctx.Done():
			t.Fatal("refresh did not release its claim")
		case <-ticker.C:
			app, err = replica.apps.FindByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := replica.Delete(ctx, id, DeleteApplicationInput{}); err != nil || fx.requests.Load() != 0 {
		t.Fatalf("local deletion should proceed once the refresh finishes: %v", err)
	}
	fx.requireLocalRows(t, 0)
}

func TestExpiredApplicationClaimsCannotReleaseSuccessors(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	id := fx.record.ApplicationID
	ctx := context.Background()
	db := testServiceDB(t)
	replica := repository.NewApplicationRepository(db)
	old := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	current := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	app := &model.Application{ID: id}
	if err := db.Model(app).UpdateColumn("external_write_until", old).Error; err != nil {
		t.Fatal(err)
	}
	if err := replica.ClaimExternalWrite(ctx, id, current, false); err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.apps.ReleaseExternalWrite(ctx, id, old); err != nil {
		t.Fatal(err)
	}
	saved, err := replica.FindByID(ctx, id)
	if err != nil || saved.ExternalWriteUntil == nil || !saved.ExternalWriteUntil.Equal(current) {
		t.Fatalf("stale writer released a newer claim: %v", err)
	}
	if err := replica.ReleaseExternalWrite(ctx, id, current); err != nil {
		t.Fatal(err)
	}

	input := fx.seedPlan(t)
	audit, err := newLifecycleAudit(ctx, fx.admin, model.AuditApplicationResumeDelete, "application", id, input.Reason, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.svc.apps.ClaimDeletion(ctx, id, input.Confirmation, current, audit); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(app).UpdateColumn("deletion_claim_until", old).Error; err != nil {
		t.Fatal(err)
	}
	next := current.Add(time.Minute)
	if _, err := replica.ClaimDeletion(ctx, id, input.Confirmation, next, audit); err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.apps.ReleaseDeletion(ctx, id, old); err != nil {
		t.Fatal(err)
	}
	saved, err = replica.FindByID(ctx, id)
	if err != nil || saved.DeletionClaimUntil == nil || !saved.DeletionClaimUntil.Equal(next) ||
		len(saved.DeletionPlan) != 1 || saved.DeletionPlan[0].State != model.ApplicationDeleteSent {
		t.Fatalf("stale deletion released a newer claim or changed its plan: %v", err)
	}
}

func TestDeleteApplicationCascadeFailureIsAtomic(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	db := testServiceDB(t)
	constraint := "ut_delete_pipeline_failure"
	if err := db.Exec("ALTER TABLE pipelines ADD CONSTRAINT " + constraint + " CHECK (id <> '" + fx.pipeline.ID + "' OR deleted_at IS NULL)").Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Exec("ALTER TABLE pipelines DROP CONSTRAINT IF EXISTS " + constraint).Error })
	ctx, id := context.Background(), fx.record.ApplicationID
	input := fx.seedPlan(t)
	fx.absent.Store(true)
	if err := fx.svc.Delete(ctx, id, input); err == nil || fx.requests.Load() != 2 || fx.deletes.Load() != 0 {
		t.Fatalf("expected transactional cascade failure after read-only verification: %v", err)
	}
	fx.requireLocalRows(t, 1)
	fx.requireCleanupAudits(t, 0)
	if err := db.Exec("ALTER TABLE pipelines DROP CONSTRAINT " + constraint).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.Delete(ctx, id, input); err != nil || fx.requests.Load() != 4 || fx.deletes.Load() != 0 {
		t.Fatalf("retry must recheck evidence without external writes: %v", err)
	}
	fx.requireLocalRows(t, 0)
	fx.requireCleanupAudits(t, 1)
}

func TestDeleteApplicationRechecksAdminAfterReadingArgo(t *testing.T) {
	fx := seedTwoPhaseDeleteFixture(t)
	db, id := testServiceDB(t), fx.record.ApplicationID
	input := fx.seedPlan(t)
	fx.absent.Store(true)
	fx.onRead = func(ctx context.Context) {
		if err := db.WithContext(ctx).Model(&model.User{ID: fx.admin.ID}).Update("role", model.RoleDeveloper).Error; err != nil {
			t.Errorf("revoke admin while verifying evidence: %v", err)
		}
	}
	if err := fx.svc.Delete(context.Background(), id, input); errx.Code(err) != 40301 || fx.requests.Load() != 2 || fx.deletes.Load() != 0 {
		t.Fatalf("revoked actor must not finish cleanup: %v", err)
	}
	fx.requireLocalRows(t, 1)
	fx.requireCleanupAudits(t, 0)
}

func TestTakeoverApplicationRepositoryEditing(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Environment{}, &model.ApplicationGitOpsBinding{}); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewApplicationRepository(db)
	bindingsRepo := repository.NewApplicationGitOpsBindingRepository(db)
	appName := "repo-edit-" + model.NewUUID()[:6]
	app := model.Application{Name: appName, CreatedBy: "admin"}
	if err := repo.Create(context.Background(), &app); err != nil {
		t.Fatal(err)
	}
	env := &model.Environment{Name: "repo-edit-env-" + model.NewUUID()[:6], IsActive: true}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	bindingRow := &model.ApplicationGitOpsBinding{
		ApplicationID: app.ID,
		EnvironmentID: env.ID,
		RepoURL:       "https://git.example/config.git",
		Revision:      "master",
		KustomizePath: "envs/" + env.Name + "/" + appName,
		Namespace:     "existing-namespace",
		Origin:        model.GitOpsOriginImported,
	}
	if err := db.Create(bindingRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationBuildConfig{})
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationGitOpsBinding{})
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
		db.Unscoped().Delete(env)
	})
	svc := &ApplicationService{
		apps:           repo,
		envs:           repository.NewEnvironmentRepository(db),
		gitopsBindings: bindingsRepo,
		registry:       registry.NewManager("", "", "", ""),
	}
	svc.SetBuildConfigRepo(repository.NewApplicationBuildConfigRepository(db))
	gitRepo := "  https://git.example/source.git  "
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{GitRepo: &gitRepo}); err != nil {
		t.Fatalf("repository edit rejected: %v", err)
	}
	saved, err := repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.GitRepo != strings.TrimSpace(gitRepo) {
		t.Fatalf("repository configuration not persisted: %+v, %v", saved, err)
	}
	stillBound, berr := bindingsRepo.Find(context.Background(), app.ID, env.ID)
	if berr != nil || stillBound == nil || stillBound.Namespace != "existing-namespace" ||
		saved.DefaultReplicas != app.DefaultReplicas || saved.CPULimit != app.CPULimit || saved.MemoryLimit != app.MemoryLimit {
		t.Fatal("repository edit changed deployment binding or resource configuration")
	}
	empty := ""
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{GitRepo: &empty}); err != nil {
		t.Fatalf("clearing optional repository configuration rejected: %v", err)
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.GitRepo != "" {
		t.Fatalf("repository configuration not cleared: %+v, %v", saved, err)
	}
	registryType, registryURL := "harbor", "https://harbor.example/team"
	inlineSource, inlineContent := "inline", "FROM alpine:3.20"
	saved2, err := svc.SaveBuildConfig(context.Background(), app.ID, env.ID, SaveApplicationBuildConfig{
		RegistryType: registryType, RegistryURL: registryURL,
		DockerfileSource: inlineSource, DockerfileInline: inlineContent,
	}, "admin")
	if err != nil {
		t.Fatalf("takeover environment build config rejected: %v", err)
	}
	if saved2.Inherited || saved2.RegistryType != registryType || saved2.RegistryURL != registryURL ||
		saved2.DockerfileSource != "inline" || saved2.DockerfileInline != inlineContent {
		t.Fatalf("environment build config not persisted: %+v, %v", saved2, err)
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.RegistryType != "" || saved.DockerfileSource != "repo" {
		t.Fatalf("app-level build fields must stay untouched: %+v, %v", saved, err)
	}
	name, cpu := "renamed", "1"
	replicas := 2
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{Name: &name}); err == nil || errx.Code(err) != 40901 {
		t.Fatalf("rename on bound app must be rejected with 40901: %v", err)
	}
	for _, input := range []UpdateApplicationInput{
		{DefaultReplicas: &replicas}, {CPULimit: &cpu},
	} {
		if _, err := svc.Update(context.Background(), app.ID, input); err == nil || errx.Code(err) != 40001 {
			t.Fatalf("invalid resource change accepted: %+v, %v", input, err)
		}
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.Name != app.Name || saved.RegistryType != "" {
		t.Fatal("rejected changes altered the application")
	}
}

// 选择了镜像项目但未选凭证时必须返回参数校验错误，
// 不能让空串进入 uuid 查询导致 SQL 500（历史回归）
func TestApplyRegistryProjectWithoutCredential(t *testing.T) {
	svc := &ApplicationService{}
	app := &model.Application{RegistryType: "harbor", RegistryProject: "team"}
	err := svc.applyRegistryProject(context.Background(), app)
	if err == nil || errx.Code(err) != 40001 {
		t.Fatalf("未选凭证时应返回校验错误，实际: %v", err)
	}
}
