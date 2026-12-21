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
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}, &model.PipelineNode{}); err != nil {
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

	// S2-C：DAG buildkit 节点以 JSON 数组引用的凭证也应纳入引用计数
	dagNode := &model.PipelineNode{
		PipelineID: pl.ID,
		NodeName:   "build-img",
		NodeType:   model.NodeTypeBuildKit,
		Config:     model.JSONMap{"build_credential_ids": []any{credID, otherID}},
	}
	if err := db.Create(dagNode).Error; err != nil {
		t.Fatalf("创建 DAG 节点失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Unscoped().Delete(dagNode) })

	n, err := repo.CountBoundPipelines(context.Background(), credID)
	if err != nil {
		t.Fatalf("CountBoundPipelines 失败: %v", err)
	}
	if n != 2 {
		t.Fatalf("流水线与 DAG 节点双处引用应合计命中 2，实际 %d", n)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), "ffffffff-0000-0000-0000-000000000000"); err != nil || n != 0 {
		t.Fatalf("未绑定凭证应返回 0: n=%d err=%v", n, err)
	}

	// 归档 DAG 节点后仅剩流水线引用；再软删流水线后归零
	if err := db.Model(dagNode).Update("archived", true).Error; err != nil {
		t.Fatalf("归档 DAG 节点失败: %v", err)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), credID); err != nil || n != 1 {
		t.Fatalf("归档节点不应计入绑定，应余 1，实际 n=%d err=%v", n, err)
	}
	if err := db.Delete(pl).Error; err != nil {
		t.Fatalf("软删流水线失败: %v", err)
	}
	if n, err := repo.CountBoundPipelines(context.Background(), credID); err != nil || n != 0 {
		t.Fatalf("软删流水线与归档节点不应计入绑定: n=%d err=%v", n, err)
	}
}

// S2-B：FindGitTokenByHost 大小写不敏感匹配 git_token，忽略非 git_token 类型
func TestBuildCredentialRepositoryFindGitTokenByHost(t *testing.T) {
	db := repoTestDB(t)
	if err := db.AutoMigrate(&model.BuildCredential{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	repo := NewBuildCredentialRepository(db)
	ctx := context.Background()

	suffix := model.NewUUID()[:8]
	host := "GitLab-" + suffix + ".example.com"
	maven := &model.BuildCredential{Name: "ut-maven-" + suffix, Type: model.BuildCredentialTypeMavenSettings, Secret: "<s/>", Host: host, CreatedBy: "ut"}
	gitCred := &model.BuildCredential{Name: "ut-git-" + suffix, Type: model.BuildCredentialTypeGitToken, Secret: "glpat-unified", Host: host, CreatedBy: "ut"}
	for _, c := range []*model.BuildCredential{maven, gitCred} {
		if err := repo.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Unscoped().Delete(c) })
	}

	got, err := repo.FindGitTokenByHost(ctx, "gitlab-"+suffix+".example.com")
	if err != nil {
		t.Fatalf("FindGitTokenByHost 失败: %v", err)
	}
	if got == nil || got.ID != gitCred.ID || got.Secret != "glpat-unified" {
		t.Fatalf("应大小写不敏感命中 git_token，实际 %+v", got)
	}
	missing, err := repo.FindGitTokenByHost(ctx, "no-such-"+suffix+".example.com")
	if err != nil || missing != nil {
		t.Fatalf("未匹配 host 应返回 (nil, nil)，实际 (%+v, %v)", missing, err)
	}
}
