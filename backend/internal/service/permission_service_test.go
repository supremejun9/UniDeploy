package service

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// IsAdmin 按有效角色并集判定：主角色 admin、显式多角色含 admin 均为 true；
// 非法用户 ID 与普通角色为 false（前端据此替代硬编码 role === 'admin'）
func TestPermissionServiceIsAdmin(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	svc := NewPermissionService(repository.NewRoleRepository(db))

	if ok, err := svc.IsAdmin(ctx, "not-a-uuid"); err != nil || ok {
		t.Fatalf("非法 userID 应返回 false,nil: ok=%v err=%v", ok, err)
	}

	suffix := time.Now().Format("150405.000000000")
	devUser := &model.User{Username: "ut-role-dev-" + suffix, Role: model.RoleDeveloper}
	adminUser := &model.User{Username: "ut-role-admin-" + suffix, Role: model.RoleAdmin}
	if err := db.Create(devUser).Error; err != nil {
		t.Fatalf("创建普通用户失败: %v", err)
	}
	if err := db.Create(adminUser).Error; err != nil {
		t.Fatalf("创建管理员用户失败: %v", err)
	}
	devRole := model.Role{Name: "ut-role-custom-" + suffix, Permissions: model.StringList{model.PermApplicationsView}}
	if err := db.Create(&devRole).Error; err != nil {
		t.Fatalf("创建自定义角色失败: %v", err)
	}
	var adminRole model.Role
	createdAdmin := false
	if err := db.Where("name = ?", model.RoleAdmin).First(&adminRole).Error; err != nil {
		adminRole = model.Role{Name: model.RoleAdmin, IsSystem: true, Permissions: model.StringList(model.AllPermissions)}
		if cerr := db.Create(&adminRole).Error; cerr != nil {
			t.Fatalf("创建 admin 角色失败: %v", cerr)
		}
		createdAdmin = true
	}
	t.Cleanup(func() {
		db.Unscoped().Where("user_id IN ?", []string{devUser.ID, adminUser.ID}).Delete(&model.UserRole{})
		db.Unscoped().Where("id IN ?", []string{devUser.ID, adminUser.ID}).Delete(&model.User{})
		db.Unscoped().Where("id = ?", devRole.ID).Delete(&model.Role{})
		if createdAdmin {
			db.Unscoped().Where("id = ?", adminRole.ID).Delete(&model.Role{})
		}
	})

	if ok, err := svc.IsAdmin(ctx, devUser.ID); err != nil || ok {
		t.Fatalf("developer 不应判为管理员: ok=%v err=%v", ok, err)
	}
	if ok, err := svc.IsAdmin(ctx, adminUser.ID); err != nil || !ok {
		t.Fatalf("主角色 admin 应判为管理员: ok=%v err=%v", ok, err)
	}

	// 主角色非 admin，但显式多角色包含 admin：有效角色并集命中
	if _, _, err := repository.NewRoleRepository(db).SetUserRoles(ctx, devUser.ID, []string{devRole.Name, model.RoleAdmin}, "ut-operator"); err != nil {
		t.Fatalf("SetUserRoles 失败: %v", err)
	}
	if ok, err := svc.IsAdmin(ctx, devUser.ID); err != nil || !ok {
		t.Fatalf("显式多角色含 admin 应判为管理员: ok=%v err=%v", ok, err)
	}
}
