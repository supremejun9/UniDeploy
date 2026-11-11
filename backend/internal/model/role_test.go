package model

import "testing"

// 5.4：BuiltinPermissions 对未知角色必须 fail-closed（返回空权限集），
// 而非回退 developer 全套权限——未知角色只可能来自数据旁路（直改库/JWT 篡改），
// fail-open 会让旁路身份拿到与 developer 等同的全功权限
func TestBuiltinPermissionsUnknownRoleFailsClosed(t *testing.T) {
	for _, role := range []string{"", "unknown-role", "superadmin", "root; drop table users"} {
		if perms := BuiltinPermissions(role); len(perms) > 0 {
			t.Errorf("未知角色 %q 应返回空权限集（fail-closed），实际返回 %d 项: %v", role, len(perms), perms)
		}
	}
	// 内置角色映射不受影响
	if perms := BuiltinPermissions(RoleDeveloper); len(perms) == 0 {
		t.Error("developer 内置权限不应为空")
	}
	if perms := BuiltinPermissions(RoleAdmin); len(perms) == 0 {
		t.Error("admin 内置权限不应为空")
	}
}
