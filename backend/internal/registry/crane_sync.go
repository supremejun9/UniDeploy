package registry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/netguard"
)

// SyncImageRequest 跨仓流式镜像同步请求：
// 基于 go-containerregistry 实现无特权、纯内存流式拷贝，兼容单架构镜像与多架构 OCI Index。
type SyncImageRequest struct {
	SourceRef          string
	TargetRef          string
	SourceCred         CredentialParams
	TargetCred         CredentialParams
	InsecureSkipVerify bool
}

// SyncImageResult 跨仓镜像同步回执
type SyncImageResult struct {
	SourceRef    string `json:"source_ref"`
	TargetRef    string `json:"target_ref"`
	SourceDigest string `json:"source_digest"`
	TargetDigest string `json:"target_digest"`
	Copied       bool   `json:"copied"`
	Skipped      bool   `json:"skipped"`
}

// AllowPrivateEndpoints 返回当前是否允许镜像仓库端点指向内网/回环地址。
func AllowPrivateEndpoints() bool {
	return allowPrivateEndpoints
}

// SyncImageAcrossRegistries 无特权纯内存跨仓流式镜像同步：
//  1. 校验源/目标端点合法性与 SSRF 策略（放行内网 Harbor 或严格公网校验）；
//  2. 构建源端与目标端独立认证（华为云 SWR 自动经 SWRDockerLoginCredential 派生 V2 口令）；
//  3. 先通过 crane.Digest 获取源镜像 Digest，再探测目标端——若目标已存在且 Digest 一致则幂等跳过；
//  4. 否则通过 remote Puller/Pusher 纯内存流式同步（兼容单架构与 multi-arch OCI Index，不落宿主机磁盘）；
//  5. 写入完成后再次调用 crane.Digest 强校验 targetDigest == sourceDigest。
func SyncImageAcrossRegistries(ctx context.Context, req SyncImageRequest) (*SyncImageResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	srcRaw := strings.TrimSpace(req.SourceRef)
	dstRaw := strings.TrimSpace(req.TargetRef)
	if srcRaw == "" {
		return nil, errors.New("源镜像引用不能为空")
	}
	if dstRaw == "" {
		return nil, errors.New("目标镜像引用不能为空")
	}

	srcScheme, srcHost, _, _, err := ParseImageReference(srcRaw)
	if err != nil {
		return nil, fmt.Errorf("解析源镜像引用失败: %w", err)
	}
	dstScheme, dstHost, _, _, err := ParseImageReference(dstRaw)
	if err != nil {
		return nil, fmt.Errorf("解析目标镜像引用失败: %w", err)
	}

	resolvedSrcScheme := srcScheme
	if resolvedSrcScheme == "" {
		resolvedSrcScheme = resolveSchemeForHost(srcHost, req.SourceCred.RegistryURL)
	}
	resolvedDstScheme := dstScheme
	if resolvedDstScheme == "" {
		resolvedDstScheme = resolveSchemeForHost(dstHost, req.TargetCred.RegistryURL)
	}

	if err := validateCraneEndpoint(resolvedSrcScheme + "://" + srcHost); err != nil {
		return nil, fmt.Errorf("源仓库地址校验失败: %w", err)
	}
	if err := validateCraneEndpoint(resolvedDstScheme + "://" + dstHost); err != nil {
		return nil, fmt.Errorf("目标仓库地址校验失败: %w", err)
	}

	srcAuth, err := buildCraneAuthenticator(srcHost, req.SourceCred)
	if err != nil {
		return nil, fmt.Errorf("构建源仓库认证失败: %w", err)
	}
	dstAuth, err := buildCraneAuthenticator(dstHost, req.TargetCred)
	if err != nil {
		return nil, fmt.Errorf("构建目标仓库认证失败: %w", err)
	}

	srcRT, cleanupSrc := newCraneRoundTripper(req.InsecureSkipVerify || req.SourceCred.InsecureSkipTLSVerify)
	defer cleanupSrc()
	dstRT, cleanupDst := newCraneRoundTripper(req.InsecureSkipVerify || req.TargetCred.InsecureSkipTLSVerify)
	defer cleanupDst()

	srcRefStr := stripImageScheme(srcRaw)
	dstRefStr := stripImageScheme(dstRaw)

	srcOpts := buildCraneOptions(ctx, srcAuth, srcRT, resolvedSrcScheme == "http")
	dstOpts := buildCraneOptions(ctx, dstAuth, dstRT, resolvedDstScheme == "http")

	// 1. 拉取源镜像权威 Digest
	sourceDigest, err := crane.Digest(srcRefStr, srcOpts...)
	if err != nil {
		return nil, wrapCraneError("获取源镜像 Digest 失败", err)
	}
	if strings.TrimSpace(sourceDigest) == "" {
		return nil, errors.New("获取源镜像 Digest 为空")
	}

	// 2. 幂等检查：目标已存在且 Digest 完全一致则直接跳过拷贝
	if targetDigest, derr := crane.Digest(dstRefStr, dstOpts...); derr == nil && targetDigest != "" && targetDigest == sourceDigest {
		return &SyncImageResult{
			SourceRef:    req.SourceRef,
			TargetRef:    req.TargetRef,
			SourceDigest: sourceDigest,
			TargetDigest: targetDigest,
			Copied:       false,
			Skipped:      true,
		}, nil
	} else if derr != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// 3. 源/目标独立认证纯内存流式拷贝（同时支持单架构镜像与多架构 OCI Index）
	srcParsedOpts := crane.GetOptions(srcOpts...)
	dstParsedOpts := crane.GetOptions(dstOpts...)

	srcParsedRef, err := name.ParseReference(srcRefStr, srcParsedOpts.Name...)
	if err != nil {
		return nil, fmt.Errorf("解析源镜像名失败: %w", err)
	}
	dstParsedRef, err := name.ParseReference(dstRefStr, dstParsedOpts.Name...)
	if err != nil {
		return nil, fmt.Errorf("解析目标镜像名失败: %w", err)
	}

	puller, err := remote.NewPuller(srcParsedOpts.Remote...)
	if err != nil {
		return nil, wrapCraneError("初始化源仓库 Puller 失败", err)
	}
	pusher, err := remote.NewPusher(dstParsedOpts.Remote...)
	if err != nil {
		return nil, wrapCraneError("初始化目标仓库 Pusher 失败", err)
	}

	desc, err := puller.Get(ctx, srcParsedRef)
	if err != nil {
		return nil, wrapCraneError("拉取源镜像描述符失败", err)
	}
	if err := pusher.Push(ctx, dstParsedRef, desc); err != nil {
		return nil, wrapCraneError("推送镜像至目标仓库失败", err)
	}

	// 4. 写后强校验：确认目标仓库落盘 Digest 与源端 100% 一致
	targetDigest, err := crane.Digest(dstRefStr, dstOpts...)
	if err != nil {
		return nil, wrapCraneError("同步后校验目标镜像 Digest 失败", err)
	}
	if targetDigest != sourceDigest {
		return nil, fmt.Errorf("跨仓同步后 Digest 校验不一致: source=%s, target=%s", sourceDigest, targetDigest)
	}

	return &SyncImageResult{
		SourceRef:    req.SourceRef,
		TargetRef:    req.TargetRef,
		SourceDigest: sourceDigest,
		TargetDigest: targetDigest,
		Copied:       true,
		Skipped:      false,
	}, nil
}

func stripImageScheme(ref string) string {
	trimmed := strings.TrimSpace(ref)
	trimmed = strings.TrimPrefix(trimmed, "https://")
	trimmed = strings.TrimPrefix(trimmed, "http://")
	return strings.TrimLeft(trimmed, "/")
}

func buildCraneOptions(ctx context.Context, auth authn.Authenticator, rt http.RoundTripper, useHTTP bool) []crane.Option {
	opts := []crane.Option{
		crane.WithContext(ctx),
		crane.WithAuth(auth),
		crane.WithTransport(rt),
	}
	if useHTTP {
		opts = append(opts, crane.Insecure)
	}
	return opts
}

func buildCraneAuthenticator(host string, cred CredentialParams) (authn.Authenticator, error) {
	if cred.Type == model.CredentialTypeHuaweiCloudSWR {
		region := strings.TrimSpace(cred.Region)
		if region == "" {
			region = extractSWRRegionFromHost(host)
		}
		if err := ValidateSWRRegion(region); err != nil {
			return nil, err
		}
		if strings.TrimSpace(cred.Username) == "" || strings.TrimSpace(cred.Secret) == "" {
			return nil, fmt.Errorf("%w: SWR 凭证缺少 AccessKey 或 SecretKey", ErrUnauthorized)
		}
		user, pass := SWRDockerLoginCredential(region, cred.Username, cred.Secret)
		return &authn.Basic{Username: user, Password: pass}, nil
	}
	user, pass, err := resolveV2BasicAuth(host, cred)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(user) == "" && strings.TrimSpace(pass) == "" {
		return authn.Anonymous, nil
	}
	return &authn.Basic{Username: user, Password: pass}, nil
}

func validateCraneEndpoint(rawURL string) error {
	if AllowPrivateEndpoints() {
		if err := netguard.ValidateInfraURL(rawURL); err != nil {
			return fmt.Errorf("%w: %v", ErrRegistryConnectionFailed, err)
		}
		return nil
	}
	return ValidateEndpointURL(rawURL)
}

// craneRoundTripper 包装底层 http.Transport，对 crane/remote 发出的每一跳 HTTP 请求
// （含 Bearer 换票、Blob 重定向）执行与 netguard 一致的 SSRF 守卫。
type craneRoundTripper struct {
	base *http.Transport
}

func newCraneRoundTripper(insecureSkipVerify bool) (*craneRoundTripper, func()) {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           craneDialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	if insecureSkipVerify {
		tr.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // 允许内网自签证书 Harbor 显式开启
		}
	}
	return &craneRoundTripper{base: tr}, tr.CloseIdleConnections
}

func (t *craneRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: 空请求地址", ErrRegistryConnectionFailed)
	}
	if err := validateCraneEndpoint(req.URL.String()); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// craneDialContext 拨号层 SSRF 守卫：
//   - AllowPrivateEndpoints() == false：复用 guardedDialContext 拒绝所有内网/回环/元数据地址；
//   - AllowPrivateEndpoints() == true：放行内网自建 Harbor 与回环地址，但始终阻断云元数据/链路本地地址。
func craneDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if !AllowPrivateEndpoints() {
		return guardedDialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: 目标地址缺少端口: %s", ErrRegistryConnectionFailed, addr)
	}
	if _, isProxy := proxyHosts()[strings.ToLower(host)]; isProxy {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		if netguard.IsMetadataIP(ip) {
			return nil, fmt.Errorf("%w: 不允许指向链路本地/云元数据地址: %s", ErrRegistryConnectionFailed, host)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	resolveCtx, cancel := context.WithTimeout(ctx, dnsResolveTimeout)
	defer cancel()
	addrs, err := dnsResolver.LookupIPAddr(resolveCtx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: 目标域名解析失败: %s", ErrRegistryConnectionFailed, host)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: 目标域名无解析记录: %s", ErrRegistryConnectionFailed, host)
	}
	for _, a := range addrs {
		if netguard.IsMetadataIP(a.IP) {
			return nil, fmt.Errorf("%w: 连接目标解析到链路本地/云元数据地址: %s", ErrRegistryConnectionFailed, host)
		}
	}
	var lastErr error
	for _, a := range addrs {
		var d net.Dialer
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("%w: 目标域名无可用连接地址: %s", ErrRegistryConnectionFailed, host)
}

func wrapCraneError(action string, err error) error {
	if err == nil {
		return nil
	}
	var terr *transport.Error
	if errors.As(err, &terr) && (terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("%s: %w (%d)", action, ErrUnauthorized, terr.StatusCode)
	}
	return fmt.Errorf("%s: %w", action, err)
}
