package repository

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestBuildCredentialRepositoryCRUD(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.BuildCredential{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBuildCredentialRepository(db)

	const plainSecret = "<settings>secret-content</settings>"
	cred := &model.BuildCredential{
		Name:      "ut-nexus-maven",
		Type:      model.BuildCredentialTypeMavenSettings,
		Secret:    plainSecret,
		Remarks:   "单测夹具",
		CreatedBy: "ut",
	}
	if err := repo.Create(context.Background(), cred); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(cred) })

	// 加密往返：落库为密文，读出为明文
	var rawSecret string
	if err := db.Raw("SELECT secret FROM build_credentials WHERE id = ?", cred.ID).Scan(&rawSecret).Error; err != nil {
		t.Fatalf("读取原始密文失败: %v", err)
	}
	if rawSecret == plainSecret {
		t.Fatalf("Secret 未加密落库")
	}
	got, err := repo.FindByID(context.Background(), cred.ID)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if got.Secret != plainSecret {
		t.Fatalf("解密回读不一致: %q", got.Secret)
	}

	// 重名拦截
	exists, err := repo.ExistsByName(context.Background(), "ut-nexus-maven", "")
	if err != nil {
		t.Fatalf("ExistsByName 失败: %v", err)
	}
	if !exists {
		t.Fatal("同名凭证应存在")
	}
	exists, err = repo.ExistsByName(context.Background(), "ut-nexus-maven", cred.ID)
	if err != nil || exists {
		t.Fatalf("排除自身后不应存在: exists=%v err=%v", exists, err)
	}

	// 更新与软删
	got.Remarks = "已更新"
	if err := repo.Update(context.Background(), got); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	if err := repo.Delete(context.Background(), cred.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := repo.FindByID(context.Background(), cred.ID); err != model.ErrBuildCredentialNotFound {
		t.Fatalf("软删后应返回 NotFound，实际: %v", err)
	}
}

func TestBuildCredentialRepositoryFindByIDs(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.BuildCredential{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBuildCredentialRepository(db)

	ids := make([]string, 0, 2)
	for _, name := range []string{"ut-bc-batch-a", "ut-bc-batch-b"} {
		cred := &model.BuildCredential{Name: name, Type: model.BuildCredentialTypeNpmrc, Secret: "token", CreatedBy: "ut"}
		if err := repo.Create(context.Background(), cred); err != nil {
			t.Fatalf("创建失败: %v", err)
		}
		ids = append(ids, cred.ID)
		t.Cleanup(func() { _ = db.Unscoped().Delete(cred) })
	}

	got, err := repo.FindByIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("批量查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应命中 2 条，实际 %d", len(got))
	}
	if empty, err := repo.FindByIDs(context.Background(), nil); err != nil || len(empty) != 0 {
		t.Fatalf("空入参应返回空: %v %v", empty, err)
	}
}

func TestBuildCredentialRepositoryCountBoundPipelines(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBuildCredentialRepository(db)

	credID := "11111111-2222-3333-4444-555555555555"
	otherID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	app := &model.Application{Name: "ut-bc-bound-app", GitRepo: "https://git.example.com/team/app", CreatedBy: "ut"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(app) })
	pl := &model.Pipeline{
		ApplicationID: app.ID,
		JenkinsJob:    "ut-bc-job",
		NativeConfig:  model.ParamMap{"build_credential_ids": otherID + "," + credID},
	}
	if err := db.Create(pl).Error; err != nil {
		t.Fatalf("创建流水线失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(pl) })

	n, err := repo.CountBoundPipelines(context.Background(), credID)
	if err != nil {
		t.Fatalf("CountBoundPipelines 失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("列表中段绑定应命中 1，实际 %d", n)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), "ffffffff-0000-0000-0000-000000000000"); err != nil || n != 0 {
		t.Fatalf("未绑定凭证应返回 0: n=%d err=%v", n, err)
	}

	// 软删流水线不计为绑定：应用删除级联软删后，残留绑定不得锁死凭证删除
	if err := db.Delete(pl).Error; err != nil {
		t.Fatalf("软删流水线失败: %v", err)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), credID); err != nil || n != 0 {
		t.Fatalf("软删流水线不应计入绑定: n=%d err=%v", n, err)
	}
}
