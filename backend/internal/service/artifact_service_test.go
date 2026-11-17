package service

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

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
