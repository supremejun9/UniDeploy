package registry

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
	"time"
)

// ErrRegistryConnectionFailed 仓库连接失败的统一对外错误：
// 下游 HTTP 响应体与内部端点细节不拼入错误文案，防止半盲 SSRF 探测内网
// （攻击者仅凭"成功/失败"与状态码无法推断内网服务内容）
var ErrRegistryConnectionFailed = errors.New("registry connection failed")

// allowPrivateEndpoints 仓库端点是否允许指向内网/回环地址：
// 开发/测试环境默认允许（本地与内网 Harbor 是常见部署形态），
// release 模式默认禁止。main 启动时按配置显式注入，未注入时按 APP_MODE 兜底推导
var allowPrivateEndpoints = !isReleaseMode()

func isReleaseMode() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("APP_MODE")), "release")
}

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
// 边界：本函数无法防 DNS rebinding（校验与实际请求两次解析结果可能不同），
// 仍由部署层出口网络策略兜底：生产容器不应具备直连内网元数据地址的路由
func ValidateEndpointURL(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}
	if allowPrivateEndpoints {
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
// 跳数超过上限即中止，防止重定向链无限跟随
func newRegistryHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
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
}

func isBlockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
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
