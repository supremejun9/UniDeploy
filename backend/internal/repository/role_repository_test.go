package repository

import (
	"context"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
)

// 有效角色并集：无显式分配回退主角色；显式多角色取全部未软删角色名；
// 主角色非 admin 但显式角色含 admin 时，事务内 admin 判定应命中
func TestRoleRepositoryEffectiveRoles(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	suffix := time.Now().Format("150405.000000000")
	user := &model.User{Username: "ut-eff-roles-" + suffix, Role: model.RoleDeveloper}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("user_id = ?", user.ID).Delete(&model.UserRole{})
		db.Unscoped().Where("id = ?", user.ID).Delete(&model.User{})
	})
	repo := NewRoleRepository(db)

	// 无显式分配：回退内置主角色
	roles, err := repo.EffectiveRoles(ctx, user.ID)
	if err != nil {
		t.Fatalf("EffectiveRoles 失败: %v", err)
	}
	if len(roles) != 1 || roles[0] != model.RoleDeveloper {
		t.Fatalf("无显式分配应回退主角色 developer: %v", roles)
	}

	var adminRole model.Role
	if err := db.Where("name = ?", model.RoleAdmin).First(&adminRole).Error; err != nil {
		adminRole = model.Role{Name: model.RoleAdmin, IsSystem: true, Permissions: model.StringList(model.AllPermissions)}
		if cerr := db.Create(&adminRole).Error; cerr != nil {
			t.Fatalf("创建 admin 角色失败: %v", cerr)
		}
		t.Cleanup(func() { db.Unscoped().Where("id = ?", adminRole.ID).Delete(&model.Role{}) })
	}
	devRole := model.Role{Name: "ut-eff-dev-" + suffix, Permissions: model.StringList{model.PermApplicationsView}}
	if err := db.Create(&devRole).Error; err != nil {
		t.Fatalf("创建自定义角色失败: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Where("id = ?", devRole.ID).Delete(&model.Role{}) })

	// 显式多角色：主角色写到首个角色（developer 自定义角色），第二角色 admin
	if _, _, err := repo.SetUserRoles(ctx, user.ID, []string{devRole.Name, model.RoleAdmin}, "ut-operator"); err != nil {
		t.Fatalf("SetUserRoles 失败: %v", err)
	}
	roles, err = repo.EffectiveRoles(ctx, user.ID)
	if err != nil {
		t.Fatalf("EffectiveRoles 失败: %v", err)
	}
	got := map[string]bool{}
	for _, r := range roles {
		got[r] = true
	}
	if len(roles) != 2 || !got[devRole.Name] || !got[model.RoleAdmin] {
		t.Fatalf("多角色并集不符: %v", roles)
	}
	ok, err := effectiveRoleAllowedTx(db, user.ID, model.RoleAdmin)
	if err != nil || !ok {
		t.Fatalf("多角色含 admin 应判定命中: ok=%v err=%v", ok, err)
	}
	perms, err := repo.EffectivePermissions(ctx, user.ID)
	if err != nil {
		t.Fatalf("EffectivePermissions 失败: %v", err)
	}
	if _, has := perms[model.PermUsersManage]; !has {
		t.Fatalf("admin 并集应包含 users:manage: %v", perms)
	}
}
