package registry

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

// TestGuardedDialBlocksPrivateResolve 拨号时刻复查（P2-1 rebinding 缓解）：
// 域名在 dial 时刻解析出内网 IP 即整体拒绝——即使候选列表里还有可连的
// 公网/回环地址，也不得静默跳过被拒候选继续拨号
func TestGuardedDialBlocksPrivateResolve(t *testing.T) {
	blockPrivateGuard(t)
	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{
		{IP: net.ParseIP("10.0.0.8")},  // 内网候选在前
		{IP: net.ParseIP("127.0.0.1")}, // 本机可连地址在后
	}})
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })

	_, err := guardedDialContext(context.Background(), "tcp", "harbor.example.com:443")
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("拨号时刻解析到内网应拒绝并包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// TestGuardedDialPassesIPLiteral IP 字面量目标不做拨号复查（无 DNS 环节、无 rebinding）：
// URL 入口（ClientFor/ProbeCredential）已拒绝内网字面量，这里保证 httptest 等
// 回环字面量 dial 不被误拦（release 模式下同样直连）
func TestGuardedDialPassesIPLiteral(t *testing.T) {
	blockPrivateGuard(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	defer ln.Close()
	conn, err := guardedDialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("IP 字面量应直接拨号: %v", err)
	}
	_ = conn.Close()
}

// TestGuardedDialDevModeDirect 开发模式直连（与 ValidateEndpointURL 同语义）
func TestGuardedDialDevModeDirect(t *testing.T) {
	prevAllow := allowPrivateEndpoints
	prevResolver := dnsResolver
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prevAllow) })
	SetDNSResolver(&fakeResolver{err: errors.New("开发模式不应发起 DNS 查询")})
	t.Cleanup(func() { SetDNSResolver(prevResolver) })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	defer ln.Close()
	conn, err := guardedDialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("开发模式应直连: %v", err)
	}
	_ = conn.Close()
}

// TestGuardedDialResolveFailure 域名解析失败按不可确认公网处理，拒绝连接
func TestGuardedDialResolveFailure(t *testing.T) {
	blockPrivateGuard(t)
	SetDNSResolver(&fakeResolver{err: errors.New("nxdomain")})
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })

	_, err := guardedDialContext(context.Background(), "tcp", "harbor.example.com:443")
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("解析失败应拒绝: %v", err)
	}
}

// TestGuardedDialResolveTimeout 慢速 resolver 下 guard 受 dnsResolveTimeout 约束
// （防拨号复查阻塞请求关键路径）
func TestGuardedDialResolveTimeout(t *testing.T) {
	blockPrivateGuard(t)
	slow := &slowResolver{delay: dnsResolveTimeout + 3*time.Second}
	SetDNSResolver(slow)
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })

	start := time.Now()
	_, _ = guardedDialContext(context.Background(), "tcp", "harbor.example.com:443")
	if elapsed := time.Since(start); elapsed > dnsResolveTimeout+time.Second {
		t.Fatalf("guard 耗时应受 dnsResolveTimeout 约束，实际 %v", elapsed)
	}
}

// slowResolver 模拟 DNS 慢/挂起（验证超时上限）
type slowResolver struct {
	delay time.Duration
}

func (r *slowResolver) LookupIPAddr(ctx context.Context, _ string) ([]net.IPAddr, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(r.delay):
		return nil, errors.New("slow resolver")
	}
}

// TestGuardedDialProxyHostBypass 拨号目标是环境变量配置的出口代理本身时
// 跳过内网黑名单（代理是受信基础设施，误杀会断掉内网代理形态）
func TestGuardedDialProxyHostBypass(t *testing.T) {
	blockPrivateGuard(t)
	proxyHosts = sync.OnceValue(func() map[string]struct{} {
		return map[string]struct{}{"10.1.2.3": {}}
	})
	t.Cleanup(func() { proxyHosts = sync.OnceValue(defaultProxyHosts) })

	// 代理主机 10.1.2.3 是内网 IP：若未绕过黑名单，DialContext 会整体拒绝；
	// 绕过语义下走真实拨号（拨不通代理只返回普通网络错误，非 ErrRegistryConnectionFailed）
	_, derr := guardedDialContext(context.Background(), "tcp", "10.1.2.3:3128")
	if derr != nil && errors.Is(derr, ErrRegistryConnectionFailed) {
		t.Fatalf("出口代理地址不应被内网黑名单拒绝: %v", derr)
	}
}

// TestIsBlockedIPExtendedRanges IsPrivate 不覆盖的特殊网段
func TestIsBlockedIPExtendedRanges(t *testing.T) {
	blocked := []string{
		"100.64.1.1",    // CGNAT
		"100.127.255.1", // CGNAT 上界
		"198.18.0.1",    // IETF 基准测试段
		"198.19.255.1",
		"0.1.2.3",   // 0.0.0.0/8
		"224.0.0.5", // 组播
		"127.0.0.1", // 回归：既有判定不受影响
		"10.0.0.1",
		"169.254.169.254",
		"::1",
		"fe80::1",
		"fc00::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("测试数据非法: %s", s)
		}
		if !isBlockedIP(ip) {
			t.Fatalf("%s 应被拦截", s)
		}
	}
	allowed := []string{
		"93.184.216.34", // 公网
		"8.8.8.8",
		"2606:4700::1111", // 公网 IPv6
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("测试数据非法: %s", s)
		}
		if isBlockedIP(ip) {
			t.Fatalf("%s 不应被拦截", s)
		}
	}
}
