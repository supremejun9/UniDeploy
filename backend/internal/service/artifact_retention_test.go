package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
)

// P0-A D2/4.6：制品物理清理闭环——
// 4.6 删除先软删后物理清理（物理失败不阻塞记录删除，GC 兜底）；
// D2 TTL 清理同步物理删除；墓碑（已软删记录）定期对账 GC。

// fakeArtifactStorage 可控失败的制品存储桩
var errFakeStorageFailure = errors.New("fake storage failure")

type fakeArtifactStorage struct {
	mu      sync.Mutex
	deleted []string
	failFor map[string]bool
}

func (f *fakeArtifactStorage) Save(_ context.Context, _ string, _ io.Reader) (int64, string, error) {
	return 0, "", nil
}

func (f *fakeArtifactStorage) Open(_ context.Context, _ string) (io.ReadSeekCloser, error) {
	return nil, io.EOF
}

func (f *fakeArtifactStorage) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failFor[key] {
		return errFakeStorageFailure
	}
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *fakeArtifactStorage) deletedKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

type artifactRetentionFixture struct {
	db      *gorm.DB
	repo    *repository.ArtifactRepository
	storage *fakeArtifactStorage
}

func newArtifactRetentionFixture(t *testing.T) *artifactRetentionFixture {
	t.Helper()
	db := testServiceDB(t)
	f := &artifactRetentionFixture{
		db:      db,
		repo:    repository.NewArtifactRepository(db),
		storage: &fakeArtifactStorage{failFor: map[string]bool{}},
	}
	t.Cleanup(func() {
		db.Exec("DELETE FROM artifacts WHERE repository_id IN (SELECT id FROM artifact_repositories WHERE name LIKE 'p0a-ttl-%')")
		db.Exec("DELETE FROM artifact_repositories WHERE name LIKE 'p0a-ttl-%'")
	})
	return f
}

func (f *artifactRetentionFixture) seedRepo(t *testing.T) *model.ArtifactRepository {
	t.Helper()
	repo := &model.ArtifactRepository{Name: "p0a-ttl-" + uuid.NewString()[:8], CreatedBy: "test"}
	if err := f.db.Create(repo).Error; err != nil {
		t.Fatalf("种子仓库写入失败: %v", err)
	}
	return repo
}

func (f *artifactRetentionFixture) seedArtifact(t *testing.T, repoID, key string, createdAt time.Time) *model.Artifact {
	t.Helper()
	a := &model.Artifact{
		RepositoryID: repoID,
		FileName:     key + ".bin",
		Version:      "1.0.0",
		StorageKey:   key,
		UploadedBy:   "test",
		CreatedAt:    createdAt,
	}
	if err := f.db.Create(a).Error; err != nil {
		t.Fatalf("种子制品写入失败: %v", err)
	}
	return a
}

// 4.6：物理删除失败不得阻塞记录软删——记录先删（用户意图达成、在途互斥释放），
// 物理清理失败降级为告警，残留对象由墓碑 GC 兜底
func TestArtifactDeleteSoftDeletesBeforePhysical(t *testing.T) {
	f := newArtifactRetentionFixture(t)
	repo := f.seedRepo(t)
	a := f.seedArtifact(t, repo.ID, "p0a/fail-del.bin", time.Now())
	f.storage.failFor[a.StorageKey] = true

	svc := NewArtifactService(f.repo, nil, f.storage)
	if err := svc.Delete(context.Background(), a.ID); err != nil {
		t.Fatalf("Delete() error = %v（物理失败不应阻塞记录删除）", err)
	}

	var tombstone model.Artifact
	err := f.db.Unscoped().Where("id = ?", a.ID).First(&tombstone).Error
	if err != nil {
		t.Fatalf("记录应仍存在（软删墓碑）: %v", err)
	}
	if tombstone.DeletedAt.Time.IsZero() {
		t.Error("记录应已软删（deleted_at 非零）")
	}
}

// 4.6 正常路径：软删 + 物理删除都执行
func TestArtifactDeletePhysicallyRemovesObject(t *testing.T) {
	f := newArtifactRetentionFixture(t)
	repo := f.seedRepo(t)
	a := f.seedArtifact(t, repo.ID, "p0a/ok-del.bin", time.Now())

	svc := NewArtifactService(f.repo, nil, f.storage)
	if err := svc.Delete(context.Background(), a.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if got := f.storage.deletedKeys(); len(got) != 1 || got[0] != a.StorageKey {
		t.Errorf("物理删除调用 = %v, want [%s]", got, a.StorageKey)
	}
}

// D2：TTL 清理（CleanArtifacts）必须同步物理删除本批软删记录的对象
func TestCleanArtifactsPhysicallyDeletesKeys(t *testing.T) {
	f := newArtifactRetentionFixture(t)
	repo := f.seedRepo(t)
	old1 := f.seedArtifact(t, repo.ID, "p0a/old-1.bin", time.Now().Add(-100*24*time.Hour))
	old2 := f.seedArtifact(t, repo.ID, "p0a/old-2.bin", time.Now().Add(-95*24*time.Hour))
	f.seedArtifact(t, repo.ID, "p0a/fresh.bin", time.Now())

	ret := NewRetentionService(nil, nil, f.repo, nil, nil, nil, f.storage)
	n, err := ret.CleanArtifacts(context.Background(), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("CleanArtifacts() error = %v", err)
	}
	if n != 2 {
		t.Fatalf("软删数 = %d, want 2", n)
	}
	deleted := strings.Join(f.storage.deletedKeys(), ",")
	for _, key := range []string{old1.StorageKey, old2.StorageKey} {
		if !strings.Contains(deleted, key) {
			t.Errorf("物理删除缺失 %s（deleted=%s）", key, deleted)
		}
	}
	if strings.Contains(deleted, "fresh") {
		t.Error("未过期制品不应被物理删除")
	}
}

// D2 GC：墓碑（软删超宽限期）对账——物理删除成功后墓碑行硬删；
// 物理失败保留墓碑等下轮重试
func TestGcArtifactTombstones(t *testing.T) {
	f := newArtifactRetentionFixture(t)
	repo := f.seedRepo(t)
	old := time.Now().Add(-48 * time.Hour)
	gone := f.seedArtifact(t, repo.ID, "p0a/tomb-ok.bin", old)
	failed := f.seedArtifact(t, repo.ID, "p0a/tomb-fail.bin", old)
	live := f.seedArtifact(t, repo.ID, "p0a/tomb-live.bin", old)
	fresh := f.seedArtifact(t, repo.ID, "p0a/tomb-fresh.bin", time.Now().Add(-1*time.Hour))
	// 两枚墓碑 + 一枚存活 + 一枚未到宽限期
	if err := f.db.Model(&model.Artifact{}).Where("id IN ?", []string{gone.ID, failed.ID}).
		Update("deleted_at", old).Error; err != nil {
		t.Fatalf("制造墓碑失败: %v", err)
	}
	f.storage.failFor[failed.StorageKey] = true

	ret := NewRetentionService(nil, nil, f.repo, nil, nil, nil, f.storage)
	gc, err := ret.GcArtifactTombstones(context.Background())
	if err != nil {
		t.Fatalf("GcArtifactTombstones() error = %v", err)
	}
	if gc != 1 {
		t.Errorf("GC 数 = %d, want 1（仅物理删除成功者硬删）", gc)
	}

	var count int64
	f.db.Unscoped().Model(&model.Artifact{}).Where("id = ?", gone.ID).Count(&count)
	if count != 0 {
		t.Error("物理删除成功的墓碑应硬删")
	}
	f.db.Unscoped().Model(&model.Artifact{}).Where("id = ?", failed.ID).Count(&count)
	if count != 1 {
		t.Error("物理删除失败的墓碑应保留等下轮重试")
	}
	var liveRow model.Artifact
	if err := f.db.Where("id = ?", live.ID).First(&liveRow).Error; err != nil {
		t.Fatalf("存活记录不应被 GC: %v", err)
	}
	var freshCount int64
	f.db.Unscoped().Model(&model.Artifact{}).Where("id = ?", fresh.ID).Count(&freshCount)
	if freshCount != 1 {
		t.Error("未到宽限期的墓碑不应被 GC")
	}
}
