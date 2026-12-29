package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 最小 S3 path-style 假服务：覆盖制品后端用到的
// BucketExists/MakeBucket/PutObject/StatObject/GetObject/RemoveObject/ListObjectsV2。
// 与 storage/s3_test.go 的 httptest 模式一致，CI 无外部依赖
type fakeS3 struct {
	mu      sync.Mutex
	buckets map[string]map[string][]byte
	created int
}

func newFakeS3() *fakeS3 { return &fakeS3{buckets: map[string]map[string][]byte{}} }

// decodeAWSChunked 解码 minio-go PutObject 的 aws-chunked 帧：
// <hex-size>[;chunk-signature=...]\r\n<data>\r\n ... 0;chunk-signature=...\r\n\r\n
func decodeAWSChunked(body []byte) []byte {
	out := new(bytes.Buffer)
	for {
		lineEnd := bytes.Index(body, []byte("\r\n"))
		if lineEnd < 0 {
			return out.Bytes()
		}
		sizeHex := body[:lineEnd]
		if i := bytes.IndexByte(sizeHex, ';'); i >= 0 {
			sizeHex = sizeHex[:i]
		}
		size, err := strconv.ParseInt(string(sizeHex), 16, 64)
		if err != nil || size <= 0 {
			return out.Bytes()
		}
		start := lineEnd + 2
		if start+int(size) > len(body) {
			return out.Bytes()
		}
		out.Write(body[start : start+int(size)])
		body = body[start+int(size):]
		// 跳过块尾 CRLF
		if bytes.HasPrefix(body, []byte("\r\n")) {
			body = body[2:]
		}
	}
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case bucket != "" && key == "":
		f.serveBucket(w, r, bucket)
	case bucket != "" && key != "":
		f.serveObject(w, r, bucket, key)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeS3) serveBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	objs := f.buckets[bucket]
	switch r.Method {
	case http.MethodHead: // BucketExists：404=不存在
		if objs == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodPut: // MakeBucket（忽略 region body）
		if objs != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		f.buckets[bucket] = map[string][]byte{}
		f.created++
		w.WriteHeader(http.StatusOK)
	case http.MethodGet: // ListObjectsV2
		if objs == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		type content struct {
			Key  string
			Size int64
		}
		type listResult struct {
			XMLName     xml.Name  `xml:"ListBucketResult"`
			Name        string    `xml:"Name"`
			IsTruncated bool      `xml:"IsTruncated"`
			Contents    []content `xml:"Contents"`
		}
		res := listResult{Name: bucket}
		for k, v := range objs {
			res.Contents = append(res.Contents, content{Key: k, Size: int64(len(v))})
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(res)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) serveObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	objs := f.buckets[bucket]
	switch r.Method {
	case http.MethodHead: // StatObject
		body, ok := objs[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	case http.MethodGet: // GetObject
		body, ok := objs[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code></Error>`))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		_, _ = w.Write(body)
	case http.MethodPut: // PutObject（单段；minio-go 以 aws-chunked 帧封包）
		if objs == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		objs[key] = decodeAWSChunked(buf.Bytes())
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete: // RemoveObject（S3 语义：不存在也 204）
		delete(objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func newTestS3Storage(t *testing.T) (*S3Storage, *fakeS3) {
	t.Helper()
	f := newFakeS3()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s, err := NewS3Storage(S3Options{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", Bucket: "unideploy-artifacts"})
	if err != nil {
		t.Fatalf("构造 S3Storage 失败: %v", err)
	}
	return s, f
}

// 桶自动创建：EnsureBucket 幂等（重复调用只建一次）
func TestS3StorageEnsureBucket(t *testing.T) {
	s, f := newTestS3Storage(t)
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket 失败: %v", err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket 重复调用应幂等: %v", err)
	}
	if f.created != 1 {
		t.Errorf("桶应只创建一次, created=%d", f.created)
	}
	if f.buckets["unideploy-artifacts"] == nil {
		t.Error("制品桶未被创建")
	}
}

// 上传→下载一致（内容/大小/SHA256），保存路径含子目录
func TestS3StorageSaveOpenRoundTrip(t *testing.T) {
	s, _ := newTestS3Storage(t)
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket 失败: %v", err)
	}
	payload := bytes.Repeat([]byte("unideploy-artifact-"), 1000)
	wantSum := sha256.Sum256(payload)

	size, sum, err := s.Save(ctx, "repos/app1/v1.0.0/app.tar.gz", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	if size != int64(len(payload)) {
		t.Errorf("size = %d, want %d", size, len(payload))
	}
	if sum != hex.EncodeToString(wantSum[:]) {
		t.Errorf("sha256 不一致: %s", sum)
	}

	rc, err := s.Open(ctx, "repos/app1/v1.0.0/app.tar.gz")
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("下载内容不一致: len=%d", len(got))
	}
}

// Open 不存在的对象 → os.ErrNotExist（service 层干净 404 语义依赖）
func TestS3StorageOpenNotFound(t *testing.T) {
	s, _ := newTestS3Storage(t)
	ctx := context.Background()
	_ = s.EnsureBucket(ctx)
	if _, err := s.Open(ctx, "repos/app1/missing.tar.gz"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open 不存在对象应返回 os.ErrNotExist, got %v", err)
	}
}

// 删除幂等：删除后 Open 404，重复删除仍成功
func TestS3StorageDelete(t *testing.T) {
	s, _ := newTestS3Storage(t)
	ctx := context.Background()
	_ = s.EnsureBucket(ctx)
	key := "repos/app1/v2/echo.bin"
	if _, _, err := s.Save(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatalf("Save 失败: %v", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("删除后 Open 应 404, got %v", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Errorf("重复删除应幂等成功, got %v", err)
	}
}

// Save 穿越键与 LocalStorage 同语义：safeKey 清洗后不逃逸（../evil → evil）
func TestS3StorageSavePathTraversal(t *testing.T) {
	s, f := newTestS3Storage(t)
	ctx := context.Background()
	_ = s.EnsureBucket(ctx)
	if _, _, err := s.Save(ctx, "../evil", strings.NewReader("x")); err != nil {
		t.Fatalf("穿越键应被清洗而非报错: %v", err)
	}
	if _, ok := f.buckets["unideploy-artifacts"]["evil"]; !ok {
		t.Error("清洗后应写入 evil 键，不逃逸出桶根")
	}
}

// UsageBytes 桶内对象聚合
func TestS3StorageUsageBytes(t *testing.T) {
	s, _ := newTestS3Storage(t)
	ctx := context.Background()
	_ = s.EnsureBucket(ctx)
	if _, _, err := s.Save(ctx, "a/one", strings.NewReader("12345")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Save(ctx, "a/two", strings.NewReader("123")); err != nil {
		t.Fatal(err)
	}
	total, err := s.UsageBytes(ctx)
	if err != nil {
		t.Fatalf("UsageBytes 失败: %v", err)
	}
	if total != 8 {
		t.Errorf("UsageBytes = %d, want 8", total)
	}
}

// NewStorage 装配：按 backend 选择实现；s3 缺参数报错；空桶名兜底默认桶
func TestNewStorageBackendDispatch(t *testing.T) {
	local, err := NewStorage("local", t.TempDir())
	if err != nil {
		t.Fatalf("local 装配失败: %v", err)
	}
	if _, ok := local.(*LocalStorage); !ok {
		t.Errorf("backend=local 应构造 LocalStorage, got %T", local)
	}
	// 默认值（空串）与 local 等价
	if dflt, err := NewStorage("", t.TempDir()); err != nil {
		t.Fatalf("空 backend 应等价 local: %v", err)
	} else if _, ok := dflt.(*LocalStorage); !ok {
		t.Errorf("空 backend 应构造 LocalStorage, got %T", dflt)
	}

	s3Store, err := NewStorage("s3", "", S3Options{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk", Bucket: "my-artifacts"})
	if err != nil {
		t.Fatalf("s3 装配失败: %v", err)
	}
	if _, ok := s3Store.(*S3Storage); !ok {
		t.Errorf("backend=s3 应构造 S3Storage, got %T", s3Store)
	}
	if bs, ok := s3Store.(*S3Storage); !ok || bs.Bucket() != "my-artifacts" {
		t.Errorf("桶名应取 S3Options.Bucket")
	}
	// 空桶名兜底默认桶
	fallback, err := NewStorage("s3", "", S3Options{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk"})
	if err != nil {
		t.Fatalf("s3 缺桶名应兜底默认: %v", err)
	}
	if bs, ok := fallback.(*S3Storage); !ok || bs.Bucket() != DefaultBucketArtifacts {
		t.Errorf("空桶名应兜底 %s, got %v", DefaultBucketArtifacts, fallback)
	}
	if _, err := NewStorage("s3", ""); !errors.Is(err, ErrUnsupportedStorage) {
		t.Errorf("s3 缺连接参数应报 ErrUnsupportedStorage, got %v", err)
	}
	if _, err := NewStorage("s3", "", S3Options{AccessKey: "ak", SecretKey: "sk"}); err == nil {
		t.Error("s3 缺 endpoint 应报错")
	}
	if _, err := NewStorage("oss", ""); !errors.Is(err, ErrUnsupportedStorage) {
		t.Errorf("未知 backend 应报 ErrUnsupportedStorage, got %v", err)
	}
}

// LocalStorage.UsageBytes：leader_tasks 收编后的目录扫描
func TestLocalStorageUsageBytes(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.bin"), bytes.Repeat([]byte("x"), 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "b.bin"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	ls := &LocalStorage{root: root}
	total, err := ls.UsageBytes(context.Background())
	if err != nil {
		t.Fatalf("UsageBytes 失败: %v", err)
	}
	if total != 105 {
		t.Errorf("UsageBytes = %d, want 105", total)
	}
}

func TestS3StorageRegionBucketLookupAndSkipMakeBucket(t *testing.T) {
	f := newFakeS3()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)

	if _, err := NewS3Storage(S3Options{
		Endpoint:     srv.URL,
		AccessKey:    "ak",
		SecretKey:    "sk",
		Bucket:       "cloud-artifacts",
		BucketLookup: "invalid-style",
	}); err == nil {
		t.Fatal("非法 BucketLookup 应拒绝构造")
	}

	s, err := NewS3Storage(S3Options{
		Endpoint:       srv.URL,
		AccessKey:      "ak",
		SecretKey:      "sk",
		Bucket:         "cloud-artifacts",
		Region:         "cn-north-4",
		BucketLookup:   "path",
		SkipMakeBucket: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage 失败: %v", err)
	}
	if s.Region() != "cn-north-4" {
		t.Fatalf("Region = %q, want cn-north-4", s.Region())
	}

	// SkipMakeBucket=true 且桶不存在时必须报错且不调用 MakeBucket
	if err := s.EnsureBucket(context.Background()); err == nil {
		t.Fatal("SkipMakeBucket=true 且桶不存在时 EnsureBucket 应返回错误")
	}
	if f.created != 0 {
		t.Fatalf("SkipMakeBucket=true 不应发起自动建桶, created=%d", f.created)
	}

	// 预先存在桶时 EnsureBucket 仅做探测并成功通过
	f.mu.Lock()
	f.buckets["cloud-artifacts"] = map[string][]byte{}
	f.mu.Unlock()
	if err := s.EnsureBucket(context.Background()); err != nil {
		t.Fatalf("预先建好桶后 SkipMakeBucket=true 的 EnsureBucket 应通过: %v", err)
	}
	if f.created != 0 {
		t.Fatalf("预先建好桶不应触发 MakeBucket, created=%d", f.created)
	}
}
