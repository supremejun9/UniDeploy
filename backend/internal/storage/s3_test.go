package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// New 空 endpoint → Disabled 实例：平台其余功能不受影响
func TestNewDisabled(t *testing.T) {
	c, err := New(Config{})
	if err != nil {
		t.Fatalf("空配置应返回 Disabled 实例而非错误: %v", err)
	}
	if c.Enabled() {
		t.Fatal("空 endpoint 应为 Disabled")
	}
	if err := c.EnsureBucket(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Errorf("Disabled 实例应返回 ErrDisabled, got %v", err)
	}
	if _, err := c.PresignGetObjectTTL(context.Background(), "runs/x/y", 0); !errors.Is(err, ErrDisabled) {
		t.Errorf("Disabled 实例应返回 ErrDisabled, got %v", err)
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Config{Endpoint: "minio:9000"}); err == nil {
		t.Error("缺密钥应报错")
	}
	if _, err := New(Config{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk"}); err == nil {
		t.Error("缺桶名应报错")
	}
	if _, err := New(Config{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk", Bucket: "workspaces", BucketLookup: "invalid"}); err == nil {
		t.Error("非法 BucketLookup 应报错")
	}
	c, err := New(Config{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk", Bucket: "workspaces"})
	if err != nil || !c.Enabled() {
		t.Fatalf("完整配置应可用: %v", err)
	}
	if c.Bucket() != "workspaces" || c.Region() != "us-east-1" {
		t.Errorf("Bucket/Region 默认值不符: bucket=%q region=%q", c.Bucket(), c.Region())
	}

	custom, err := New(Config{
		Endpoint:     "https://oss-cn-hangzhou.aliyuncs.com",
		AccessKey:    "ak",
		SecretKey:    "sk",
		Bucket:       "ud-ws",
		Region:       "cn-hangzhou",
		BucketLookup: "dns",
	})
	if err != nil || custom.Region() != "cn-hangzhou" {
		t.Fatalf("自定义 Region/DNS 寻址构造失败: err=%v region=%s", err, custom.Region())
	}
	u, err := custom.PresignPutObject(context.Background(), "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz")
	if err != nil {
		t.Fatalf("DNS Virtual-Hosted 预签名失败: %v", err)
	}
	if !strings.HasPrefix(u, "https://ud-ws.oss-cn-hangzhou.aliyuncs.com/runs/") || !strings.Contains(u, "cn-hangzhou") {
		t.Fatalf("DNS 寻址与自定义 Region 未体现在签名 URL 中: %s", u)
	}
}

func TestEnsureBucketSkipMakeBucketAndLifecycleAndCleanup(t *testing.T) {
	var makeBucketCalls int
	var lifecycleXML string
	var deletedKeys []string
	bucketExists := false
	failLifecycle := false

	oldTS := time.Now().UTC().Add(-96 * time.Hour).Format(time.RFC3339)
	freshTS := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucketRoot := strings.TrimSuffix(r.URL.Path, "/") == "/workspaces"
		switch {
		case r.Method == http.MethodHead && bucketRoot:
			if bucketExists {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut && bucketRoot && !r.URL.Query().Has("lifecycle"):
			makeBucketCalls++
			bucketExists = true
			w.WriteHeader(http.StatusOK)
		case bucketRoot && r.URL.Query().Has("lifecycle"):
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if failLifecycle {
				w.WriteHeader(http.StatusNotImplemented)
				return
			}
			buf, _ := io.ReadAll(r.Body)
			lifecycleXML = string(buf)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && bucketRoot && r.URL.Query().Has("location"):
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`))
		case r.Method == http.MethodGet && bucketRoot:
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>workspaces</Name>
  <IsTruncated>false</IsTruncated>
  <Contents>
    <Key>runs/11111111-1111-1111-1111-111111111111/ws.tar.gz</Key>
    <LastModified>` + oldTS + `</LastModified>
    <Size>1024</Size>
  </Contents>
  <Contents>
    <Key>runs/22222222-2222-2222-2222-222222222222/ws.tar.gz</Key>
    <LastModified>` + freshTS + `</LastModified>
    <Size>2048</Size>
  </Contents>
</ListBucketResult>`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/workspaces/"):
			deletedKeys = append(deletedKeys, strings.TrimPrefix(r.URL.Path, "/workspaces/"))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	// 1) SkipMakeBucket=true 且桶不存在：绝不调 MakeBucket
	skipClient, err := New(Config{
		Endpoint:       srv.URL,
		AccessKey:      "ak",
		SecretKey:      "sk",
		Bucket:         "workspaces",
		BucketLookup:   "path",
		SkipMakeBucket: true,
	})
	if err != nil {
		t.Fatalf("New skipClient: %v", err)
	}
	if err := skipClient.EnsureBucket(ctx); err == nil {
		t.Fatal("桶不存在且 SkipMakeBucket=true 时应返回提示错误")
	}
	if makeBucketCalls != 0 {
		t.Fatalf("SkipMakeBucket=true 时绝不应调用 MakeBucket，实际调用 %d 次", makeBucketCalls)
	}

	// 2) SkipMakeBucket=false：自动调用 MakeBucket；随后 SkipMakeBucket=true 探测已存在桶直接成功且不调 MakeBucket
	autoClient, err := New(Config{
		Endpoint:     srv.URL,
		AccessKey:    "ak",
		SecretKey:    "sk",
		Bucket:       "workspaces",
		BucketLookup: "path",
	})
	if err != nil {
		t.Fatalf("New autoClient: %v", err)
	}
	if err := autoClient.EnsureBucket(ctx); err != nil || makeBucketCalls != 1 {
		t.Fatalf("自动建桶失败: err=%v calls=%d", err, makeBucketCalls)
	}
	if err := skipClient.EnsureBucket(ctx); err != nil || makeBucketCalls != 1 {
		t.Fatalf("已存在桶在 SkipMakeBucket=true 下探测应成功且不调 MakeBucket: err=%v calls=%d", err, makeBucketCalls)
	}

	// 3) EnsureWorkspaceLifecycle：默认 3 天 runs/ 前缀自动过期；外置 S3 不支持（501）时优雅降级不报错
	if err := autoClient.EnsureWorkspaceLifecycle(ctx, 0); err != nil {
		t.Fatalf("EnsureWorkspaceLifecycle 失败: %v", err)
	}
	if !strings.Contains(lifecycleXML, "runs/") || !strings.Contains(lifecycleXML, "<Days>3</Days>") {
		t.Fatalf("Lifecycle 规则 XML 不符: %s", lifecycleXML)
	}
	failLifecycle = true
	if err := autoClient.EnsureWorkspaceLifecycle(ctx, 3); err != nil {
		t.Fatalf("外置 S3 不支持 Lifecycle 时应优雅降级返回 nil，实际: %v", err)
	}

	// 4) CleanupExpiredPrefix：仅清扫超过 3 天的 runs/ 孤儿对象，保留近期对象，并拒绝越界前缀
	if _, err := autoClient.CleanupExpiredPrefix(ctx, "backups/", 72*time.Hour); err == nil {
		t.Fatal("非 runs/ 前缀必须拒绝清扫")
	}
	deleted, err := autoClient.CleanupExpiredPrefix(ctx, "runs/", 72*time.Hour)
	if err != nil || deleted != 1 || len(deletedKeys) != 1 || deletedKeys[0] != "runs/11111111-1111-1111-1111-111111111111/ws.tar.gz" {
		t.Fatalf("过期对象清扫结果不符: deleted=%d keys=%v err=%v", deleted, deletedKeys, err)
	}
}

// presign 断言 URL 形状（桶/键/过期/签名参数）。
// 该版本 SDK 的 Presign 会先探测 bucket region（GET /bucket/?location=），
// 用 httptest 假 S3 应答避免触网
func TestPresignShape(t *testing.T) {
	var locationHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("location") {
			locationHits++
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", Bucket: "workspaces", PresignTTL: time.Hour})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	ctx := context.Background()
	if _, err := c.PresignPutObject(ctx, "../evil"); err == nil {
		t.Error("非法键应被白名单拒绝")
	}
	put, err := c.PresignPutObject(ctx, "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz")
	if err != nil {
		t.Fatalf("presign PUT 失败: %v", err)
	}
	for _, want := range []string{"/workspaces/runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz", "X-Amz-Signature", "X-Amz-Expires=3600"} {
		if !strings.Contains(put, want) {
			t.Errorf("PUT URL 缺少 %s\n完整: %s", want, put)
		}
	}
	get, err := c.PresignGetObjectTTL(ctx, "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz", 0)
	if err != nil {
		t.Fatalf("presign GET 失败: %v", err)
	}
	if !strings.Contains(get, "X-Amz-Signature") {
		t.Errorf("GET URL 应含签名参数: %s", get)
	}
	// 显式 region 后 Presign 为纯本地签名：零网络请求（presign 端点不要求平台侧可达，
	// 集群内消费方与平台网络隔离时也不受影响）
	if locationHits != 0 {
		t.Errorf("region 已显式配置，预签名不应发起探测请求，实际 %d 次", locationHits)
	}
}

// PresignGetObjectTTL 指定 TTL 生效（buildkit upstream 模式 30min 下载凭证）；
// ttl<=0 回落默认 PresignTTL
func TestPresignGetObjectTTL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("location") {
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", Bucket: "workspaces", PresignTTL: time.Hour})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	ctx := context.Background()
	key := "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz"
	short, err := c.PresignGetObjectTTL(ctx, key, 30*time.Minute)
	if err != nil {
		t.Fatalf("TTL presign 失败: %v", err)
	}
	if !strings.Contains(short, "X-Amz-Expires=1800") {
		t.Errorf("指定 TTL 应写入 X-Amz-Expires=1800: %s", short)
	}
	fallback, err := c.PresignGetObjectTTL(ctx, key, 0)
	if err != nil {
		t.Fatalf("零值 TTL 回落失败: %v", err)
	}
	if !strings.Contains(fallback, "X-Amz-Expires=3600") {
		t.Errorf("零值 TTL 应回落默认 3600: %s", fallback)
	}
	if _, err := c.PresignGetObjectTTL(ctx, "../evil", 30*time.Minute); err == nil {
		t.Error("非法键应被白名单拒绝")
	}
}

// ValidateObjectKey 导出校验与内部 validateKey 行为一致（upstream 变量回传复验用）
func TestValidateObjectKeyExported(t *testing.T) {
	if err := ValidateObjectKey("runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz"); err != nil {
		t.Errorf("合法键被拒: %v", err)
	}
	if err := ValidateObjectKey("runs/../etc/passwd"); err == nil {
		t.Error("穿越键应被拒")
	}
}

func TestValidateKey(t *testing.T) {
	valid := []string{
		"runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz",
		"runs/ABCDEF00-1234-5678-9abc-def012345678/ws.tar.gz",
	}
	for _, k := range valid {
		if validateKey(k) != nil {
			t.Errorf("合法键被拒: %s", k)
		}
	}
	invalid := []string{
		"",
		"ws.tar.gz",
		"other/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz",
		"runs/not-a-uuid/ws.tar.gz",                       // runID 段非 uuid
		"runs/550e8400-e29b-41d4-a716-44665544000/../..",  // 路径穿越
		"runs/550e8400e29b41d4a716446655440000/ws.tar.gz", // 无连字符
	}
	for _, k := range invalid {
		if validateKey(k) == nil {
			t.Errorf("非法键应被拒: %q", k)
		}
	}
}
