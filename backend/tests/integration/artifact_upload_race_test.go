package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
)

type artifactProbe struct {
	svc     *service.ArtifactService
	repo    *model.ArtifactRepository
	rootDir string
}

func newArtifactProbe(t *testing.T, name string) *artifactProbe {
	t.Helper()
	rootDir := t.TempDir()
	storage, err := artifact.NewStorage("local", rootDir)
	if err != nil {
		t.Fatalf("初始化制品存储失败: %v", err)
	}
	svc := service.NewArtifactService(repository.NewArtifactRepository(testDB), repository.NewApplicationRepository(testDB), storage)
	repo, err := svc.CreateRepository(context.Background(), service.CreateArtifactRepoInput{Name: name}, "admin-user")
	if err != nil {
		t.Fatalf("创建制品仓库失败: %v", err)
	}
	return &artifactProbe{svc: svc, repo: repo, rootDir: rootDir}
}

func (p *artifactProbe) upload(t *testing.T, fileName, version, content string, overwrite bool) (*model.Artifact, error) {
	t.Helper()
	return p.svc.Upload(context.Background(), p.repo.ID, service.UploadArtifactInput{
		FileName:  fileName,
		Version:   version,
		Reader:    bytes.NewReader([]byte(content)),
		Overwrite: overwrite,
	}, "admin-user")
}

func (p *artifactProbe) activeCount(t *testing.T, fileName, version string) int64 {
	t.Helper()
	var n int64
	if err := testDB.Model(&model.Artifact{}).
		Where("repository_id = ? AND file_name = ? AND version = ?", p.repo.ID, fileName, version).
		Count(&n).Error; err != nil {
		t.Fatalf("查询制品记录失败: %v", err)
	}
	return n
}

// storedFiles 列出仓库存储目录下的物理文件数
func (p *artifactProbe) storedFiles(t *testing.T) int {
	t.Helper()
	entries, err := fs.ReadDir(os.DirFS(p.rootDir), p.repo.StoragePath)
	if err != nil {
		t.Fatalf("读取存储目录失败: %v", err)
	}
	return len(entries)
}

// 场景 1：并发上传同名同版本（非覆盖）→ 恰好 1 个成功，其余 409；
// 最终仅 1 条活跃记录、1 个物理文件，且内容与 SHA256 一致（防投毒语义不被并发窗口绕过）
func TestArtifactConcurrentUploadSameName(t *testing.T) {
	p := newArtifactProbe(t, "race-upload")

	const workers = 8
	results := make([]*model.Artifact, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = p.svc.Upload(context.Background(), p.repo.ID, service.UploadArtifactInput{
				FileName: "app.tar.gz",
				Version:  "v1.0.0",
				Reader:   bytes.NewReader([]byte(fmt.Sprintf("content-from-worker-%d", idx))),
			}, "admin-user")
		}(i)
	}
	wg.Wait()

	success := 0
	conflict := 0
	for _, err := range errs {
		switch {
		case err == nil:
			success++
		case errx.Code(err) == 40901:
			conflict++
		default:
			t.Fatalf("并发上传返回了非预期错误: %v", err)
		}
	}
	if success != 1 || conflict != workers-1 {
		t.Fatalf("并发上传应恰好 1 成功 %d 冲突，实际 success=%d conflict=%d", workers-1, success, conflict)
	}
	if n := p.activeCount(t, "app.tar.gz", "v1.0.0"); n != 1 {
		t.Fatalf("同名同版本应仅保留 1 条活跃记录，实际 %d", n)
	}
	if files := p.storedFiles(t); files != 1 {
		t.Fatalf("败者物理文件应全部回滚，应仅 1 个物理文件，实际 %d", files)
	}

	// 胜者记录的 SHA256 与物理文件内容一致（独立 key 布局下内容不被并发覆盖）
	var winner *model.Artifact
	for _, r := range results {
		if r != nil {
			winner = r
			break
		}
	}
	if winner == nil {
		t.Fatal("胜者记录缺失")
	}
	data, err := os.ReadFile(filepath.Join(p.rootDir, winner.StorageKey))
	if err != nil {
		t.Fatalf("读取胜者物理文件失败: %v", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != winner.SHA256 {
		t.Fatalf("SHA256 与物理内容不一致: 记录 %s，实际 %s", winner.SHA256, hex.EncodeToString(sum[:]))
	}
}

// 场景 2：覆盖上传 → 旧记录软删、旧物理文件被显式清理（独立 key 布局下不再隐式覆盖），
// 新记录指向新文件且内容为新版本
func TestArtifactOverwriteRemovesOldPhysicalFile(t *testing.T) {
	p := newArtifactProbe(t, "race-overwrite")

	first, err := p.upload(t, "app.bin", "v2.0.0", "first-content", false)
	if err != nil {
		t.Fatalf("首次上传失败: %v", err)
	}
	oldKey := first.StorageKey

	second, err := p.upload(t, "app.bin", "v2.0.0", "second-content", true)
	if err != nil {
		t.Fatalf("覆盖上传失败: %v", err)
	}
	if second.StorageKey == oldKey {
		t.Fatal("覆盖上传应生成新的独立 StorageKey")
	}
	if _, err := os.Stat(filepath.Join(p.rootDir, oldKey)); !os.IsNotExist(err) {
		t.Fatalf("旧物理文件应被清理，stat err=%v", err)
	}
	data, err := os.ReadFile(filepath.Join(p.rootDir, second.StorageKey))
	if err != nil {
		t.Fatalf("读取新物理文件失败: %v", err)
	}
	if string(data) != "second-content" {
		t.Fatalf("覆盖后内容不符: %s", data)
	}
	if n := p.activeCount(t, "app.bin", "v2.0.0"); n != 1 {
		t.Fatalf("覆盖后应仅 1 条活跃记录，实际 %d", n)
	}
	if files := p.storedFiles(t); files != 1 {
		t.Fatalf("覆盖后应仅 1 个物理文件，实际 %d", files)
	}
}

// 场景 3：软删后的记录不占用唯一索引，删除制品后可重新上传同名同版本
func TestArtifactReuploadAfterDelete(t *testing.T) {
	p := newArtifactProbe(t, "race-reupload")

	uploaded, err := p.upload(t, "pkg.zip", "v3.0.0", "payload", false)
	if err != nil {
		t.Fatalf("首次上传失败: %v", err)
	}
	if err := p.svc.Delete(context.Background(), uploaded.ID); err != nil {
		t.Fatalf("删除制品失败: %v", err)
	}
	reuploaded, err := p.upload(t, "pkg.zip", "v3.0.0", "payload-v2", false)
	if err != nil {
		t.Fatalf("删除后重传同名制品失败: %v", err)
	}
	if n := p.activeCount(t, "pkg.zip", "v3.0.0"); n != 1 {
		t.Fatalf("重传后应仅 1 条活跃记录，实际 %d", n)
	}
	if _, err := os.Stat(filepath.Join(p.rootDir, reuploaded.StorageKey)); err != nil {
		t.Fatalf("重传的物理文件应存在: %v", err)
	}
}

// 场景 4：串行非覆盖重名上传维持 409（查重快速路径回归）
func TestArtifactDuplicateUploadSerialConflict(t *testing.T) {
	p := newArtifactProbe(t, "race-serial")

	if _, err := p.upload(t, "same.jar", "v4.0.0", "a", false); err != nil {
		t.Fatalf("首次上传失败: %v", err)
	}
	_, err := p.upload(t, "same.jar", "v4.0.0", "b", false)
	if errx.Code(err) != 40901 {
		t.Fatalf("串行重复上传应 40901，实际 err=%v", err)
	}
}

// 场景 5：并发覆盖上传（overwrite=true，F-21 行锁路径）。
// 修复前「查重→软删旧记录→落库」无锁：并发覆盖交错时会误删他方刚提交的记录/文件，
// 出现多条活跃记录或多个孤儿物理文件；修复后仓库行锁串行化整个序列，
// 全部请求成功（后到者覆盖先到者的结果），终态恰好 1 条活跃记录、1 个物理文件，
// 且内容 SHA256 与库记录一致（无交织）
func TestArtifactConcurrentOverwriteUpload(t *testing.T) {
	p := newArtifactProbe(t, "race-overwrite-lock")

	const workers = 8
	errs := make([]error, workers)
	contents := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			contents[idx] = fmt.Sprintf("overwrite-content-%d", idx)
			_, errs[idx] = p.svc.Upload(context.Background(), p.repo.ID, service.UploadArtifactInput{
				FileName:  "app.bin",
				Version:   "v5.0.0",
				Reader:    bytes.NewReader([]byte(contents[idx])),
				Overwrite: true,
			}, "admin-user")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("覆盖上传 worker %d 不应失败（行锁串行化）: %v", i, err)
		}
	}
	if n := p.activeCount(t, "app.bin", "v5.0.0"); n != 1 {
		t.Fatalf("并发覆盖后应仅 1 条活跃记录，实际 %d", n)
	}
	if files := p.storedFiles(t); files != 1 {
		t.Fatalf("被覆盖的旧物理文件应全部清理，应仅 1 个物理文件，实际 %d", files)
	}

	// 幸存记录的内容必须与某个 worker 的写入内容一致（字节未交织）
	var art model.Artifact
	if err := testDB.Model(&model.Artifact{}).
		Where("repository_id = ? AND file_name = ? AND version = ?", p.repo.ID, "app.bin", "v5.0.0").
		First(&art).Error; err != nil {
		t.Fatalf("读取幸存记录失败: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(p.rootDir, art.StorageKey))
	if err != nil {
		t.Fatalf("读取物理文件失败: %v", err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != art.SHA256 {
		t.Fatalf("SHA256 与物理内容不一致: 记录 %s", art.SHA256)
	}
	matched := false
	for _, c := range contents {
		if string(data) == c {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("物理文件内容不属于任何 worker 写入，疑似字节交织: %q", string(data))
	}
}

// 场景 6：覆盖与非覆盖混合并发 → 终态仍收敛为 1 条活跃记录、1 个物理文件；
// 非覆盖请求的失败只允许 40901（快速路径 409 或唯一索引兜底冲突），不允许其他错误
func TestArtifactMixedOverwriteAndCreateConcurrent(t *testing.T) {
	p := newArtifactProbe(t, "race-mixed")

	const workers = 4
	var wg sync.WaitGroup
	errs := make([]error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = p.svc.Upload(context.Background(), p.repo.ID, service.UploadArtifactInput{
				FileName: "mix.bin",
				Version:  "v6.0.0",
				Reader:   bytes.NewReader([]byte(fmt.Sprintf("create-%d", idx))),
			}, "admin-user")
		}(i)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[workers+idx] = p.svc.Upload(context.Background(), p.repo.ID, service.UploadArtifactInput{
				FileName:  "mix.bin",
				Version:   "v6.0.0",
				Reader:    bytes.NewReader([]byte(fmt.Sprintf("overwrite-%d", idx))),
				Overwrite: true,
			}, "admin-user")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		switch {
		case err == nil:
		case errx.Code(err) == 40901:
		default:
			t.Fatalf("worker %d 返回非预期错误: %v", i, err)
		}
	}
	if n := p.activeCount(t, "mix.bin", "v6.0.0"); n != 1 {
		t.Fatalf("混合并发后应仅 1 条活跃记录，实际 %d", n)
	}
	if files := p.storedFiles(t); files != 1 {
		t.Fatalf("混合并发后应仅 1 个物理文件，实际 %d", files)
	}
	var art model.Artifact
	if err := testDB.Model(&model.Artifact{}).
		Where("repository_id = ? AND file_name = ? AND version = ?", p.repo.ID, "mix.bin", "v6.0.0").
		First(&art).Error; err != nil {
		t.Fatalf("读取幸存记录失败: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(p.rootDir, art.StorageKey))
	if err != nil {
		t.Fatalf("读取物理文件失败: %v", err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != art.SHA256 {
		t.Fatalf("SHA256 与物理内容不一致: 记录 %s", art.SHA256)
	}
}
