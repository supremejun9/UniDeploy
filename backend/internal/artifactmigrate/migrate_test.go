package artifactmigrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/unideploy/unideploy/internal/artifact"
)

// fakeStore 内存对象存储：模拟目标桶（Save/Open/Delete 全内存，无网络）
type fakeStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newFakeStore() *fakeStore {
	return &fakeStore{objects: map[string][]byte{}}
}

func (f *fakeStore) Save(_ context.Context, key string, r io.Reader) (int64, string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = data
	return int64(len(data)), sha256Hex(data), nil
}

func (f *fakeStore) Open(_ context.Context, key string) (io.ReadSeekCloser, error) {
	f.mu.Lock()
	data, ok := f.objects[key]
	f.mu.Unlock()
	if !ok {
		return nil, os.ErrNotExist
	}
	return &nopSeekCloser{Reader: bytes.NewReader(data)}, nil
}

func (f *fakeStore) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}

func (f *fakeStore) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[key]
	return ok
}

type nopSeekCloser struct {
	*bytes.Reader
}

func (nopSeekCloser) Close() error { return nil }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// seedLocal 在临时目录按 key 写入本地文件（LocalStorage 根目录）
func seedLocal(t *testing.T, keys []string, extra map[string][]byte) (string, artifact.Storage) {
	t.Helper()
	root := t.TempDir()
	for _, key := range keys {
		full := filepath.Join(root, key)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.WriteFile(full, bytes.Repeat([]byte(key), 8), 0o644); err != nil {
			t.Fatalf("写本地文件失败: %v", err)
		}
	}
	for name, data := range extra {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatalf("写孤儿文件失败: %v", err)
		}
	}
	src, err := artifact.NewStorage("local", root)
	if err != nil {
		t.Fatalf("构造本地存储失败: %v", err)
	}
	return root, src
}

// recordsWithSHA 按本地文件内容回填记录的 size/sha256
func recordsWithSHA(t *testing.T, root string, keys []string) []Record {
	t.Helper()
	records := make([]Record, 0, len(keys))
	for _, key := range keys {
		data, err := os.ReadFile(filepath.Join(root, key))
		if err != nil {
			t.Fatalf("读取本地文件失败: %v", err)
		}
		records = append(records, Record{Key: key, Size: int64(len(data)), SHA256: sha256Hex(data)})
	}
	return records
}

func TestMigrateCopyAndOrphans(t *testing.T) {
	keys := []string{"repo-a/1.0.0-app.tar.gz-abc123", "repo-b/2.0.0-pkg.zip-def456"}
	root, src := seedLocal(t, keys, map[string][]byte{"orphan/stray.tmp": []byte("x")})
	records := recordsWithSHA(t, root, keys)

	dest := newFakeStore()
	res := Run(context.Background(), src, dest, root, records, Options{})
	if !res.OK(false) {
		t.Fatalf("迁移应成功: %+v", res)
	}
	if res.Copied != len(records) || res.Skipped != 0 {
		t.Fatalf("应全部复制: %+v", res)
	}
	if res.Orphans != 1 {
		t.Fatalf("应统计到 1 个孤儿文件: %+v", res)
	}
	for _, rec := range records {
		if !dest.has(rec.Key) {
			t.Fatalf("对象缺失: %s", rec.Key)
		}
	}
	// verify-only 复核应全绿
	res2 := Run(context.Background(), src, dest, root, records, Options{VerifyOnly: true})
	if !res2.OK(true) || res2.Skipped != len(records) {
		t.Fatalf("verify-only 应全绿: %+v", res2)
	}
}

func TestMigrateIdempotent(t *testing.T) {
	keys := []string{"repo-a/1.0.0-app.tar.gz-abc123"}
	root, src := seedLocal(t, keys, nil)
	records := recordsWithSHA(t, root, keys)
	dest := newFakeStore()

	first := Run(context.Background(), src, dest, root, records, Options{})
	if first.Copied != 1 {
		t.Fatalf("首次应复制 1 个: %+v", first)
	}
	second := Run(context.Background(), src, dest, root, records, Options{})
	if !second.OK(false) || second.Copied != 0 || second.Skipped != 1 {
		t.Fatalf("二次运行应全部跳过: %+v", second)
	}
}

func TestMigrateDiffRecopied(t *testing.T) {
	keys := []string{"repo-a/1.0.0-app.tar.gz-abc123"}
	root, src := seedLocal(t, keys, nil)
	records := recordsWithSHA(t, root, keys)
	dest := newFakeStore()
	// 预置一个内容错误的同名对象：迁移应识别差异并覆盖修复
	if _, _, err := dest.Save(context.Background(), keys[0], bytes.NewReader([]byte("corrupted"))); err != nil {
		t.Fatalf("预置对象失败: %v", err)
	}

	res := Run(context.Background(), src, dest, root, records, Options{})
	if !res.OK(false) || res.Recopied != 1 {
		t.Fatalf("应重拷 1 个: %+v", res)
	}
	verify := Run(context.Background(), src, dest, root, records, Options{VerifyOnly: true})
	if !verify.OK(true) {
		t.Fatalf("重拷后 verify 应全绿: %+v", verify)
	}
}

func TestMigrateDryRunDoesNotWrite(t *testing.T) {
	keys := []string{"repo-a/1.0.0-app.tar.gz-abc123"}
	root, src := seedLocal(t, keys, nil)
	records := recordsWithSHA(t, root, keys)
	dest := newFakeStore()

	res := Run(context.Background(), src, dest, root, records, Options{DryRun: true})
	if !res.OK(false) || res.MissingDest != 1 || res.Copied != 0 {
		t.Fatalf("dry-run 应只规划: %+v", res)
	}
	if dest.has(keys[0]) {
		t.Fatal("dry-run 不得写入目标")
	}
}

func TestVerifyOnlyFailsOnMissing(t *testing.T) {
	keys := []string{"repo-a/1.0.0-app.tar.gz-abc123"}
	root, src := seedLocal(t, keys, nil)
	records := recordsWithSHA(t, root, keys)
	dest := newFakeStore()

	res := Run(context.Background(), src, dest, root, records, Options{VerifyOnly: true})
	if res.OK(true) {
		t.Fatalf("verify-only 面对空桶应失败: %+v", res)
	}
	if res.MissingDest != 1 {
		t.Fatalf("应统计缺失: %+v", res)
	}
}

func TestMissingLocalFails(t *testing.T) {
	keys := []string{"ghost/1.0.0-gone.bin-abc"}
	root, src := seedLocal(t, nil, nil)
	records := []Record{{Key: keys[0], Size: 8, SHA256: sha256Hex([]byte("whatever"))}}
	dest := newFakeStore()

	res := Run(context.Background(), src, dest, root, records, Options{})
	if res.OK(false) || res.MissingLocal != 1 {
		t.Fatalf("本地缺失应判失败: %+v", res)
	}
	if dest.has(keys[0]) {
		t.Fatal("本地缺失时不得写目标")
	}
}

func TestConcurrentRunStable(t *testing.T) {
	keys := make([]string, 0, 32)
	for i := 0; i < 32; i++ {
		keys = append(keys, filepath.Join("repo", "1.0.0-f"+string(rune('a'+i%26))+string(rune('a'+i/26))+".bin-abc"))
	}
	root, src := seedLocal(t, keys, nil)
	records := recordsWithSHA(t, root, keys)
	dest := newFakeStore()

	res := Run(context.Background(), src, dest, root, records, Options{Workers: 8})
	if !res.OK(false) || res.Copied != len(records) {
		t.Fatalf("并发迁移结果不符: %+v", res)
	}
}
