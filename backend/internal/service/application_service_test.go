package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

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

	// registered 勾清理但退出回调未装配：拒绝（防静默留下孤儿 ArgoCD 资源）
	app2, err := svc.Create(ctx, CreateApplicationInput{Name: "ut-tk-del2", GitRepo: "https://git.example.com/t/del2.git"}, "ut", "00000000-0000-0000-0000-00000000d009")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app2.ID).Delete(&model.Application{}) })
	if err := db.Model(app2).Select("takeover").Updates(&model.Application{Takeover: &binding}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, app2.ID, DeleteApplicationInput{CleanupArgo: true}); err == nil || errx.Code(err) != errx.Code(errx.ServiceUnavailable("")) {
		t.Fatalf("勾清理但接管退出未装配应拒绝删除,实际: %v", err)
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

// seedTwoPhaseDeleteFixture 两段式删除共用夹具：应用 + 假 ArgoCD 环境 + 部署记录 + 流水线配置，
// 返回应用 ID 与假 ArgoCD 记录到的 DELETE 路径切片
func seedTwoPhaseDeleteFixture(t *testing.T) (string, *[]string) {
	t.Helper()
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.ApplicationMember{}, &model.Environment{}, &model.DeploymentRecord{}, &model.Pipeline{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	// 假 ArgoCD：记录 DELETE 请求
	deleteCalls := []string{}
	argoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCalls = append(deleteCalls, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(argoSrv.Close)

	env := &model.Environment{Name: "ut-del-env", K8sClusterURL: "https://k8s.example.com", K8sKubeconfig: "k", ArgoCDURL: argoSrv.URL, ArgoCDToken: "t", RegistryURL: "https://reg.example.com"}
	if err := db.Create(env).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(env) })

	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, repository.NewEnvironmentRepository(db), repository.NewDeploymentRepository(db),
		repository.NewApplicationMemberRepository(db), DefaultArgoCDClientFactory)
	svc.SetPipelines(repository.NewPipelineRepository(db))
	ctx := context.Background()

	app, err := svc.Create(ctx, CreateApplicationInput{Name: "ut-two-phase", GitRepo: "https://git.example.com/t/tp.git"}, "ut", "00000000-0000-0000-0000-00000000d021")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{}) })

	rec := &model.DeploymentRecord{ApplicationID: app.ID, EnvironmentID: env.ID, ImageTag: "1.0", Status: model.DeploymentStatusSuccess, Operator: "ut", ArgoCDApplicationName: "ut-two-phase-ut-del-env"}
	if err := db.Create(rec).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(rec) })

	pipeline := &model.Pipeline{ApplicationID: app.ID, JenkinsJob: "ut-two-phase-job"}
	if err := db.Create(pipeline).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(pipeline) })

	return app.ID, &deleteCalls
}

// O5 两段式删除第一段（cleanup_argo=false）：不触 ArgoCD，应用与成员/流水线级联软删
func TestDeleteApplicationTwoPhase(t *testing.T) {
	appID, deleteCalls := seedTwoPhaseDeleteFixture(t)
	db := testServiceDB(t)
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, repository.NewEnvironmentRepository(db), repository.NewDeploymentRepository(db),
		repository.NewApplicationMemberRepository(db), DefaultArgoCDClientFactory)
	svc.SetPipelines(repository.NewPipelineRepository(db))
	ctx := context.Background()

	// 在管清单
	apps, err := svc.ManagedArgoApplications(ctx, appID)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 1 || apps[0].Name != "ut-two-phase-ut-del-env" || apps[0].EnvironmentName != "ut-del-env" {
		t.Fatalf("在管清单不符: %+v", apps)
	}

	if err := svc.Delete(ctx, appID, DeleteApplicationInput{}); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if len(*deleteCalls) != 0 {
		t.Fatalf("未勾选清理不应触 ArgoCD，调用: %v", *deleteCalls)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-two-phase", ""); exists {
		t.Fatal("应用应已软删")
	}
	var memberDeleted, pipelineDeleted int64
	_ = db.Unscoped().Model(&model.ApplicationMember{}).Where("application_id = ? AND deleted_at IS NOT NULL", appID).Count(&memberDeleted)
	_ = db.Unscoped().Model(&model.Pipeline{}).Where("application_id = ? AND deleted_at IS NOT NULL", appID).Count(&pipelineDeleted)
	if memberDeleted == 0 {
		t.Fatal("成员应随应用软删")
	}
	if pipelineDeleted == 0 {
		t.Fatal("流水线应随应用软删")
	}
}

// O5 两段式删除第二段（cleanup_argo=true）：逐环境删除在管 ArgoCD Application 后软删应用
func TestDeleteApplicationCleanupArgo(t *testing.T) {
	appID, deleteCalls := seedTwoPhaseDeleteFixture(t)
	db := testServiceDB(t)
	svc := NewApplicationService(repository.NewApplicationRepository(db), registry.NewManager("", "", "", ""),
		nil, repository.NewEnvironmentRepository(db), repository.NewDeploymentRepository(db),
		repository.NewApplicationMemberRepository(db), DefaultArgoCDClientFactory)
	svc.SetPipelines(repository.NewPipelineRepository(db))
	ctx := context.Background()

	if err := svc.Delete(ctx, appID, DeleteApplicationInput{CleanupArgo: true}); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if len(*deleteCalls) != 1 || (*deleteCalls)[0] != "/api/v1/applications/ut-two-phase-ut-del-env" {
		t.Fatalf("DELETE 调用不符: %v", *deleteCalls)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-two-phase", ""); exists {
		t.Fatal("应用应已软删")
	}
}

func TestTakeoverApplicationRepositoryEditing(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}); err != nil {
		t.Fatal(err)
	}
	// Update 尾部 loadDeploymentConfig 会异步补齐快照(goroutine 查库),须用连接池而非单连接 tx
	repo := repository.NewApplicationRepository(db)
	binding := model.TakeoverBinding{Status: "registered", RepoURL: "https://git.example/config.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/repo-edit/values.yaml", Namespace: "existing-namespace"}
	app := model.Application{Name: "repo-edit", CreatedBy: "admin", Takeover: &binding}
	if err := repo.Create(context.Background(), &app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", app.ID).Delete(&model.Application{})
	})
	svc := &ApplicationService{apps: repo}
	gitRepo, registryType, registryURL := "  https://git.example/source.git  ", "harbor", "https://harbor.example/team"
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{GitRepo: &gitRepo, RegistryType: &registryType, RegistryURL: &registryURL}); err != nil {
		t.Fatalf("repository edit rejected: %v", err)
	}
	saved, err := repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.GitRepo != strings.TrimSpace(gitRepo) || saved.RegistryType != registryType || saved.RegistryURL != registryURL {
		t.Fatalf("repository configuration not persisted: %+v, %v", saved, err)
	}
	if !reflect.DeepEqual(saved.Takeover, &binding) || saved.DefaultReplicas != app.DefaultReplicas || saved.CPULimit != app.CPULimit || saved.MemoryLimit != app.MemoryLimit {
		t.Fatal("repository edit changed deployment binding or resource configuration")
	}
	empty := ""
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{GitRepo: &empty, RegistryType: &empty, RegistryURL: &empty, RegistryCredentialID: &empty}); err != nil {
		t.Fatalf("clearing optional repository configuration rejected: %v", err)
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.GitRepo != "" || saved.RegistryType != "" || saved.RegistryURL != "" || saved.RegistryCredentialID != "" {
		t.Fatalf("repository configuration not cleared: %+v, %v", saved, err)
	}
	inlineSource, inlineContent := "inline", "FROM alpine:3.20"
	if _, err := svc.Update(context.Background(), app.ID, UpdateApplicationInput{DockerfileSource: &inlineSource, DockerfileInline: &inlineContent}); err != nil {
		t.Fatalf("takeover dockerfile source edit rejected: %v", err)
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.DockerfileSource != "inline" || saved.DockerfileInline != inlineContent {
		t.Fatalf("takeover dockerfile source not persisted: %+v, %v", saved, err)
	}
	name, cpu, unsupported := "renamed", "1", "unsupported"
	replicas := 2
	for _, input := range []UpdateApplicationInput{
		{}, {Name: &name}, {DefaultReplicas: &replicas}, {CPULimit: &cpu},
		{RegistryType: &unsupported}, {RegistryType: &registryType, RegistryURL: &empty},
	} {
		if _, err := svc.Update(context.Background(), app.ID, input); err == nil || errx.Code(err) != 40001 {
			t.Fatalf("invalid change accepted: %+v, %v", input, err)
		}
	}
	saved, err = repo.FindByID(context.Background(), app.ID)
	if err != nil || saved.Name != app.Name || !reflect.DeepEqual(saved.Takeover, &binding) || saved.RegistryType != "" {
		t.Fatal("rejected changes altered the application")
	}
}
