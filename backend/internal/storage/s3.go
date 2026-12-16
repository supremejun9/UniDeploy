// Package storage 平台对象存储接入（S3 兼容，默认 MinIO）：
// 当前服务 DAG git_clone 节点的工作区中转（clone 打包上传 → 下游构建节点下载）。
// 凭证不进 Job 长期凭证：上传/下载一律经短时效 presigned URL 交给集群内 Job。
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Presign TTL：覆盖大仓库 clone + tar + 上传的全程（工作区对象最大 2Gi 量级）
const presignTTL = time.Hour

// Config 对象存储连接配置（来源 config.S3Config）
type Config struct {
	// Endpoint host[:port]，允许带 http(s):// 前缀（前缀同时决定 TLS，优先于 Secure）
	Endpoint   string
	AccessKey  string
	SecretKey  string
	Bucket     string
	Secure     bool
	PresignTTL time.Duration // 零值取 presignTTL
	// PresignEndpoint 预签名 URL 独立端点（S3_PRESIGN_ENDPOINT，空=Endpoint）：
	// 消费方（集群内 Job/Pod）与平台不在同一网络时指向消费方可达地址
	PresignEndpoint string
}

// Client S3 兼容对象存储客户端。S3 未配置（Endpoint 为空）时返回
// Disabled 实例：平台其余功能不受影响，仅 git_clone 节点执行时报配置缺失
type Client struct {
	mc        *minio.Client
	presignMC *minio.Client
	bucket    string
	ttl       time.Duration
	disabled  bool
}

// ErrDisabled S3 未启用时调用的统一错误（executor 层转成可诊断的配置提示）
var ErrDisabled = errors.New("平台未配置对象存储（S3_ENDPOINT / S3_ACCESS_KEY / S3_SECRET_KEY）")

// New 构造对象存储客户端：Endpoint 为空返回 Disabled 实例（不视为错误），
// 其余构造失败（endpoint 非法/密钥空等）返回错误由调用方决定降级策略
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return &Client{disabled: true}, nil
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, fmt.Errorf("对象存储配置不完整：S3_ENDPOINT 已配置但缺少 S3_ACCESS_KEY / S3_SECRET_KEY")
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, fmt.Errorf("对象存储配置不完整：缺少 S3_BUCKET_WORKSPACE")
	}
	// endpoint 允许带 scheme：前缀拆出并联动 TLS 开关（显式配置优先）
	secure := cfg.Secure
	endpoint := cfg.Endpoint
	switch {
	case strings.HasPrefix(endpoint, "https://"):
		secure = true
		endpoint = strings.TrimPrefix(endpoint, "https://")
	case strings.HasPrefix(endpoint, "http://"):
		secure = false
		endpoint = strings.TrimPrefix(endpoint, "http://")
	}
	mc, err := minio.New(strings.TrimRight(endpoint, "/"), &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: secure,
		// 显式 region（MinIO 部署默认 us-east-1）：Presign 不再发起 GetBucketLocation
		// 探测——预签名退化为纯本地签名，presign 端点无需平台侧网络可达
		Region: "us-east-1",
	})
	if err != nil {
		return nil, fmt.Errorf("初始化对象存储客户端失败: %w", err)
	}
	// presign 端点：预签名 URL 的 host 决定了消费方（集群内 Job/Pod）能否连通。
	// 平台与 MinIO 同网络时与主端点一致；跨网络形态（如平台在 compose、消费方在
	// k3d Pod）经 S3_PRESIGN_ENDPOINT 指向消费方可达地址，签名 host 随之切换
	presignMC := mc
	if p := strings.TrimSpace(cfg.PresignEndpoint); p != "" {
		pSecure := secure
		pEndpoint := p
		switch {
		case strings.HasPrefix(pEndpoint, "https://"):
			pSecure = true
			pEndpoint = strings.TrimPrefix(pEndpoint, "https://")
		case strings.HasPrefix(pEndpoint, "http://"):
			pSecure = false
			pEndpoint = strings.TrimPrefix(pEndpoint, "http://")
		}
		pmc, perr := minio.New(strings.TrimRight(pEndpoint, "/"), &minio.Options{
			Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
			Secure: pSecure,
			Region: "us-east-1",
		})
		if perr != nil {
			return nil, fmt.Errorf("初始化预签名端点客户端失败: %w", perr)
		}
		presignMC = pmc
	}
	ttl := cfg.PresignTTL
	if ttl <= 0 {
		ttl = presignTTL
	}
	return &Client{mc: mc, presignMC: presignMC, bucket: cfg.Bucket, ttl: ttl}, nil
}

// Enabled S3 是否可用（Disabled/零值实例的所有操作返回 ErrDisabled）
func (c *Client) Enabled() bool { return !c.disabled && c.mc != nil }

// presignClient 预签名专用客户端：未配置独立端点时即主客户端
func (c *Client) presignClient() *minio.Client {
	if c.presignMC != nil {
		return c.presignMC
	}
	return c.mc
}

// Bucket 工作区桶名（诊断信息用）
func (c *Client) Bucket() string { return c.bucket }

// EnsureBucket 幂等确保工作区桶存在（平台启动时调用；权限不足等错误透传）
func (c *Client) EnsureBucket(ctx context.Context) error {
	if c.disabled {
		return ErrDisabled
	}
	exists, err := c.mc.BucketExists(ctx, c.bucket)
	if err != nil {
		return fmt.Errorf("探测工作区桶失败: %w", err)
	}
	if exists {
		return nil
	}
	if err := c.mc.MakeBucket(ctx, c.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("创建工作区桶失败: %w", err)
	}
	return nil
}

// UploadStream 流式上传工作区对象（size 未知传 -1，走 SDK 分片上传）
func (c *Client) UploadStream(ctx context.Context, key string, r io.Reader) error {
	if c.disabled {
		return ErrDisabled
	}
	_, err := c.mc.PutObject(ctx, c.bucket, key, r, -1, minio.PutObjectOptions{})
	if err != nil {
		return fmt.Errorf("上传对象失败: %w", err)
	}
	return nil
}

// PresignPutObject 生成上传用短时效签名 URL（交给 git_clone Job 的 curl -T），
// 平台长期 AK/SK 不进集群
func (c *Client) PresignPutObject(ctx context.Context, key string) (string, error) {
	return c.presign(ctx, http.MethodPut, key, 0)
}

// PresignGetObject 生成下载用短时效签名 URL（下游构建节点拉取工作区用）
func (c *Client) PresignGetObject(ctx context.Context, key string) (string, error) {
	return c.presign(ctx, http.MethodGet, key, 0)
}

// PresignGetObjectTTL 同 PresignGetObject，但允许调用方指定 TTL
// （如 buildkit upstream 模式的 30min 下载凭证；ttl<=0 回落默认 presignTTL）
func (c *Client) PresignGetObjectTTL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return c.presign(ctx, http.MethodGet, key, ttl)
}

// ValidateObjectKey 对象键白名单校验（runs/<uuid>/<文件名>）：
// 上游节点产出经变量回传后必须复验，杜绝越权对象读写
func ValidateObjectKey(key string) error {
	return validateKey(key)
}

func (c *Client) presign(ctx context.Context, method, key string, ttl time.Duration) (string, error) {
	if c.disabled {
		return "", ErrDisabled
	}
	if err := validateKey(key); err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = c.ttl
	}
	u, err := c.presignClient().Presign(ctx, method, c.bucket, key, ttl, nil)
	if err != nil {
		return "", fmt.Errorf("生成预签名 URL 失败: %w", err)
	}
	return u.String(), nil
}

// DeleteObject 删除单个对象（幂等：NotFound 视为成功，run 终态回收可重入）
func (c *Client) DeleteObject(ctx context.Context, key string) error {
	if c.disabled {
		return ErrDisabled
	}
	if err := validateKey(key); err != nil {
		return err
	}
	if err := c.mc.RemoveObject(ctx, c.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		// 对象不存在按成功处理（终态回收路径可重入）
		var resp minio.ErrorResponse
		if errors.As(err, &resp) && resp.Code == "NoSuchKey" {
			return nil
		}
		return fmt.Errorf("删除对象失败: %w", err)
	}
	return nil
}

// validateKey 对象键白名单：仅允许工作区中转的规范路径形态
// （runs/<uuid>/<name>），杜绝路径穿越与任意对象读写
var keyPattern = regexp.MustCompile(`^runs/[0-9a-fA-F-]{36}/[A-Za-z0-9._-]+$`)

// runPrefixPattern run 级前缀白名单（工作区按前缀回收）
var runPrefixPattern = regexp.MustCompile(`^runs/[0-9a-fA-F-]{36}/$`)

// DeletePrefix 删除指定 run 前缀下的全部对象（终态回收：单 run 可含多个
// git_clone 节点产物）。幂等：前缀下无对象视为成功；对象不存在按成功处理
func (c *Client) DeletePrefix(ctx context.Context, prefix string) error {
	if c.disabled {
		return ErrDisabled
	}
	if !runPrefixPattern.MatchString(prefix) {
		return fmt.Errorf("对象前缀非法（应为 runs/<runID>/）: %s", prefix)
	}
	opts := minio.ListObjectsOptions{Prefix: prefix, Recursive: true}
	for obj := range c.mc.ListObjects(ctx, c.bucket, opts) {
		if obj.Err != nil {
			return fmt.Errorf("列出对象失败: %w", obj.Err)
		}
		if err := c.mc.RemoveObject(ctx, c.bucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			var resp minio.ErrorResponse
			if errors.As(err, &resp) && resp.Code == "NoSuchKey" {
				continue
			}
			return fmt.Errorf("删除对象失败: %w", err)
		}
	}
	return nil
}

func validateKey(key string) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("对象键非法（应为 runs/<runID>/<文件名>）: %s", key)
	}
	return nil
}
