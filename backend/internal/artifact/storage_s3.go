// S3Storage 制品库的 S3 兼容对象存储后端（MinIO）：
// 多副本部署下各 Pod 共享同一桶的一致视图，消除 LocalStorage 的
// 「副本间文件不一致、Pod 重建丢失」缺陷。
// 上传/下载均流式经平台（PutObject/GetObject）：制品库下载的消费方是
// 外部用户浏览器/CI（Bearer 认证端点），而 S3_PRESIGN_ENDPOINT 面向
// 集群内网络（k8s 中 MinIO 为 ClusterIP，外部不可达），presigned 重定向
// 存在消费方不可达风险；流式代理同时保留 service 层 sha256/大小校验与
// 原子落库语义。
package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// DefaultBucketArtifacts 制品库桶默认名（S3_BUCKET_ARTIFACTS 缺省值）
const (
	DefaultBucketArtifacts = "unideploy-artifacts"
	defaultS3Region        = "us-east-1"
)

// S3Options S3 后端构造参数（main.go 从 config.S3Config 填充：
// 连接信息与工作区桶共用同一 MinIO / 外置云对象存储，桶独立）
type S3Options struct {
	// Endpoint host[:port]，允许带 http(s):// 前缀（前缀同时决定 TLS，优先于 Secure）
	Endpoint string
	// AccessKey 访问密钥
	AccessKey string
	// SecretKey 私有密钥
	SecretKey string
	// Bucket 制品库桶名（空取 DefaultBucketArtifacts）
	Bucket string
	// Secure 是否 TLS
	Secure bool
	// Region 对象存储区域（S3_REGION，空值默认 us-east-1）
	Region string
	// BucketLookup 寻址风格（S3_BUCKET_LOOKUP：auto | dns | path，空值默认 auto）
	BucketLookup string
	// SkipMakeBucket 为 true 时 EnsureBucket 仅探测桶存在性而不调用账号级 MakeBucket
	SkipMakeBucket bool
}

// S3Storage S3 兼容对象存储后端
type S3Storage struct {
	mc             *minio.Client
	bucket         string
	region         string
	skipMakeBucket bool
}

// 编译期确认 S3Storage 满足存储接口与用量统计接口
var (
	_ Storage       = (*S3Storage)(nil)
	_ UsageReporter = (*S3Storage)(nil)
)

func parseBucketLookup(raw string) (minio.BucketLookupType, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return minio.BucketLookupAuto, nil
	case "dns":
		return minio.BucketLookupDNS, nil
	case "path":
		return minio.BucketLookupPath, nil
	default:
		return minio.BucketLookupAuto, fmt.Errorf("不支持的 S3 寻址风格 S3_BUCKET_LOOKUP=%q（仅支持 auto / dns / path）", raw)
	}
}

// NewS3Storage 构造制品 S3 后端；minio.New 不发起网络请求，
// 连通性由 EnsureBucket（启动时调用）与首个操作暴露。
// 配置缺失/非法返回错误，由调用方决定降级策略
func NewS3Storage(opt S3Options) (*S3Storage, error) {
	if strings.TrimSpace(opt.Endpoint) == "" {
		return nil, fmt.Errorf("%w: s3（缺少 S3_ENDPOINT）", ErrUnsupportedStorage)
	}
	if opt.AccessKey == "" || opt.SecretKey == "" {
		return nil, fmt.Errorf("制品 S3 存储配置不完整：S3_ENDPOINT 已配置但缺少 S3_ACCESS_KEY / S3_SECRET_KEY")
	}
	lookup, err := parseBucketLookup(opt.BucketLookup)
	if err != nil {
		return nil, err
	}
	bucket := strings.TrimSpace(opt.Bucket)
	if bucket == "" {
		bucket = DefaultBucketArtifacts
	}
	region := strings.TrimSpace(opt.Region)
	if region == "" {
		region = defaultS3Region
	}
	secure := opt.Secure
	endpoint := strings.TrimSpace(opt.Endpoint)
	switch {
	case strings.HasPrefix(endpoint, "https://"):
		secure = true
		endpoint = strings.TrimPrefix(endpoint, "https://")
	case strings.HasPrefix(endpoint, "http://"):
		secure = false
		endpoint = strings.TrimPrefix(endpoint, "http://")
	}
	mc, err := minio.New(strings.TrimRight(endpoint, "/"), &minio.Options{
		Creds:        credentials.NewStaticV4(opt.AccessKey, opt.SecretKey, ""),
		Secure:       secure,
		Region:       region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化制品对象存储客户端失败: %w", err)
	}
	return &S3Storage{
		mc:             mc,
		bucket:         bucket,
		region:         region,
		skipMakeBucket: opt.SkipMakeBucket,
	}, nil
}

// Bucket 制品库桶名（诊断信息用）
func (s *S3Storage) Bucket() string { return s.bucket }

// Region 制品库对象存储区域
func (s *S3Storage) Region() string { return s.region }

// EnsureBucket 幂等确保制品桶存在（平台启动时调用；SkipMakeBucket=true 时仅探测不调账号级 MakeBucket）
func (s *S3Storage) EnsureBucket(ctx context.Context) error {
	exists, err := s.mc.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("探测制品桶失败: %w", err)
	}
	if exists {
		return nil
	}
	if s.skipMakeBucket {
		return fmt.Errorf("制品桶 %q 不存在（已启用 S3_SKIP_MAKE_BUCKET 跳过账号级自动建桶，请预先在对象存储中创建该桶）", s.bucket)
	}
	if err := s.mc.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: s.region}); err != nil {
		return fmt.Errorf("创建制品桶失败: %w", err)
	}
	return nil
}

// Save 保存制品：先落本地临时文件（同时计算大小与 SHA256，避免把
// 读侧消费两次），再单次 PutObject（已知 size，不触发分片上传）。
// size 超限的截断语义与 LocalStorage 一致：返回实际写入大小，
// 由 service 层比较上限后决定 413
func (s *S3Storage) Save(ctx context.Context, key string, r io.Reader) (int64, string, error) {
	objectKey, err := safeKey(key)
	if err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp("", "artifact-s3-*")
	if err != nil {
		return 0, "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	hasher := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hasher), r)
	if err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	_, err = s.mc.PutObject(ctx, s.bucket, objectKey, tmp, size, minio.PutObjectOptions{})
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, "", fmt.Errorf("上传制品对象失败: %w", err)
	}
	return size, hex.EncodeToString(hasher.Sum(nil)), nil
}

// Open 打开制品：先 StatObject 探测存在性（对象不存在在此暴露，
// service 层保持「干净 404」语义，避免下载中途失败的 200 响应），
// 再经 GetObject 返回流（*minio.Object 满足 ReadSeekCloser）
func (s *S3Storage) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	objectKey, err := safeKey(key)
	if err != nil {
		return nil, err
	}
	if _, err := s.mc.StatObject(ctx, s.bucket, objectKey, minio.StatObjectOptions{}); err != nil {
		if isNotExist(err) {
			return nil, os.ErrNotExist
		}
		return nil, fmt.Errorf("探测制品对象失败: %w", err)
	}
	obj, err := s.mc.GetObject(ctx, s.bucket, objectKey, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("打开制品对象失败: %w", err)
	}
	return obj, nil
}

// Delete 删除制品对象（幂等：NotFound 视为成功，TTL 回收与仓库删除路径可重入）
func (s *S3Storage) Delete(ctx context.Context, key string) error {
	objectKey, err := safeKey(key)
	if err != nil {
		return err
	}
	if err := s.mc.RemoveObject(ctx, s.bucket, objectKey, minio.RemoveObjectOptions{}); err != nil {
		if isNotExist(err) {
			return nil
		}
		return fmt.Errorf("删除制品对象失败: %w", err)
	}
	return nil
}

// UsageBytes 桶内制品总大小（leader_tasks 用量导出经 UsageReporter 分派到此，
// 替代 LocalStorage 的本地目录 WalkDir）
func (s *S3Storage) UsageBytes(ctx context.Context) (int64, error) {
	var total int64
	for obj := range s.mc.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Recursive: true}) {
		if obj.Err != nil {
			return 0, fmt.Errorf("列出制品对象失败: %w", obj.Err)
		}
		total += obj.Size
	}
	return total, nil
}

// isNotExist S3 NoSuchKey / NoSuchBucket 归一为「不存在」
func isNotExist(err error) bool {
	var resp minio.ErrorResponse
	return errors.As(err, &resp) && (resp.Code == "NoSuchKey" || resp.Code == "NoSuchBucket")
}
