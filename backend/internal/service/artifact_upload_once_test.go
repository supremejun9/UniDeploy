package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
)

// T7/A8 制品物理内容只写一次：上传全程 storage.Save 恰好一次，
// 失败/重试路径只清理本次上传自己的物理文件，不触碰他方对象。
// Reader 不保证可重复读（multipart 等），事务内重试重 Save 会拿到空内容，
// 落库 size/SHA256 与物理文件失真（投毒面：记录元数据不再可信）。

type capturedSave struct {
	key     string
	content []byte
}

// captureStorage 捕获每次 Save 的 key 与实际读到的字节、每次 Delete 的 key
type captureStorage struct {
	mu      sync.Mutex
	saves   []capturedSave
	deleted []string
}

func (f *captureStorage) Save(_ context.Context, key string, r io.Reader) (int64, string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, "", err
	}
	sum := sha256.Sum256(data)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves = append(f.saves, capturedSave{key: key, content: data})
	return int64(len(data)), hex.EncodeToString(sum[:]), nil
}

func (f *captureStorage) Open(_ context.Context, _ string) (io.ReadSeekCloser, error) {
	return nil, io.EOF
}

func (f *captureStorage) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *captureStorage) snapshot() ([]capturedSave, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]capturedSave(nil), f.saves...), append([]string(nil), f.deleted...)
}

type uploadOnceFixture struct {
	db      *gorm.DB
	repo    *repository.ArtifactRepository
	storage *captureStorage
}

func newUploadOnceFixture(t *testing.T) *uploadOnceFixture {
	t.Helper()
	db := testServiceDB(t)
	f := &uploadOnceFixture{
		db:      db,
		repo:    repository.NewArtifactRepository(db),
		storage: &captureStorage{},
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM artifacts WHERE repository_id IN (SELECT id FROM artifact_repositories WHERE name LIKE 'a8-once-%')`)
		db.Exec(`DELETE FROM artifact_repositories WHERE name LIKE 'a8-once-%'`)
	})
	return f
}

func (f *uploadOnceFixture) seedRepo(t *testing.T) *model.ArtifactRepository {
	t.Helper()
	repo := &model.ArtifactRepository{Name: "a8-once-" + uuid.NewString()[:8], CreatedBy: "test"}
	if err := f.db.Create(repo).Error; err != nil {
		t.Fatalf("种子仓库写入失败: %v", err)
	}
	return repo
}

func (f *uploadOnceFixture) seedArtifact(t *testing.T, repoID, fileName, version, key, content string) *model.Artifact {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	a := &model.Artifact{
		RepositoryID: repoID,
		FileName:     fileName,
		Version:      version,
		Size:         int64(len(content)),
		SHA256:       hex.EncodeToString(sum[:]),
		StorageKey:   key,
		UploadedBy:   "test",
	}
	if err := f.db.Create(a).Error; err != nil {
		t.Fatalf("种子制品写入失败: %v", err)
	}
	return a
}

// waitForArtifactsInsertLockWaiter 轮询 pg_stat_activity 直到出现阻塞在
// artifacts INSERT 上的锁等待会话（外部未提交重复行已占住唯一索引）——
// 确定性交错点；返回是否观察到
func waitForArtifactsInsertLockWaiter(t *testing.T, db *gorm.DB) bool {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query ILIKE '%INSERT INTO "artifacts"%'`).Scan(&n).Error; err == nil && n > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// assertSavedOnce 断言 Save 恰好一次且内容为期望字节
func assertSavedOnce(t *testing.T, f *uploadOnceFixture, wantContent string) capturedSave {
	t.Helper()
	saves, _ := f.storage.snapshot()
	if len(saves) != 1 {
		t.Fatalf("storage.Save 应恰好调用 1 次（Reader 不保证可重复读），实际 %d 次", len(saves))
	}
	if string(saves[0].content) != wantContent {
		t.Fatalf("落盘内容 = %q, want %q", saves[0].content, wantContent)
	}
	return saves[0]
}

// 注：不构造「已提交旧行 X + 未提交行 B 并存」的场景——部分唯一索引下二者
// 互斥（后插者立即 23505 或阻塞），物理上不可达；冲突重试路径由场景 C 覆盖。

// 场景 C：无已提交同名行，快速路径查重放行后落库撞上外部未提交行 →
// 唯一冲突转入覆盖路径重试。重试必须复用唯一一次 Save 的对象与元数据
// （不重消费 Reader），成功后清理被覆盖的 B 对象，最终成功
func TestArtifactFastPathConflictReusesSavedObject(t *testing.T) {
	f := newUploadOnceFixture(t)
	repo := f.seedRepo(t)

	extTx := f.db.Begin()
	if err := extTx.Create(&model.Artifact{
		RepositoryID: repo.ID,
		FileName:     "app.bin",
		Version:      "v1.0.0",
		StorageKey:   "old-key-b",
		UploadedBy:   "external",
	}).Error; err != nil {
		extTx.Rollback()
		t.Fatalf("外部未提交重复行写入失败: %v", err)
	}

	type uploadResult struct {
		art *model.Artifact
		err error
	}
	ch := make(chan uploadResult, 1)
	go func() {
		art, err := f.repoService().Upload(context.Background(), repo.ID, UploadArtifactInput{
			FileName:  "app.bin",
			Version:   "v1.0.0",
			Reader:    bytes.NewReader([]byte("NEW-CONTENT")),
			Overwrite: true,
		}, "admin-user")
		ch <- uploadResult{art, err}
	}()

	if !waitForArtifactsInsertLockWaiter(t, f.db) {
		extTx.Rollback()
		var state string
		select {
		case r := <-ch:
			state = "upload finished: " + fmt.Sprint(r.err)
		default:
			state = "upload still running"
		}
		_ = state
		t.Fatalf("10s 内未观察到上传 INSERT 阻塞在唯一索引上，交错点未达成（%s）", state)
	}
	if err := extTx.Commit().Error; err != nil {
		t.Fatalf("提交外部事务失败: %v", err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatalf("快速路径冲突转覆盖重试应收敛成功，实际 err=%v", r.err)
	}

	saved := assertSavedOnce(t, f, "NEW-CONTENT")
	if r.art.StorageKey != saved.key {
		t.Errorf("记录 StorageKey = %s, 应复用唯一一次 Save 的 key %s", r.art.StorageKey, saved.key)
	}
	sum := sha256.Sum256([]byte("NEW-CONTENT"))
	if r.art.Size != int64(len("NEW-CONTENT")) || r.art.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("size/SHA256 应与输入一致，实际 size=%d sha=%s", r.art.Size, r.art.SHA256)
	}
	_, deleted := f.storage.snapshot()
	sort.Strings(deleted)
	if strings.Join(deleted, ",") != "old-key-b" {
		t.Errorf("物理清理 = %v, want [old-key-b]（只清被覆盖的旧对象，本次文件保留）", deleted)
	}
	var active int64
	f.db.Model(&model.Artifact{}).
		Where("repository_id = ? AND file_name = ? AND version = ?", repo.ID, "app.bin", "v1.0.0").
		Count(&active)
	if active != 1 {
		t.Errorf("收敛后应仅 1 条活跃记录，实际 %d", active)
	}
}

// 场景 B：超过大小上限 → 413，只清理本次上传的物理文件，已提交旧行/旧对象完好
func TestArtifactOverLimitCleansOnlyOwnFile(t *testing.T) {
	f := newUploadOnceFixture(t)
	repo := f.seedRepo(t)
	old := f.seedArtifact(t, repo.ID, "app.bin", "v1.0.0", "old-key-x", "old-content")

	svc := f.repoService()
	svc.maxBytes = 4
	_, err := svc.Upload(context.Background(), repo.ID, UploadArtifactInput{
		FileName:  "big.bin",
		Version:   "v1.0.0",
		Reader:    bytes.NewReader([]byte("0123456789")),
		Overwrite: true,
	}, "admin-user")
	if errx.Code(err) != 41301 {
		t.Fatalf("超限上传应返回 41301，实际 err=%v", err)
	}
	saves, deleted := f.storage.snapshot()
	if len(saves) != 1 {
		t.Errorf("Save 应恰好 1 次，实际 %d 次", len(saves))
	}
	if len(deleted) != 1 || deleted[0] != saves[0].key || deleted[0] == "old-key-x" {
		t.Errorf("超限只应清理本次上传的物理文件，实际 deleted=%v", deleted)
	}
	var active int64
	f.db.Model(&model.Artifact{}).Where("id = ?", old.ID).Count(&active)
	if active != 1 {
		t.Errorf("超限失败不得影响已提交旧记录，活跃数=%d", active)
	}
}

// repoService 组装被测服务
func (f *uploadOnceFixture) repoService() *ArtifactService {
	return NewArtifactService(f.repo, nil, f.storage)
}
