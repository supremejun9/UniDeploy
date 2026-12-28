package repository

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
)

// TestRoleForAppIgnoresSoftDeletedApplication 验证 P2-6：
// 应用软删后 ProjectGroupRepository.RoleForApp 必须返回 ("", false, nil)，不得继续返回项目组继承角色。
func TestRoleForAppIgnoresSoftDeletedApplication(t *testing.T) {
	if err := crypto.Init("01234567890123456789012345678901"); err != nil {
		t.Fatal(err)
	}
	db, err := testdb.Open("ut_repo_project_group", nil)
	if err != nil {
		if testdb.IsMigrateError(err) {
			t.Fatal(err)
		}
		t.Skipf("跳过数据库测试（TEST_DB_URL 不可达）: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.ProjectGroup{}, &model.ProjectGroupMember{}, &model.Application{}); err != nil {
		t.Fatal(err)
	}

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	ctx := context.Background()
	suffix := model.NewUUID()[:6]
	user := &model.User{Username: "pg-u-" + suffix, Email: "pg-u-" + suffix + "@test.local", Role: model.RoleDeveloper}
	group := &model.ProjectGroup{Name: "pg-g-" + suffix, Code: "pgg" + suffix}
	if err := tx.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	app := &model.Application{Name: "pg-app-" + suffix, GitRepo: "https://git.local/a.git", ProjectID: &group.ID, CreatedBy: "admin"}
	if err := tx.Create(app).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewProjectGroupRepository(tx)
	if err := repo.AddMember(ctx, group.ID, user.ID, model.AppMemberRoleOwner); err != nil {
		t.Fatal(err)
	}

	role, ok, err := repo.RoleForApp(ctx, app.ID, user.ID)
	if err != nil || !ok || role != model.AppMemberRoleOwner {
		t.Fatalf("活跃应用应继承项目组角色 owner: role=%q ok=%v err=%v", role, ok, err)
	}

	// 软删应用后，RoleForApp 不得再返回继承角色
	if err := tx.Delete(app).Error; err != nil {
		t.Fatal(err)
	}
	roleAfter, okAfter, errAfter := repo.RoleForApp(ctx, app.ID, user.ID)
	if errAfter != nil || okAfter || roleAfter != "" {
		t.Fatalf("已软删应用不应返回继承角色: role=%q ok=%v err=%v", roleAfter, okAfter, errAfter)
	}
}
