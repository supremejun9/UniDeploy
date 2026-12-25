package integration

import (
	"sort"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/database"
)

func sortedCopy(list model.StringList) []string {
	out := make([]string, len(list))
	copy(out, list)
	sort.Strings(out)
	return out
}

func rolePermissions(t *testing.T, name string) model.StringList {
	t.Helper()
	var role model.Role
	if err := testDB.Where("name = ?", name).First(&role).Error; err != nil {
		t.Fatalf("查询角色 %s 失败: %v", name, err)
	}
	return role.Permissions
}

// 场景：存量库中内置角色缺少升级新增的权限节点（模拟升级前旧数据），
// SeedSystemRoles 启动回填后内置权限补齐、自定义权限保留，且重复执行幂等
func TestSeedSystemRolesBackfillsPermissions(t *testing.T) {
	// 模拟旧版本数据：admin 缺少多个现行权限节点，但保留一条历史自定义权限
	legacy := model.StringList{model.PermApplicationsView, model.PermDeploymentsView, "legacy:custom"}
	if err := testDB.Model(&model.Role{}).Where("name = ?", model.RoleAdmin).Update("permissions", legacy).Error; err != nil {
		t.Fatalf("构造旧版权限数据失败: %v", err)
	}

	if err := database.SeedSystemRoles(testDB); err != nil {
		t.Fatalf("Seed 回填失败: %v", err)
	}

	got := rolePermissions(t, model.RoleAdmin)
	set := map[string]struct{}{}
	for _, p := range got {
		set[p] = struct{}{}
	}
	// 内置权限节点全部补齐
	for _, p := range model.BuiltinPermissions(model.RoleAdmin) {
		if _, ok := set[p]; !ok {
			t.Fatalf("内置权限 %s 未回填至 admin 角色", p)
		}
	}
	// 自定义权限不被回收（只增不减）
	if _, ok := set["legacy:custom"]; !ok {
		t.Fatal("历史自定义权限不应被 Seed 回收回填逻辑删除")
	}

	// 幂等：再次 Seed 前后权限集合不变
	afterFirst := sortedCopy(got)
	if err := database.SeedSystemRoles(testDB); err != nil {
		t.Fatalf("重复 Seed 失败: %v", err)
	}
	afterSecond := sortedCopy(rolePermissions(t, model.RoleAdmin))
	if len(afterFirst) != len(afterSecond) {
		t.Fatalf("重复 Seed 后权限数量应不变，实际 %d → %d", len(afterFirst), len(afterSecond))
	}
	for i := range afterFirst {
		if afterFirst[i] != afterSecond[i] {
			t.Fatalf("重复 Seed 后权限集合发生变化: %v → %v", afterFirst, afterSecond)
		}
	}

	// 恢复 admin 完整内置权限，避免污染其他用例
	full := model.StringList(model.BuiltinPermissions(model.RoleAdmin))
	if err := testDB.Model(&model.Role{}).Where("name = ?", model.RoleAdmin).Update("permissions", full).Error; err != nil {
		t.Fatalf("恢复 admin 权限失败: %v", err)
	}
}

// 场景：全新库（角色不存在）Seed 创建全部内置角色；重复执行不重复创建
func TestSeedSystemRolesCreatesOnce(t *testing.T) {
	// TestMain 已 seed：此处只断言四个内置角色存在且 is_system
	for _, name := range []string{model.RoleAdmin, model.RoleOps, model.RoleDeveloper, model.RoleQA} {
		var role model.Role
		if err := testDB.Where("name = ?", name).First(&role).Error; err != nil {
			t.Fatalf("内置角色 %s 不存在: %v", name, err)
		}
		if !role.IsSystem {
			t.Fatalf("内置角色 %s 应标记 is_system", name)
		}
	}
	var count int64
	testDB.Model(&model.Role{}).Where("is_system = ?", true).Count(&count)
	if count != 4 {
		t.Fatalf("内置角色应恰为 4 个，实际 %d", count)
	}

	// 重复 Seed 不产生重复角色
	if err := database.SeedSystemRoles(testDB); err != nil {
		t.Fatalf("重复 Seed 失败: %v", err)
	}
	testDB.Model(&model.Role{}).Where("is_system = ?", true).Count(&count)
	if count != 4 {
		t.Fatalf("重复 Seed 后内置角色应仍为 4 个，实际 %d", count)
	}
}
