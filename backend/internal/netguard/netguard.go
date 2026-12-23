// Package netguard 出站 Webhook 共用的 SSRF 防护：配置入口、每一跳重定向、
// 实际拨号三处对目标地址做同一套内网/回环/链路本地/云元数据黑名单校验，
// 拨号时直连已校验的 IP（防 DNS rebinding）。
//
// 与 registry 端点守卫不同，这里没有开发模式全放行开关：确需访问内网通知
// 目标时经 OUTBOUND_WEBHOOK_ALLOWLIST 显式放行具体 CIDR/主机名
package netguard

import (
	"context"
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
)

// ErrNotAllowed 出站目标被 SSRF 防护拒绝
var ErrNotAllowed = errors.New("出站目标地址不允许")

const allowlistHint = "如确需访问请配置 OUTBOUND_WEBHOOK_ALLOWLIST"

// Resolver DNS 解析最小接口（net.DefaultResolver 天然满足，测试注入假实现）
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// DialFunc 底层拨号函数（测试注入以避免依赖真实公网）
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// dnsResolveTimeout 单次解析超时：入口、重定向回调、拨号三处都在请求关键路径上
const dnsResolveTimeout = 3 * time.Second

// maxRedirectHops 重定向跳数上限
const maxRedirectHops = 3

type allowlist struct {
	nets  []*net.IPNet
	hosts map[string]struct{}
}

var (
	mu       sync.RWMutex
	resolver Resolver = net.DefaultResolver
	dialer   DialFunc = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	allowed           = allowlist{hosts: map[string]struct{}{}}
)

func snapshot() (Resolver, DialFunc, allowlist) {
	mu.RLock()
	defer mu.RUnlock()
	return resolver, dialer, allowed
}

// extraBlockedNets IsPrivate 等标准判定不覆盖的特殊网段：CGNAT（运营商级 NAT，
// 含部分云内网段）、IETF 基准测试保留段、0.0.0.0/8（"本网络"历史语义）
var extraBlockedNets = mustCIDRs("100.64.0.0/10", "198.18.0.0/15", "0.0.0.0/8")

// blockedV6TransitionNets 整段拦截的 IPv6 过渡网段：IPv4-compatible（::/96，已废弃，
// To4 不识别会绕过 IPv4 判定）、本地 NAT64（64:ff9b:1::/48）、Teredo（2001::/32，
// 客户端 IPv4 经混淆无法可靠还原，正常 Webhook 目标不会是 Teredo 地址）
var blockedV6TransitionNets = mustCIDRs("::/96", "64:ff9b:1::/48", "2001::/32")

var (
	nat64WellKnownNet = mustCIDRs("64:ff9b::/96")[0]
	sixToFourNet      = mustCIDRs("2002::/16")[0]
)

func mustCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, n, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// IsBlockedIP 出站目标黑名单：回环、私网（含 fc00::/7）、链路本地单播/组播
// （含 169.254.169.254 云元数据、fe80::/10）、未指定地址、组播、
// 100.64.0.0/10、198.18.0.0/15、0.0.0.0/8；IPv4-mapped IPv6 按 IPv4 判定；
// IPv6 过渡地址：::/96、64:ff9b:1::/48、2001::/32 整段拦截，
// 64:ff9b::/96（NAT64）与 2002::/16（6to4）按内嵌 IPv4 判定
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if ip.To4() != nil {
		for _, n := range extraBlockedNets {
			if n.Contains(ip) {
				return true
			}
		}
		// IPv4 广播地址 255.255.255.255 不在上述判定内
		return ip.Equal(net.IPv4bcast)
	}
	if len(ip) != net.IPv6len {
		return true
	}
	for _, n := range blockedV6TransitionNets {
		if n.Contains(ip) {
			return true
		}
	}
	if nat64WellKnownNet.Contains(ip) {
		return IsBlockedIP(net.IPv4(ip[12], ip[13], ip[14], ip[15]))
	}
	if sixToFourNet.Contains(ip) {
		return IsBlockedIP(net.IPv4(ip[2], ip[3], ip[4], ip[5]))
	}
	return false
}

// hostnamePattern allowlist 主机名条目：仅精确主机名（不支持通配符/端口/scheme）
var hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// SetAllowlist 设置出站目标 allowlist（OUTBOUND_WEBHOOK_ALLOWLIST，启动时注入）：
// 条目为 CIDR、单个 IP 或精确主机名，空条目忽略；任一条目非法则整体报错且
// 不修改现有 allowlist（启动失败语义）。命中的目标在入口、重定向、拨号三处
// 一致跳过黑名单
func SetAllowlist(entries []string) error {
	next := allowlist{hosts: map[string]struct{}{}}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, n, err := net.ParseCIDR(entry)
			if err != nil {
				return fmt.Errorf("OUTBOUND_WEBHOOK_ALLOWLIST 条目 %q 不是合法 CIDR", entry)
			}
			if err := checkAllowlistPrefix(entry, n); err != nil {
				return err
			}
			next.nets = append(next.nets, n)
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			bits := 128
			if v4 := ip.To4(); v4 != nil {
				ip, bits = v4, 32
			}
			next.nets = append(next.nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		host := normalizeHost(entry)
		if !hostnamePattern.MatchString(host) {
			return fmt.Errorf("OUTBOUND_WEBHOOK_ALLOWLIST 条目 %q 不是合法 CIDR 或精确主机名（不支持通配符/端口/协议前缀）", entry)
		}
		next.hosts[host] = struct{}{}
	}
	mu.Lock()
	allowed = next
	mu.Unlock()
	// 已建立的空闲连接是按旧 allowlist 校验的，变更后不得复用
	sharedTransport.CloseIdleConnections()
	return nil
}

// 最短允许前缀：allowlist 须是明确网段，禁止 0.0.0.0/0、::/0 一类全局放开
const (
	minAllowlistPrefixV4 = 8
	minAllowlistPrefixV6 = 32
)

func checkAllowlistPrefix(entry string, n *net.IPNet) error {
	ones, bits := n.Mask.Size()
	minOnes := minAllowlistPrefixV6
	if n.IP.To4() != nil {
		// IPv4-mapped 写法（::ffff:a.b.c.d/N）按 IPv4 前缀 N-96 计，与 Contains 的匹配语义一致
		if bits == 8*net.IPv6len {
			ones -= 96
		}
		minOnes = minAllowlistPrefixV4
	}
	if ones < minOnes {
		return fmt.Errorf("OUTBOUND_WEBHOOK_ALLOWLIST 条目 %q 网段过宽（IPv4 前缀不得短于 /%d，IPv6 不得短于 /%d），须配置明确网段而非全局放开",
			entry, minAllowlistPrefixV4, minAllowlistPrefixV6)
	}
	return nil
}

// SetAllowlistForTest 测试专用：替换 allowlist 并返回恢复函数（条目非法直接 panic）
func SetAllowlistForTest(entries []string) (restore func()) {
	_, _, prev := snapshot()
	if err := SetAllowlist(entries); err != nil {
		panic(err)
	}
	return func() {
		mu.Lock()
		allowed = prev
		mu.Unlock()
		sharedTransport.CloseIdleConnections()
	}
}

// SetResolverForTest 测试专用：替换 DNS 解析器并返回恢复函数
func SetResolverForTest(r Resolver) (restore func()) {
	mu.Lock()
	prev := resolver
	resolver = r
	mu.Unlock()
	return func() {
		mu.Lock()
		resolver = prev
		mu.Unlock()
	}
}

// SetDialerForTest 测试专用：替换底层拨号函数并返回恢复函数
func SetDialerForTest(d DialFunc) (restore func()) {
	mu.Lock()
	prev := dialer
	dialer = d
	mu.Unlock()
	sharedTransport.CloseIdleConnections()
	return func() {
		mu.Lock()
		dialer = prev
		mu.Unlock()
		sharedTransport.CloseIdleConnections()
	}
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func (a allowlist) hostAllowed(host string) bool {
	_, ok := a.hosts[host]
	return ok
}

func (a allowlist) ipAllowed(ip net.IP) bool {
	for _, n := range a.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ipPermitted allowlist 命中或不在黑名单
func (a allowlist) ipPermitted(ip net.IP) bool {
	return a.ipAllowed(ip) || !IsBlockedIP(ip)
}

func isLocalhostName(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

func blockedHostErr(host string) error {
	return fmt.Errorf("%w：%s 指向内网/回环/链路本地/云元数据地址，%s", ErrNotAllowed, host, allowlistHint)
}

// resolveVetted 解析域名并逐个复查：解析失败/无记录/任一 IP 受限均拒绝。
// 错误文案只含用户填写的主机名，不回显解析出的内网 IP
func resolveVetted(ctx context.Context, r Resolver, al allowlist, host string) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsResolveTimeout)
	defer cancel()
	addrs, err := r.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("%w：域名 %s 解析失败", ErrNotAllowed, host)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w：域名 %s 无解析记录", ErrNotAllowed, host)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if !al.hostAllowed(host) && !al.ipPermitted(a.IP) {
			return nil, fmt.Errorf("%w：域名 %s 解析到内网/回环/链路本地/云元数据地址，%s", ErrNotAllowed, host, allowlistHint)
		}
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// ValidateURL 出站 Webhook 目标校验（配置入口与发送前调用）：
//   - scheme 仅 http/https，host 必填
//   - IP 字面量直接过黑名单；域名拒绝 localhost/*.localhost，
//     并解析出全部 IP 逐个过黑名单（任一命中、解析失败、无记录均拒绝）
//   - allowlist 命中的主机名/IP 放行
//
// 校验与建连之间的 DNS 漂移由 NewClient 的拨号层复查兜底
func ValidateURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w：URL 为空", ErrNotAllowed)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w：URL 无法解析", ErrNotAllowed)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w：仅支持 http/https 协议", ErrNotAllowed)
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w：URL 缺少主机名", ErrNotAllowed)
	}
	r, _, al := snapshot()
	if al.hostAllowed(host) {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !al.ipPermitted(ip) {
			return blockedHostErr(host)
		}
		return nil
	}
	if isLocalhostName(host) {
		return blockedHostErr(host)
	}
	_, err = resolveVetted(context.Background(), r, al, host)
	return err
}

// proxyAddrs 出口代理地址集合（HTTP_PROXY/HTTPS_PROXY 含大小写变体），host:port 精确匹配。
// 走代理时拨号目标是代理本身：代理是运维显式配置的受信基础设施，不套黑名单；
// 经代理流量的真实目标在拨号层不可见，由入口校验 + 重定向回调兜底。
// 必须精确到端口：代理常落在环回/内网主机上，若仅按 host 豁免，发往该主机
// 其他端口的直拨会跟着绕过守卫（等于对该主机整机的 SSRF 放行）。
// 每次拨号现读环境变量（开销远小于建连），代理热更新即时生效，测试也可用
// t.Setenv 动态调整
func proxyAddrs() map[string]struct{} {
	addrs := map[string]struct{}{}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw == "" {
			continue
		} else if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			port := u.Port()
			if port == "" {
				// 与 http.Transport 的 canonicalAddr 默认端口口径一致
				if u.Scheme == "https" {
					port = "443"
				} else {
					port = "80"
				}
			}
			addrs[net.JoinHostPort(normalizeHost(u.Hostname()), port)] = struct{}{}
		}
	}
	return addrs
}

// guardedDialContext 拨号时刻复查（不依赖入口校验，自足）：
// IP 字面量直接过黑名单；域名重新解析，全部候选 IP 先整体复查（任一受限即拒绝，
// 不静默跳到下一候选），再逐个直拨已校验 IP（防二次解析漂移）。
// TLS SNI/证书校验取自请求 URL 主机名，不受直拨 IP 影响
func guardedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	r, dial, al := snapshot()
	rawHost, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w：目标地址缺少端口", ErrNotAllowed)
	}
	host := normalizeHost(rawHost)
	if _, isProxy := proxyAddrs()[net.JoinHostPort(host, port)]; isProxy {
		return dial(ctx, network, addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !al.ipPermitted(ip) {
			return nil, blockedHostErr(host)
		}
		return dial(ctx, network, addr)
	}
	if !al.hostAllowed(host) && isLocalhostName(host) {
		return nil, blockedHostErr(host)
	}
	ips, err := resolveVetted(ctx, r, al, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, derr := dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

// sharedTransport 包级共享 Transport：通知器随配置热更新重建、调用方各自 NewClient，
// 独占 Transport 会让连接池用完即弃；DialContext 每次读取当前守卫状态，共享安全
var sharedTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           guardedDialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   20,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: time.Second,
}

// NewClient 出站 Webhook 专用 http.Client：每跳重定向重新 ValidateURL 且最多 3 跳，
// 拨号时刻复查目标地址（guardedDialContext）
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: sharedTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirectHops {
				return fmt.Errorf("%w：重定向超过 %d 跳上限", ErrNotAllowed, maxRedirectHops)
			}
			if err := ValidateURL(req.URL.String()); err != nil {
				return fmt.Errorf("重定向目标被拒绝: %w", err)
			}
			return nil
		},
	}
}

// IsMetadataIP 云元数据/链路本地地址黑名单：链路本地单播/组播（169.254.0.0/16、
// fe80::/10）、0.0.0.0/8、未指定地址及 IPv6 过渡封装网段（::/96、64:ff9b::/96、2002::/16）。
// 任何出站客户端（含允许内网的受信基础设施客户端）都不得访问。
func IsMetadataIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 0 || v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsUnspecified()
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip16 := ip.To16(); ip16 != nil {
		// ::/96（IPv4 兼容）、64:ff9b::/96（NAT64）、2002::/16（6to4）均可能内嵌 169.254.169.254
		isZero96 := true
		for i := 0; i < 12; i++ {
			if ip16[i] != 0 {
				isZero96 = false
				break
			}
		}
		if isZero96 {
			return true
		}
		if ip16[0] == 0x00 && ip16[1] == 0x64 && ip16[2] == 0xff && ip16[3] == 0x9b {
			return true
		}
		if ip16[0] == 0x20 && ip16[1] == 0x02 {
			return true
		}
	}
	return false
}

// ValidateInfraURL 受信基础设施出站目标校验（ArgoCD/Jenkins/GitLab 重定向目标用）：
// schema 仅 http/https、主机必填，IP 字面量拒绝链路本地/云元数据/未指定地址；
// 与 ValidateURL 不同，私网与回环地址放行（内网服务是平台核心对接形态），
// 域名目标的 DNS 复查由 NewInfraClient 的拨号层完成
func ValidateInfraURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w：URL 为空", ErrNotAllowed)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w：URL 无法解析", ErrNotAllowed)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w：仅支持 http/https 协议", ErrNotAllowed)
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w：URL 缺少主机名", ErrNotAllowed)
	}
	if ip := net.ParseIP(host); ip != nil && IsMetadataIP(ip) {
		return fmt.Errorf("%w：%s 指向链路本地/云元数据或未指定地址", ErrNotAllowed, host)
	}
	return nil
}

// infraGuardedDialContext 受信基础设施客户端拨号复查：IP 字面量直接拦元数据段；
// 域名重新解析，任一候选命中链路本地/云元数据/未指定地址即整体拒绝，
// 再逐个直拨已校验 IP（防 DNS rebinding）；私网/回环候选照常拨号
func infraGuardedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	r, dial, _ := snapshot()
	rawHost, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w：目标地址缺少端口", ErrNotAllowed)
	}
	host := normalizeHost(rawHost)
	if _, isProxy := proxyAddrs()[net.JoinHostPort(host, port)]; isProxy {
		return dial(ctx, network, addr)
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsMetadataIP(ip) {
			return nil, fmt.Errorf("%w：%s 指向链路本地/云元数据或未指定地址", ErrNotAllowed, host)
		}
		return dial(ctx, network, addr)
	}
	resolveCtx, cancel := context.WithTimeout(ctx, dnsResolveTimeout)
	defer cancel()
	addrs, err := r.LookupIPAddr(resolveCtx, host)
	if err != nil {
		return nil, fmt.Errorf("%w：域名 %s 解析失败", ErrNotAllowed, host)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w：域名 %s 无解析记录", ErrNotAllowed, host)
	}
	for _, a := range addrs {
		if IsMetadataIP(a.IP) {
			return nil, fmt.Errorf("%w：域名 %s 解析到链路本地/云元数据地址", ErrNotAllowed, host)
		}
	}
	var lastErr error
	for _, a := range addrs {
		conn, derr := dial(ctx, network, net.JoinHostPort(a.IP.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("%w：域名 %s 无可用连接地址", ErrNotAllowed, host)
}

// infraTransport 受信基础设施客户端共享 Transport：ArgoCD/Jenkins/GitLab 等
// 对接内网服务是正常形态（放行私网/回环），但不允许被指向云元数据/链路本地地址
var infraTransport = &http.Transport{
	Proxy:               http.ProxyFromEnvironment,
	DialContext:         infraGuardedDialContext,
	ForceAttemptHTTP2:   true,
	MaxIdleConns:        100,
	MaxIdleConnsPerHost: 20,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
}

// NewInfraClient 平台受信基础设施出站 http.Client：允许私网/回环目标，
// 拨号时刻阻断链路本地/云元数据地址；重定向最多 3 跳且每跳重新校验
func NewInfraClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: infraTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirectHops {
				return fmt.Errorf("%w：重定向超过 %d 跳上限", ErrNotAllowed, maxRedirectHops)
			}
			if err := ValidateInfraURL(req.URL.String()); err != nil {
				return fmt.Errorf("重定向目标被拒绝: %w", err)
			}
			return nil
		},
	}
}
