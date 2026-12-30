// Package storage 平台对象存储接入（S3 兼容，默认内置 MinIO，支持阿里云 OSS / 腾讯云 COS / AWS S3 外置直连）：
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
	"github.com/minio/minio-go/v7/pkg/lifecycle"
	"github.com/unideploy/unideploy/pkg/logger"
	"go.uber.org/zap"
)

const (
	// Presign TTL：覆盖大仓库 clone + tar + 上传的全程（工作区对象最大 2Gi 量级）
	presignTTL = time.Hour

	defaultS3Region              = "us-east-1"
	defaultWorkspaceLifecycleTTL = 3 // 默认 runs/ 前缀 3 天自动过期
	workspaceLifecycleRuleID     = "unideploy-workspace-runs-ttl"
	workspaceRunsPrefix          = "runs/"
)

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
	// Region 对象存储区域（S3_REGION，空值默认 us-east-1）
	Region string
	// BucketLookup 寻址风格（S3_BUCKET_LOOKUP：auto | dns | path，空值默认 auto）
	BucketLookup string
	// SkipMakeBucket 为 true 时 EnsureBucket 仅探测桶存在性而不调用账号级 MakeBucket
	SkipMakeBucket bool
}

// Client S3 兼容对象存储客户端。S3 未配置（Endpoint 为空）时返回
// Disabled 实例：平台其余功能不受影响，仅 git_clone 节点执行时报配置缺失
type Client struct {
	mc             *minio.Client
	presignMC      *minio.Client
	bucket         string
	region         string
	skipMakeBucket bool
	ttl            time.Duration
	disabled       bool
}

// ErrDisabled S3 未启用时调用的统一错误（executor 层转成可诊断的配置提示）
var ErrDisabled = errors.New("平台未配置对象存储（S3_ENDPOINT / S3_ACCESS_KEY / S3_SECRET_KEY）")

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

func trimSchemeAndResolveTLS(raw string, defaultSecure bool) (host string, secure bool) {
	secure = defaultSecure
	host = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(host, "https://"):
		secure = true
		host = strings.TrimPrefix(host, "https://")
	case strings.HasPrefix(host, "http://"):
		secure = false
		host = strings.TrimPrefix(host, "http://")
	}
	return strings.TrimRight(host, "/"), secure
}

// New 构造对象存储客户端：Endpoint 为空返回 Disabled 实例（不视为错误），
// 其余构造失败（endpoint 非法/密钥空/寻址风格非法等）返回错误由调用方决定降级策略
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
	lookup, err := parseBucketLookup(cfg.BucketLookup)
	if err != nil {
		return nil, err
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = defaultS3Region
	}

	endpoint, secure := trimSchemeAndResolveTLS(cfg.Endpoint, cfg.Secure)
	mc, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       secure,
		Region:       region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化对象存储客户端失败: %w", err)
	}

	presignMC := mc
	if p := strings.TrimSpace(cfg.PresignEndpoint); p != "" {
		pEndpoint, pSecure := trimSchemeAndResolveTLS(p, secure)
		pmc, perr := minio.New(pEndpoint, &minio.Options{
			Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
			Secure:       pSecure,
			Region:       region,
			BucketLookup: lookup,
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
	return &Client{
		mc:             mc,
		presignMC:      presignMC,
		bucket:         cfg.Bucket,
		region:         region,
		skipMakeBucket: cfg.SkipMakeBucket,
		ttl:            ttl,
	}, nil
}

// Enabled S3 是否可用（Disabled/零值实例的所有操作返回 ErrDisabled）
func (c *Client) Enabled() bool { return !c.disabled && c.mc != nil }

func (c *Client) presignClient() *minio.Client {
	if c.presignMC != nil {
		return c.presignMC
	}
	return c.mc
}

// Bucket 工作区桶名（诊断信息用）
func (c *Client) Bucket() string { return c.bucket }

// Region 对象存储区域
func (c *Client) Region() string { return c.region }

// EnsureBucket 幂等确保工作区桶存在（平台启动时调用；SkipMakeBucket=true 时仅探测不调账号级 MakeBucket）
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
	if c.skipMakeBucket {
		return fmt.Errorf("工作区桶 %q 不存在（已启用 S3_SKIP_MAKE_BUCKET 跳过账号级自动建桶，请预先在对象存储中创建该桶）", c.bucket)
	}
	if err := c.mc.MakeBucket(ctx, c.bucket, minio.MakeBucketOptions{Region: c.region}); err != nil {
		return fmt.Errorf("创建工作区桶失败: %w", err)
	}
	return nil
}

// EnsureWorkspaceLifecycle 为工作区桶 runs/ 中转前缀配置自动过期 Lifecycle 规则（days<=0 默认 3 天）。
// 当外置对象存储不支持 S3 Lifecycle API 或子账号无 PutLifecycleConfiguration 权限时，
// 记录告警日志并优雅降级（不阻断平台启动），由 CleanupExpiredPrefix 后台定时清扫兜底。
func (c *Client) EnsureWorkspaceLifecycle(ctx context.Context, days int) error {
	if c.disabled {
		return ErrDisabled
	}
	if days <= 0 {
		days = defaultWorkspaceLifecycleTTL
	}
	rule := lifecycle.Rule{
		ID:         workspaceLifecycleRuleID,
		Status:     "Enabled",
		RuleFilter: lifecycle.Filter{Prefix: workspaceRunsPrefix},
		Expiration: lifecycle.Expiration{Days: lifecycle.ExpirationDays(days)},
	}

	lc := lifecycle.NewConfiguration()
	if existing, err := c.mc.GetBucketLifecycle(ctx, c.bucket); err == nil && existing != nil {
		for _, r := range existing.Rules {
			if r.ID != workspaceLifecycleRuleID {
				lc.Rules = append(lc.Rules, r)
			}
		}
	}
	lc.Rules = append(lc.Rules, rule)

	if err := c.mc.SetBucketLifecycle(ctx, c.bucket, lc); err != nil {
		logger.L.Warn("配置对象存储工作区 runs/ 自动过期 Lifecycle 失败，已优雅降级为后台定时清扫兜底（不阻断启动）",
			zap.String("bucket", c.bucket),
			zap.Int("ttl_days", days),
			zap.Error(err),
		)
		return nil
	}
	return nil
}

// CleanupExpiredPrefix 后台定时清扫过期工作区中转对象兜底方法（兼容不支持 Lifecycle API 的外置对象存储）。
// prefix 为空时默认清扫 "runs/"；为安全起见仅允许清扫 "runs/" 子树下的对象，maxAge<=0 默认 72h（3 天）。
func (c *Client) CleanupExpiredPrefix(ctx context.Context, prefix string, maxAge time.Duration) (int, error) {
	if c.disabled {
		return 0, ErrDisabled
	}
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = workspaceRunsPrefix
	}
	if !strings.HasPrefix(prefix, workspaceRunsPrefix) || strings.Contains(prefix, "..") {
		return 0, fmt.Errorf("工作区过期清扫前缀非法（必须位于 runs/ 下）: %q", prefix)
	}
	if maxAge <= 0 {
		maxAge = time.Duration(defaultWorkspaceLifecycleTTL) * 24 * time.Hour
	}

	cutoff := time.Now().Add(-maxAge)
	deleted := 0
	opts := minio.ListObjectsOptions{Prefix: prefix, Recursive: true}
	for obj := range c.mc.ListObjects(ctx, c.bucket, opts) {
		if obj.Err != nil {
			return deleted, fmt.Errorf("列出过期工作区对象失败: %w", obj.Err)
		}
		if obj.Key == "" || obj.LastModified.IsZero() || !obj.LastModified.Before(cutoff) {
			continue
		}
		if err := c.mc.RemoveObject(ctx, c.bucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			var resp minio.ErrorResponse
			if errors.As(err, &resp) && resp.Code == "NoSuchKey" {
				continue
			}
			return deleted, fmt.Errorf("清扫过期工作区对象 %s 失败: %w", obj.Key, err)
		}
		deleted++
	}
	return deleted, nil
}

// PresignPutObject 生成上传用短时效签名 URL（交给 git_clone Job 的 curl -T），平台长期 AK/SK 不进集群
func (c *Client) PresignPutObject(ctx context.Context, key string) (string, error) {
	return c.presign(ctx, http.MethodPut, key, 0)
}

// PresignGetObjectTTL 同 PresignGetObject，但允许调用方指定 TTL
func (c *Client) PresignGetObjectTTL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	return c.presign(ctx, http.MethodGet, key, ttl)
}

// GetObject 流式读取指定对象及字节大小（供平台后端鉴权代理下载持久化 SARIF 报告，避免浏览器直连内网 MinIO）
func (c *Client) GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if c.disabled {
		return nil, 0, ErrDisabled
	}
	if err := validateKey(key); err != nil {
		return nil, 0, err
	}
	obj, err := c.mc.GetObject(ctx, c.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, 0, fmt.Errorf("打开对象失败: %w", err)
	}
	stat, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		var resp minio.ErrorResponse
		if errors.As(err, &resp) && resp.Code == "NoSuchKey" {
			return nil, 0, fmt.Errorf("报告对象不存在或已过期: %s", key)
		}
		return nil, 0, fmt.Errorf("读取对象元数据失败: %w", err)
	}
	return obj, stat.Size, nil
}

// ValidateObjectKey 对象键白名单校验（runs/<uuid>/<文件名>）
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

var keyPattern = regexp.MustCompile(`^runs/[0-9a-fA-F-]{36}/[A-Za-z0-9._-]+$`)
var runPrefixPattern = regexp.MustCompile(`^runs/[0-9a-fA-F-]{36}/$`)

// DeletePrefix 删除指定 run 前缀下的全部对象（终态回收）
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
