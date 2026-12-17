package service

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

func newArtifactDeleteTestService(t *testing.T) (*ArtifactService, *fakeArtifactStorage, *model.ArtifactRepository) {
	t.Helper()
	db := testServiceDB(t)
	storage := &fakeArtifactStorage{failFor: map[string]bool{}}
	svc := NewArtifactService(repository.NewArtifactRepository(db), repository.NewApplicationRepository(db), storage)
	repo := &model.ArtifactRepository{
		Name:        "ut-artifacts-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		StoragePath: "artifacts/ut",
		CreatedBy:   "ut",
	}
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("seed artifact repository: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.ArtifactRepository{})
		db.Unscoped().Where("repository_id = ?", repo.ID).Delete(&model.Artifact{})
	})
	return svc, storage, repo
}

// 生产就绪第 13 项：仓库删除同事务收敛子制品——软删后不可查询/下载，
// 存储键进入物理清理，清理失败不阻断删除（墓碑 GC 补偿）
func TestDeleteRepositoryConvergesArtifacts(t *testing.T) {
	svc, storage, repo := newArtifactDeleteTestService(t)
	db := testServiceDB(t)
	ctx := context.Background()

	art, err := svc.Upload(ctx, repo.ID, UploadArtifactInput{
		FileName: "app.tar.gz",
		Version:  "1.0.0",
		Reader:   strings.NewReader("payload"),
	}, "ut")
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}

	// 物理清理失败也必须完成软删（先收敛记录，物理清理可补偿）
	storage.mu.Lock()
	storage.failFor[art.StorageKey] = true
	storage.mu.Unlock()
	if err := svc.DeleteRepository(ctx, repo.ID); err != nil {
		t.Fatalf("仓库删除应成功（物理清理失败仅告警），实际: %v", err)
	}

	if _, _, err := svc.Download(ctx, art.ID); errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("仓库删除后制品下载应 404，实际: %v", err)
	}
	if _, err := svc.ListArtifacts(ctx, repo.ID, "", "", 1, 20); errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("仓库删除后列表应 404，实际: %v", err)
	}

	var row model.Artifact
	if err := db.Unscoped().Where("id = ?", art.ID).First(&row).Error; err != nil {
		t.Fatalf("制品行应保留（软删），实际: %v", err)
	}
	if !row.DeletedAt.Valid {
		t.Fatalf("制品行应为软删墓碑（供墓碑 GC 补偿），实际 deleted_at 为空")
	}

	// 再次删除：已软删仓库 → 404（不重复清理）
	if err := svc.DeleteRepository(ctx, repo.ID); errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("重复删除应 404，实际: %v", err)
	}
}

// 上传与删除竞争：仓库被并发删除后，锁内落库必须拒绝（不留已删仓库下的可见行）
func TestUploadRejectedAfterRepositoryDeleted(t *testing.T) {
	svc, _, repo := newArtifactDeleteTestService(t)
	ctx := context.Background()

	if err := svc.DeleteRepository(ctx, repo.ID); err != nil {
		t.Fatalf("删除仓库失败: %v", err)
	}
	_, err := svc.Upload(ctx, repo.ID, UploadArtifactInput{
		FileName: "late.tar.gz",
		Version:  "1.0.0",
		Reader:   strings.NewReader("late"),
	}, "ut")
	if errx.Code(err) != errx.Code(errx.NotFound("")) {
		t.Fatalf("已删仓库上传应 404，实际: %v", err)
	}

	// 仓储层锁门禁：仓库软删后锁内插入必须 ErrRecordNotFound
	artifact := &model.Artifact{RepositoryID: repo.ID, FileName: "race.tar.gz", Version: "1.0.0", StorageKey: "k", UploadedBy: "ut"}
	if err := repository.NewArtifactRepository(testServiceDB(t)).CreateArtifactLocked(ctx, artifact); err == nil {
		t.Fatalf("已删仓库锁内落库应失败，实际插入成功（可见悬挂行）")
	}
}

// R01 制品应用成员归属隔离：非成员对他人应用的制品列举/筛选/下载/删除/上传绑定/覆盖均被阻断，
// 未绑定应用的公共制品与成员自身应用的制品正常可见。
func TestArtifactR01ApplicationMemberIsolation(t *testing.T) {
	db := testServiceDB(t)
	ctx := context.Background()
	localStore, err := artifact.NewStorage("local", t.TempDir(), artifact.S3Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc := NewArtifactService(repository.NewArtifactRepository(db), repository.NewApplicationRepository(db), localStore)
	repo := &model.ArtifactRepository{
		Name:        "ut-artifacts-r01-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		StoragePath: "artifacts-r01",
		CreatedBy:   "ut",
	}
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("seed artifact repository: %v", err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", repo.ID).Delete(&model.ArtifactRepository{})
		db.Unscoped().Where("repository_id = ?", repo.ID).Delete(&model.Artifact{})
	})

	memberRepo := repository.NewApplicationMemberRepository(db)
	appRepo := repository.NewApplicationRepository(db)
	memberSvc := NewApplicationMemberService(memberRepo, appRepo, repository.NewDeploymentRepository(db), repository.NewPipelineRepository(db), repository.NewUserRepository(db))
	svc.SetMemberGate(memberSvc)

	suffix := model.NewUUID()[:8]
	appOwned := model.Application{Name: "ut-art-owned-" + suffix, CreatedBy: "admin"}
	appOther := model.Application{Name: "ut-art-other-" + suffix, CreatedBy: "admin"}
	if err := db.Create(&appOwned).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&appOther).Error; err != nil {
		t.Fatal(err)
	}
	userID := model.NewUUID()
	memberRow := model.ApplicationMember{ApplicationID: appOwned.ID, UserID: userID, Role: model.AppMemberRoleMember}
	if err := db.Create(&memberRow).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Where("id = ?", memberRow.ID).Delete(&model.ApplicationMember{})
		db.Unscoped().Where("id IN ?", []string{appOwned.ID, appOther.ID}).Delete(&model.Application{})
	})

	admin := ArtifactActor{UserID: "admin-id", IsAdmin: true}
	dev := ArtifactActor{UserID: userID, IsAdmin: false}

	// 准备 3 条制品：公共（无应用）、己方应用、他方应用
	pubArt, err := svc.UploadForActor(ctx, repo.ID, UploadArtifactInput{
		FileName: "common.tar.gz", Version: "1.0.0", Reader: strings.NewReader("pub"),
	}, "admin", admin)
	if err != nil {
		t.Fatal(err)
	}
	ownArt, err := svc.UploadForActor(ctx, repo.ID, UploadArtifactInput{
		FileName: "owned.tar.gz", Version: "1.0.0", ApplicationID: appOwned.ID, Reader: strings.NewReader("own"),
	}, "admin", admin)
	if err != nil {
		t.Fatal(err)
	}
	otherArt, err := svc.UploadForActor(ctx, repo.ID, UploadArtifactInput{
		FileName: "secret.tar.gz", Version: "1.0.0", ApplicationID: appOther.ID, Reader: strings.NewReader("secret"),
	}, "admin", admin)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 列表：非成员只看到公共 + 己方应用（共 2 条），看不到他方应用制品
	page, err := svc.ListArtifactsForActor(ctx, repo.ID, "", "", 1, 20, dev)
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	if page.Total != 2 {
		t.Fatalf("非成员应只看到 2 条制品（公共+己方），实际 %d", page.Total)
	}
	for _, item := range page.Items {
		if item.ID == otherArt.ID {
			t.Fatal("列表泄露了他方应用的制品")
		}
	}

	// 2. 指定他方 application_id 过滤 → 404
	if _, err := svc.ListArtifactsForActor(ctx, repo.ID, "", appOther.ID, 1, 20, dev); errx.Code(err) != 40401 {
		t.Fatalf("筛选他方应用制品应返回 40401，实际: %v", err)
	}

	// 3. 下载/删除他方应用制品 → 404
	if _, _, err := svc.DownloadForActor(ctx, otherArt.ID, dev); errx.Code(err) != 40401 {
		t.Fatalf("下载他方应用制品应返回 40401，实际: %v", err)
	}
	if err := svc.DeleteForActor(ctx, otherArt.ID, dev); errx.Code(err) != 40401 {
		t.Fatalf("删除他方应用制品应返回 40401，实际: %v", err)
	}

	// 4. 上传绑定到他方应用 / 覆盖他方应用同名制品 → 404
	if _, err := svc.UploadForActor(ctx, repo.ID, UploadArtifactInput{
		FileName: "inject.tar.gz", Version: "1.0.0", ApplicationID: appOther.ID, Reader: strings.NewReader("x"),
	}, "dev", dev); errx.Code(err) != 40401 {
		t.Fatalf("绑定他方应用上传应返回 40401，实际: %v", err)
	}
	if _, err := svc.UploadForActor(ctx, repo.ID, UploadArtifactInput{
		FileName: "secret.tar.gz", Version: "1.0.0", Overwrite: true, Reader: strings.NewReader("poison"),
	}, "dev", dev); errx.Code(err) != 40401 {
		t.Fatalf("覆盖他方应用制品应返回 40401，实际: %v", err)
	}

	// 5. 仓库含他方应用制品时，非成员不能整库删除 → 403
	if err := svc.DeleteRepositoryForActor(ctx, repo.ID, dev); errx.Code(err) != 40301 {
		t.Fatalf("删除含他方应用制品的仓库应返回 40301，实际: %v", err)
	}

	// 6. 成员可正常下载己方与公共制品，管理员可全量查看
	if _, r, err := svc.DownloadForActor(ctx, ownArt.ID, dev); err != nil {
		t.Fatalf("成员下载己方制品应成功: %v", err)
	} else {
		_ = r.Close()
	}
	if _, r, err := svc.DownloadForActor(ctx, pubArt.ID, dev); err != nil {
		t.Fatalf("成员下载公共制品应成功: %v", err)
	} else {
		_ = r.Close()
	}
	adminPage, err := svc.ListArtifactsForActor(ctx, repo.ID, "", "", 1, 20, admin)
	if err != nil || adminPage.Total != 3 {
		t.Fatalf("管理员应看到全部 3 条制品，实际 total=%v err=%v", adminPage, err)
	}
}
