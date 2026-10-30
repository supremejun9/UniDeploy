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
	if _, err := c.PresignGetObject(context.Background(), "runs/x/y"); !errors.Is(err, ErrDisabled) {
		t.Errorf("Disabled 实例应返回 ErrDisabled, got %v", err)
	}
	if err := c.UploadStream(context.Background(), "runs/x/y", strings.NewReader("")); !errors.Is(err, ErrDisabled) {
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
	c, err := New(Config{Endpoint: "minio:9000", AccessKey: "ak", SecretKey: "sk", Bucket: "workspaces"})
	if err != nil || !c.Enabled() {
		t.Fatalf("完整配置应可用: %v", err)
	}
	if c.Bucket() != "workspaces" {
		t.Errorf("Bucket = %q, want ws", c.Bucket())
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
	get, err := c.PresignGetObject(ctx, "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz")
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

// 编译期确认 UploadStream 签名与 io.Reader 兼容
var _ interface {
	UploadStream(ctx context.Context, key string, r io.Reader) error
} = (*Client)(nil)
