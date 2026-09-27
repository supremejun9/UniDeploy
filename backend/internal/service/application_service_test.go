package service

import (
	"context"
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
	if err := svc.Delete(ctx, app.ID); err == nil || errx.Code(err) != errx.Code(errx.Conflict("")) {
		t.Fatalf("registered 接管应用应拒绝删除,实际: %v", err)
	}

	rolled := model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-x", Namespace: "ns", ArgoCDApplication: "ut-tk-del-zh"}
	if err := db.Model(app).Select("takeover").Updates(&model.Application{Takeover: &rolled}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, app.ID); err != nil {
		t.Fatalf("rolled_back 应用应允许删除释放应用名: %v", err)
	}
	if exists, _ := svc.apps.ExistsByName(ctx, "ut-tk-del", ""); exists {
		t.Fatal("删除后应用名应已释放")
	}
}
