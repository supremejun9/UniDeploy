package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/errx"
)

// [P0-2 & B5] 管理员保护（非 admin 不可删/降级 admin）、用户目录轻量搜索、
// 删除用户级联软删应用成员且成员列表过滤已软删用户
func TestWave1UserAdminProtectionAndDirectory(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	userRepo := NewUserRepository(db)
	roleRepo := NewRoleRepository(db)
	memberRepo := NewApplicationMemberRepository(db)

	nonAdmin := &model.User{Username: "w1-hr-" + suffix, Email: "hr-" + suffix + "@example.com", Role: model.RoleDeveloper}
	targetAdmin := &model.User{Username: "w1-adm-" + suffix, Email: "adm-" + suffix + "@example.com", Role: model.RoleAdmin}
	memberUser := &model.User{Username: "w1-mem-" + suffix, Email: "mem-" + suffix + "@example.com", Role: model.RoleDeveloper}
	for _, u := range []*model.User{nonAdmin, targetAdmin, memberUser} {
		if err := userRepo.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		uID := u.ID
		t.Cleanup(func() {
			db.Unscoped().Where("user_id = ?", uID).Delete(&model.ApplicationMember{})
			db.Unscoped().Where("user_id = ?", uID).Delete(&model.UserRole{})
			db.Unscoped().Delete(&model.User{}, "id = ?", uID)
		})
	}

	// 1. 非 admin 不得删除 admin 账号（403）
	if err := userRepo.DeleteProtected(ctx, targetAdmin.ID, nonAdmin.Username); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("非 admin 删除 admin 账号应返回 403，实际: %v", err)
	}

	// 2. 非 admin 不得降级 admin 账号（403）
	if _, _, err := roleRepo.SetUserRoles(ctx, targetAdmin.ID, []string{model.RoleDeveloper}, nonAdmin.Username); err == nil || errx.Code(err) != errx.Code(errx.Forbidden("")) {
		t.Fatalf("非 admin 降级 admin 账号应返回 403，实际: %v", err)
	}

	// 3. 轻量用户目录搜索按用户名/邮箱过滤，且排除软删用户
	opts, err := userRepo.SearchOptions(ctx, "mem-"+suffix, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts) != 1 || opts[0].ID != memberUser.ID || opts[0].Username != memberUser.Username {
		t.Fatalf("SearchOptions 结果不符: %+v", opts)
	}

	// 4. 删除用户级联软删 application_members，且 ListByApplication 过滤软删用户
	app := &model.Application{Name: "w1-mem-app-" + suffix, CreatedBy: targetAdmin.Username}
	if err := db.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("application_id = ?", app.ID).Delete(&model.ApplicationMember{})
		db.Unscoped().Delete(&model.Application{}, "id = ?", app.ID)
	})
	if err := memberRepo.Add(ctx, app.ID, memberUser.ID, model.AppMemberRoleMember); err != nil {
		t.Fatal(err)
	}
	if err := userRepo.DeleteProtected(ctx, memberUser.ID, targetAdmin.Username); err != nil {
		t.Fatalf("admin 删除普通用户失败: %v", err)
	}
	members, err := memberRepo.ListByApplication(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.UserID == memberUser.ID {
			t.Fatal("已软删用户不应出现在应用成员列表中")
		}
	}
	optsAfterDel, err := userRepo.SearchOptions(ctx, "mem-"+suffix, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(optsAfterDel) != 0 {
		t.Fatalf("软删用户不应出现在 SearchOptions 结果中: %+v", optsAfterDel)
	}
}
