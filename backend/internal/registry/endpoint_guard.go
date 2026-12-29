package registry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/unideploy/unideploy/internal/netguard"
)

// ErrRegistryConnectionFailed 仓库连接失败的统一对外错误：
// 下游 HTTP 响应体与内部端点细节不拼入错误文案，防止半盲 SSRF 探测内网
// （攻击者仅凭"成功/失败"与状态码无法推断内网服务内容）
var ErrRegistryConnectionFailed = errors.New("registry connection failed")

// allowPrivateEndpoints 仓库端点是否允许指向内网/回环地址：
// 内网自建 Harbor 是预期部署形态，debug 模式默认放行；
// release 模式默认拒绝，内网 Harbor 部署经 REGISTRY_ALLOW_PRIVATE_ENDPOINTS=1 显式放行。
// 链路本地/云元数据地址（169.254.0.0/16 等）不在此开关放行范围内——任何模式都拒绝。
// main 启动时按配置显式注入
var allowPrivateEndpoints = true

// SetAllowPrivateEndpoints 显式开关内网端点放行（生产启动路径按配置注入；测试可临时覆盖）
func SetAllowPrivateEndpoints(allow bool) {
	allowPrivateEndpoints = allow
}

// ipResolver DNS 解析的最小接口（net.DefaultResolver 天然满足，测试可注入假实现）
type ipResolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// dnsResolver 可注入的 DNS 解析器：单测用假 resolver 模拟"公网域名解析到内网 IP"
var dnsResolver ipResolver = net.DefaultResolver

// SetDNSResolver 替换全局 DNS 解析器（仅测试使用）
func SetDNSResolver(r ipResolver) {
	dnsResolver = r
}

// dnsResolveTimeout 单次域名解析超时：guard 在请求关键路径与重定向回调中执行，
// 超时要远小于 http.Client 整体超时
const dnsResolveTimeout = 3 * time.Second

// ValidateEndpointURL 校验仓库基础地址（scheme://host）的公网性：
//   - scheme 仅允许 http/https，host 不能为空
//   - host 为 IP 字面量时，回环/私网/链路本地/未指定地址一律拒绝（SSRF 首道防线，
//     如 127.0.0.1、169.254.169.254 云元数据、10/172.16/192.168 网段、::1）
//   - host 为域名时拒绝 localhost 变体与常见内网专用域后缀
//   - host 为域名时再做 DNS 复查：解析出的全部 IP 重新过黑名单，
//     阻断"公网域名解析到内网 IP"的绕过（重定向到该类域名同样在此拒绝）
//   - allowPrivateEndpoints=true（开发模式）时跳过全部内网判定与 DNS 复查
//
// 域名目标的 DNS rebinding（校验后、建连前解析结果漂移）由 guardedDialContext
// 在拨号时刻二次复查兜底；IP 字面量目标无 DNS 环节，入口校验已覆盖
func ValidateEndpointURL(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}
	if allowPrivateEndpoints {
		// 放行内网 Harbor 不等于放行云元数据：链路本地地址永远不是合法仓库端点
		if u, err := url.Parse(trimmed); err == nil {
			if host := u.Hostname(); host != "" {
				if ip := net.ParseIP(host); ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
					return fmt.Errorf("%w: 不允许指向链路本地/云元数据地址: %s", ErrRegistryConnectionFailed, host)
				}
			}
		}
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: 仓库地址无法解析", ErrRegistryConnectionFailed)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: 仓库地址仅支持 http/https", ErrRegistryConnectionFailed)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: 仓库地址缺少主机名", ErrRegistryConnectionFailed)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return fmt.Errorf("%w: 不允许指向内网/回环地址: %s", ErrRegistryConnectionFailed, host)
		}
		return nil
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("%w: 不允许指向本机地址: %s", ErrRegistryConnectionFailed, host)
	}
	for _, suffix := range []string{".local", ".internal", ".localdomain", ".lan", ".corp"} {
		if strings.HasSuffix(lower, suffix) {
			return fmt.Errorf("%w: 不允许指向内网域名: %s", ErrRegistryConnectionFailed, host)
		}
	}
	// DNS 复查：解析出的全部 IP 逐个复查黑名单（多记录 A/AAAA 任一命中即拒绝；
	// 解析失败按不可确认公网处理，宁可拒绝也不放行）
	ctx, cancel := context.WithTimeout(context.Background(), dnsResolveTimeout)
	defer cancel()
	addrs, err := dnsResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("%w: 域名解析失败: %s", ErrRegistryConnectionFailed, host)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: 域名无解析记录: %s", ErrRegistryConnectionFailed, host)
	}
	for _, addr := range addrs {
		if isBlockedIP(addr.IP) {
			return fmt.Errorf("%w: 域名解析到内网/回环地址: %s", ErrRegistryConnectionFailed, host)
		}
	}
	return nil
}

// maxRedirectHops registry 客户端重定向跳数上限
const maxRedirectHops = 3

// newRegistryHTTPClient registry 客户端统一 http.Client：
// 每一跳重定向目标 URL 重新走 ValidateEndpointURL 校验（302 跳内网/内网域名即拒绝），
// 跳数超过上限即中止，防止重定向链无限跟随；
// release 模式替换 DialContext 为拨号时刻复查（guardedDialContext，防 DNS rebinding）
func newRegistryHTTPClient(timeout time.Duration) *http.Client {
	return newRegistryHTTPClientWithTLS(timeout, false)
}

// newRegistryHTTPClientWithTLS 按需支持内网自签证书 Harbor 跳过 TLS 证书校验，同时保留 SSRF 重定向与拨号守卫。
func newRegistryHTTPClientWithTLS(timeout time.Duration, insecureSkipVerify bool) *http.Client {
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirectHops {
				return fmt.Errorf("%w: 重定向超过 %d 跳上限", ErrRegistryConnectionFailed, maxRedirectHops)
			}
			if err := ValidateEndpointURL(req.URL.String()); err != nil {
				return fmt.Errorf("%w: 重定向目标被拒绝", err)
			}
			return nil
		},
	}
	if !insecureSkipVerify {
		if allowPrivateEndpoints {
			return client // 开发模式：不做拨号时刻复查（本地 Harbor 是常见形态）
		}
		client.Transport = guardedTransport
		return client
	}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, //nolint:gosec // 仅在凭证显式开启 InsecureSkipTLSVerify 时生效
		},
	}
	if !allowPrivateEndpoints {
		tr.DialContext = guardedDialContext
	}
	client.Transport = tr
	return client
}

// guardedTransport release 模式共享 Transport：拨号时刻复查 + 出口代理跟随环境变量
var guardedTransport = &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	DialContext:         guardedDialContext,
	ForceAttemptHTTP2:   true,
	MaxIdleConns:        100,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
}

// guardedDialContext 拨号时刻复查（P2-1 DNS rebinding 缓解）：
// ValidateEndpointURL 的校验与实际建连之间存在 TOCTOU 窗口——域名在两次解析之间
// 可能从公网 IP 漂移到内网 IP（rebinding 攻击面）。这里在 dial 时刻对将连接的
// 候选 IP 重新过黑名单，任一命中即整体拒绝（不静默跳到下一候选）。
// TLS SNI/证书校验不受影响：Transport 的 ServerName 取自请求 URL 主机名，与实际
// 拨号 IP 无关。
// IP 字面量目标不做拨号复查：字面量无 DNS 环节、不存在 rebinding，入口校验
// （ClientFor / ProbeCredential 的 ValidateEndpointURL）已覆盖
var proxyHosts = sync.OnceValue(defaultProxyHosts)

// defaultProxyHosts 从环境变量解析出口代理主机集合（HTTP_PROXY/HTTPS_PROXY，含大小写变体）。
// 走代理时 Transport 的 DialContext 收到的是代理地址而非目标地址：
//   - 代理是运维显式配置的受信基础设施，对其套内网黑名单会误杀内网代理形态；
//   - 经代理流量的真实目标 IP 在 dial 时刻不可见，本防线不覆盖该形态
//     （目标侧校验仍由 ValidateEndpointURL 入口检查 + 重定向回调兜底）
func defaultProxyHosts() map[string]struct{} {
	hosts := map[string]struct{}{}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				hosts[strings.ToLower(u.Hostname())] = struct{}{}
			}
		}
	}
	return hosts
}

func guardedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if allowPrivateEndpoints {
		// 开发模式与 ValidateEndpointURL 同语义：全部内网判定关闭，直连
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: 目标地址缺少端口: %s", ErrRegistryConnectionFailed, addr)
	}
	if _, isProxy := proxyHosts()[strings.ToLower(host)]; isProxy {
		// 拨的是出口代理本身：受信基础设施，跳过黑名单直连（注释见 proxyHosts）
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		// Go 的 transport 对 IP 字面量 URL 不会发起 DNS 查询，直接按原地址拨号
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	resolverCtx, cancel := context.WithTimeout(ctx, dnsResolveTimeout)
	defer cancel()
	addrs, err := dnsResolver.LookupIPAddr(resolverCtx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: 目标域名解析失败: %s", ErrRegistryConnectionFailed, host)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: 目标域名无解析记录: %s", ErrRegistryConnectionFailed, host)
	}
	var lastErr error
	for _, a := range addrs {
		if isBlockedIP(a.IP) {
			return nil, fmt.Errorf("%w: 连接目标解析到内网/回环地址: %s", ErrRegistryConnectionFailed, host)
		}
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

// isBlockedIP 黑名单单一来源：委托 netguard（与出站 Webhook 防护同一网段集合）
func isBlockedIP(ip net.IP) bool {
	return netguard.IsBlockedIP(ip)
}

// swrRegionPattern 华为云 SWR 区域合法格式：region 会被拼进
// https://swr.<region>.myhuaweicloud.com 端点，放任特殊字符可能改写请求目标
var swrRegionPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// ValidateSWRRegion 校验 SWR 区域标识格式（空值交由必填项校验处理）
func ValidateSWRRegion(region string) error {
	trimmed := strings.ToLower(strings.TrimSpace(region))
	if trimmed == "" {
		return nil
	}
	if allowPrivateEndpoints {
		return nil
	}
	if !swrRegionPattern.MatchString(trimmed) {
		return fmt.Errorf("%w: SWR 区域格式非法: %s", ErrRegistryConnectionFailed, region)
	}
	return nil
}
