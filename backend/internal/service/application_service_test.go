package service

import (
	"context"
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
	t.Cleanup(func() { _ = svc.Delete(context.Background(), app.ID) })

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

func TestTakeoverApplicationRepositoryEditing(t *testing.T) {
	db := testServiceDB(t)
	if err := db.AutoMigrate(&model.Application{}); err != nil {
		t.Fatal(err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	repo := repository.NewApplicationRepository(tx)
	binding := model.TakeoverBinding{Status: "registered", RepoURL: "https://git.example/config.git", Revision: "master", ChartPath: "templates/generic", ValuesPath: "apps/repo-edit/values.yaml", Namespace: "existing-namespace"}
	app := model.Application{Name: "repo-edit", CreatedBy: "admin", Takeover: &binding}
	if err := repo.Create(context.Background(), &app); err != nil {
		t.Fatal(err)
	}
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
	name, dockerfile, cpu, unsupported := "renamed", "/Otherfile", "1", "unsupported"
	replicas := 2
	for _, input := range []UpdateApplicationInput{
		{}, {Name: &name}, {DockerfilePath: &dockerfile}, {DefaultReplicas: &replicas}, {CPULimit: &cpu},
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
