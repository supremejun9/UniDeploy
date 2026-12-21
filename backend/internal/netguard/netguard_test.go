package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeResolver 按主机名返回预置解析序列：第 n 次查询取第 n 个结果，超出后重复最后一个
// （模拟"校验时公网、拨号时内网"的 DNS rebinding）
type fakeResolver struct {
	mu      sync.Mutex
	answers map[string][][]string
	calls   map[string]int
}

func newFakeResolver(answers map[string][][]string) *fakeResolver {
	return &fakeResolver{answers: answers, calls: map[string]int{}}
}

func (f *fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seq, ok := f.answers[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	i := f.calls[host]
	f.calls[host]++
	if i >= len(seq) {
		i = len(seq) - 1
	}
	out := make([]net.IPAddr, 0, len(seq[i]))
	for _, s := range seq[i] {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out, nil
}

// recordingDialer 记录全部拨号地址；redirect 非空时把拨号改投到该地址
// （让"公网 IP"目标落到本地 httptest，单测不依赖真实公网）
type recordingDialer struct {
	mu       sync.Mutex
	addrs    []string
	redirect string
}

func (d *recordingDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, addr)
	target := addr
	if d.redirect != "" {
		target = d.redirect
	}
	d.mu.Unlock()
	var nd net.Dialer
	return nd.DialContext(ctx, network, target)
}

func (d *recordingDialer) dialed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

// isolate 每个用例独立的守卫状态：空 allowlist + 指定 resolver + 记录型拨号器。
// 同时清空出口代理环境变量：守卫的代理豁免按环境变量取地址，宿主机若配置了
// HTTP_PROXY（如开发机代理），未隔离会让用例流量被代理劫持或误触豁免
func isolate(t *testing.T, r Resolver) *recordingDialer {
	t.Helper()
	if r == nil {
		r = newFakeResolver(nil)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
	}
	d := &recordingDialer{}
	t.Cleanup(SetAllowlistForTest(nil))
	t.Cleanup(SetResolverForTest(r))
	t.Cleanup(SetDialerForTest(d.dial))
	return d
}

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.9.9.9", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "100.127.255.254", "198.18.0.1", "198.19.255.1",
		"0.0.0.0", "0.1.2.3", "224.0.0.1", "239.1.1.1", "255.255.255.255",
		"::1", "::", "fe80::1", "fc00::1", "fd00::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
	}
	for _, s := range blocked {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("%s 应判为受限地址", s)
		}
	}
	allowed := []string{"93.184.216.34", "8.8.8.8", "100.128.0.1", "2606:4700::1111", "::ffff:93.184.216.34"}
	for _, s := range allowed {
		if IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("%s 为公网地址，不应拦截", s)
		}
	}
	if !IsBlockedIP(nil) {
		t.Error("nil IP 应按受限处理")
	}
}

// TestIsBlockedIPEmbeddedIPv4 内嵌 IPv4 的 IPv6 过渡地址：IPv4-compatible（::/96）、
// 本地 NAT64（64:ff9b:1::/48）、Teredo（2001::/32）整段拦截；
// 公共 NAT64（64:ff9b::/96）与 6to4（2002::/16）按内嵌 IPv4 判定
func TestIsBlockedIPEmbeddedIPv4(t *testing.T) {
	blocked := []string{
		"::127.0.0.1",
		"::10.0.0.1",
		"64:ff9b::7f00:1",
		"64:ff9b::a9fe:a9fe",
		"64:ff9b:1::5db8:d822",
		"2002:7f00:1::1",
		"2002:a00:1::1",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2",
	}
	for _, s := range blocked {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("%s 内嵌受限 IPv4 或属过渡网段，应拦截", s)
		}
	}
	for _, s := range []string{"64:ff9b::5db8:d822", "2002:5db8:d822::1", "2606:4700::1111"} {
		if IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("%s 内嵌公网 IPv4 / 公网 IPv6，不应拦截", s)
		}
	}
}

// TestSetAllowlistRejectsGlobalRanges allowlist 须是明确网段而非全局放开：
// IPv4 前缀短于 /8、IPv6 短于 /32（含 IPv4-mapped 写法）启动即失败并点名条目
func TestSetAllowlistRejectsGlobalRanges(t *testing.T) {
	isolate(t, nil)
	for _, bad := range []string{"0.0.0.0/0", "::/0", "10.0.0.0/7", "2000::/3", "fd00::/31", "::ffff:0.0.0.0/96"} {
		err := SetAllowlist([]string{"10.20.0.0/16", bad})
		if err == nil {
			t.Errorf("过宽网段 %s 应拒绝", bad)
			continue
		}
		if !strings.Contains(err.Error(), bad) {
			t.Errorf("错误应点名条目 %s: %v", bad, err)
		}
	}
	if err := ValidateURL("http://10.20.0.1/hook"); err == nil {
		t.Fatal("被拒绝的 allowlist 不得部分生效")
	}
	if err := SetAllowlist([]string{"10.0.0.0/8", "fd00::/32"}); err != nil {
		t.Fatalf("IPv4 /8 与 IPv6 /32 应接受: %v", err)
	}
	for _, ok := range []string{"http://10.9.8.7/hook", "http://[fd00::1]/hook"} {
		if err := ValidateURL(ok); err != nil {
			t.Errorf("allowlist 命中 %s 应放行: %v", ok, err)
		}
	}
}

func TestValidateURLRejectsIPLiterals(t *testing.T) {
	isolate(t, nil)
	for _, raw := range []string{
		"http://127.0.0.1/hook",
		"http://10.0.0.1/hook",
		"http://172.16.0.1/hook",
		"http://192.168.1.1/hook",
		"http://169.254.169.254/latest/meta-data",
		"http://100.64.0.1/hook",
		"http://0.0.0.0/hook",
		"http://[::1]:8080/hook",
		"http://[fe80::1]/hook",
		"http://[fc00::1]/hook",
		"http://[::ffff:127.0.0.1]/hook",
		"http://[::ffff:169.254.169.254]/latest/meta-data",
	} {
		err := ValidateURL(raw)
		if err == nil {
			t.Errorf("%s 应被拒绝", raw)
			continue
		}
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s 错误应包装 ErrNotAllowed: %v", raw, err)
		}
		if !strings.Contains(err.Error(), "OUTBOUND_WEBHOOK_ALLOWLIST") {
			t.Errorf("%s 拦截提示应指引 allowlist 配置: %v", raw, err)
		}
	}
}

func TestValidateURLAllowsPublicIPLiterals(t *testing.T) {
	isolate(t, nil)
	for _, raw := range []string{"https://93.184.216.34/hook", "http://[2606:4700::1111]:8080/hook"} {
		if err := ValidateURL(raw); err != nil {
			t.Errorf("公网 IP 字面量 %s 应放行: %v", raw, err)
		}
	}
}

func TestValidateURLRejectsMalformed(t *testing.T) {
	isolate(t, nil)
	for _, raw := range []string{"", "not-a-url", "ftp://example.com/hook", "file:///etc/passwd", "gopher://93.184.216.34/", "http:///hook", "http://%zz/"} {
		if err := ValidateURL(raw); err == nil {
			t.Errorf("%q 应被拒绝", raw)
		}
	}
}

func TestValidateURLDomains(t *testing.T) {
	isolate(t, newFakeResolver(map[string][][]string{
		"public.example.com":   {{"93.184.216.34"}},
		"internal.example.com": {{"10.0.0.5"}},
		"meta.example.com":     {{"169.254.169.254"}},
		"mixed.example.com":    {{"93.184.216.34", "192.168.1.1"}},
		"v6.example.com":       {{"2606:4700::1111", "fd00::1"}},
		"empty.example.com":    {{}},
		"localhost":            {{"93.184.216.34"}},
		"a.localhost":          {{"93.184.216.34"}},
	}))
	if err := ValidateURL("https://public.example.com/hook"); err != nil {
		t.Fatalf("解析到公网的域名应放行: %v", err)
	}
	for _, raw := range []string{
		"https://internal.example.com/hook",
		"https://meta.example.com/latest",
		"https://mixed.example.com/hook",
		"https://v6.example.com/hook",
		"https://empty.example.com/hook",
		"https://nxdomain.example.com/hook",
		"http://localhost:8080/hook",
		"http://LOCALHOST/hook",
		"http://localhost./hook",
		"http://a.localhost/hook",
	} {
		err := ValidateURL(raw)
		if err == nil {
			t.Errorf("%s 应被拒绝", raw)
			continue
		}
		if strings.Contains(err.Error(), "10.0.0.5") || strings.Contains(err.Error(), "192.168.1.1") {
			t.Errorf("错误文案不得回显域名解析出的内网 IP: %v", err)
		}
	}
}

func TestSetAllowlist(t *testing.T) {
	isolate(t, newFakeResolver(map[string][][]string{
		"hook.corp.example.com":  {{"10.0.0.5"}},
		"other.corp.example.com": {{"10.0.0.6"}},
		"cidr.corp.example.com":  {{"10.20.0.7"}},
	}))
	for _, bad := range [][]string{
		{"10.0.0.0/33"},
		{"*.corp.example.com"},
		{"http://hook.corp.example.com"},
		{"hook.corp.example.com:8080"},
		{"bad host"},
		{"10.0.0.0/8", "not/valid"},
	} {
		if err := SetAllowlist(bad); err == nil {
			t.Errorf("非法条目 %v 应报错", bad)
		}
	}
	// 非法条目不得破坏既有 allowlist（启动失败语义，而非半生效）
	if err := ValidateURL("http://10.1.2.3/hook"); err == nil {
		t.Fatal("非法 SetAllowlist 不应放行任何地址")
	}

	if err := SetAllowlist([]string{" 10.20.0.0/16 ", "Hook.Corp.Example.com.", "192.168.1.10", "fd00::/32", ""}); err != nil {
		t.Fatalf("合法 allowlist 应接受: %v", err)
	}
	for _, ok := range []string{
		"http://10.20.3.4/hook",                // CIDR 命中
		"http://192.168.1.10:8080/hook",        // 单 IP 条目
		"http://[fd00::1]/hook",                // IPv6 CIDR
		"https://hook.corp.example.com/notify", // 精确主机名命中（解析到内网亦放行）
		"https://cidr.corp.example.com/notify", // 域名解析结果落在 allowlist CIDR
	} {
		if err := ValidateURL(ok); err != nil {
			t.Errorf("allowlist 命中 %s 应放行: %v", ok, err)
		}
	}
	for _, deny := range []string{
		"http://10.21.0.1/hook",
		"http://192.168.1.11/hook",
		"http://169.254.169.254/latest/meta-data",
		"https://other.corp.example.com/notify",
		"https://sub.hook.corp.example.com/notify",
	} {
		if err := ValidateURL(deny); err == nil {
			t.Errorf("allowlist 未命中 %s 应仍拒绝", deny)
		}
	}
}

// TestClientPostsToAllowlistedTarget 正常目标可用：allowlist 放行的 httptest 目标能成功 POST
func TestClientPostsToAllowlistedTarget(t *testing.T) {
	isolate(t, nil)
	t.Cleanup(SetAllowlistForTest([]string{"127.0.0.1/32"}))
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if err := ValidateURL(srv.URL); err != nil {
		t.Fatalf("allowlist 目标入口校验应通过: %v", err)
	}
	resp, err := NewClient(5*time.Second).Post(srv.URL+"/hook", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("allowlist 目标 POST 应成功: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("目标应收到一次 POST，status=%d hits=%d", resp.StatusCode, hits.Load())
	}
}

// TestClientDialsVettedIP 域名目标：拨号时刻复查后直拨已校验的 IP（不交给系统二次解析）
func TestClientDialsVettedIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	d := isolate(t, newFakeResolver(map[string][][]string{"hook.example.com": {{"93.184.216.34"}}}))
	d.redirect = strings.TrimPrefix(srv.URL, "http://")

	target := "http://hook.example.com:" + port + "/hook"
	if err := ValidateURL(target); err != nil {
		t.Fatalf("公网域名入口校验应通过: %v", err)
	}
	resp, err := NewClient(5*time.Second).Post(target, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("公网域名目标 POST 应成功: %v", err)
	}
	_ = resp.Body.Close()
	got := d.dialed()
	if len(got) != 1 || got[0] != net.JoinHostPort("93.184.216.34", port) {
		t.Fatalf("应直拨已校验 IP，实际拨号 %v", got)
	}
}

// TestClientRejectsRedirectToInternal 每跳重定向复查：302 到内网字面量 / 云元数据 /
// 解析到内网的域名 / localhost 均拒绝，且从未拨号到跳转目标
func TestClientRejectsRedirectToInternal(t *testing.T) {
	d := isolate(t, newFakeResolver(map[string][][]string{"metadata.example.com": {{"169.254.169.254"}}}))
	t.Cleanup(SetAllowlistForTest([]string{"127.0.0.1/32"}))
	for _, location := range []string{
		"http://10.0.0.1/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]:8080/hook",
		"http://metadata.example.com/latest/meta-data/",
		"http://localhost:8080/hook",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, location, http.StatusFound)
		}))
		resp, err := NewClient(5*time.Second).Post(srv.URL, "application/json", strings.NewReader(`{}`))
		srv.Close()
		if err == nil {
			_ = resp.Body.Close()
			t.Fatalf("302 → %s 应失败", location)
		}
		if !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("302 → %s 应为 ErrNotAllowed 拦截，实际 %v", location, err)
		}
	}
	for _, addr := range d.dialed() {
		if !strings.HasPrefix(addr, "127.0.0.1:") {
			t.Fatalf("不得拨号到重定向目标，实际拨号 %s", addr)
		}
	}
}

// TestClientRedirectHopLimit 重定向链超过 3 跳即中止
func TestClientRedirectHopLimit(t *testing.T) {
	isolate(t, nil)
	t.Cleanup(SetAllowlistForTest([]string{"127.0.0.1/32"}))
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, srv.URL+"/next", http.StatusFound)
	}))
	defer srv.Close()
	resp, err := NewClient(5 * time.Second).Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("无限重定向应失败")
	}
	if n := hits.Load(); n > 3 {
		t.Fatalf("跳数上限 3，实际请求 %d 次", n)
	}
}

// TestClientBlocksDNSRebinding 入口校验时解析到公网、拨号时解析漂移到内网：
// ValidateURL 通过但拨号层拒绝，且未发起任何拨号
func TestClientBlocksDNSRebinding(t *testing.T) {
	d := isolate(t, newFakeResolver(map[string][][]string{
		"rebind.example.com": {{"93.184.216.34"}, {"10.0.0.1"}},
	}))
	if err := ValidateURL("http://rebind.example.com/hook"); err != nil {
		t.Fatalf("首次解析为公网，入口校验应通过: %v", err)
	}
	resp, err := NewClient(5*time.Second).Post("http://rebind.example.com/hook", "application/json", strings.NewReader(`{}`))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("拨号时解析到内网应拒绝")
	}
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("应为 ErrNotAllowed 拦截，实际 %v", err)
	}
	if got := d.dialed(); len(got) != 0 {
		t.Fatalf("拦截时不得发起拨号，实际 %v", got)
	}
}

// TestClientDialRejectsMixedRecords 拨号时多记录任一内网即整体拒绝（不静默跳到下一候选）
func TestClientDialRejectsMixedRecords(t *testing.T) {
	d := isolate(t, newFakeResolver(map[string][][]string{
		"mixed.example.com": {{"93.184.216.34", "10.0.0.8"}},
	}))
	resp, err := NewClient(5 * time.Second).Get("http://mixed.example.com/hook")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("多记录含内网 IP 应拒绝")
	}
	if got := d.dialed(); len(got) != 0 {
		t.Fatalf("拦截时不得发起拨号，实际 %v", got)
	}
}

// TestClientDialRejectsIPLiteral 拨号层自足：未经 ValidateURL 直接请求内网字面量同样拒绝
func TestClientDialRejectsIPLiteral(t *testing.T) {
	d := isolate(t, nil)
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Store(true)
	}))
	defer srv.Close()
	resp, err := NewClient(5 * time.Second).Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("未放行的环回字面量应在拨号层拒绝")
	}
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("应为 ErrNotAllowed 拦截，实际 %v", err)
	}
	if hit.Load() || len(d.dialed()) != 0 {
		t.Fatal("拦截时不得连到目标")
	}
}

// TestClientAllowlistedHostnameDial 精确主机名 allowlist 在拨号层同样生效
func TestClientAllowlistedHostnameDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	d := isolate(t, newFakeResolver(map[string][][]string{"hook.corp.example.com": {{"10.0.0.5"}}}))
	d.redirect = strings.TrimPrefix(srv.URL, "http://")
	t.Cleanup(SetAllowlistForTest([]string{"hook.corp.example.com"}))

	resp, err := NewClient(5 * time.Second).Get("http://hook.corp.example.com:" + port + "/hook")
	if err != nil {
		t.Fatalf("allowlist 主机名应可拨号: %v", err)
	}
	_ = resp.Body.Close()
	if got := d.dialed(); len(got) != 1 || got[0] != net.JoinHostPort("10.0.0.5", port) {
		t.Fatalf("allowlist 主机名应直拨解析出的 IP，实际 %v", got)
	}
}

// TestGuardedDialProxyBypassIsAddrExact 代理豁免按 host:port 精确匹配回归：
// 代理落在环回/内网主机上时，同主机其他端口的直拨不得跟着绕过守卫
// （否则等于对该主机整机的 SSRF 放行）；精确等于代理地址的拨号才豁免
func TestGuardedDialProxyBypassIsAddrExact(t *testing.T) {
	d := isolate(t, nil)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:59999")

	if _, err := guardedDialContext(context.Background(), "tcp", "127.0.0.1:5432"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("代理主机其他端口的直拨应被守卫拦截，实际 %v", err)
	}
	if got := d.dialed(); len(got) != 0 {
		t.Fatalf("拦截时不得发起拨号，实际 %v", got)
	}

	_, _ = guardedDialContext(context.Background(), "tcp", "127.0.0.1:59999")
	if got := d.dialed(); len(got) != 1 || got[0] != "127.0.0.1:59999" {
		t.Fatalf("精确等于代理地址的拨号应豁免，实际 %v", got)
	}
}

// 受信基础设施客户端策略：允许私网/回环（内网服务是正常形态），
// 拒绝链路本地/云元数据/未指定地址（入口校验与拨号层一致）
func TestInfraClientPolicy(t *testing.T) {
	for _, raw := range []string{"https://169.254.169.254/latest/meta-data", "http://0.0.0.0:80", "http://[fe80::1]:8080"} {
		if err := ValidateInfraURL(raw); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("ValidateInfraURL(%q) = %v, 应拒绝", raw, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:8080", "https://10.0.0.5", "http://jenkins.internal:8080"} {
		if err := ValidateInfraURL(raw); err != nil {
			t.Fatalf("ValidateInfraURL(%q) = %v, 不应拒绝", raw, err)
		}
	}
	if _, err := infraGuardedDialContext(context.Background(), "tcp", "169.254.169.254:80"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("拨号层应拒绝云元数据地址, got %v", err)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
	}
	t.Cleanup(SetResolverForTest(newFakeResolver(map[string][][]string{
		"harbor.internal":       {{"10.0.0.8"}},
		"meta.attacker.example": {{"169.254.169.254"}},
	})))
	var dialed []string
	t.Cleanup(SetDialerForTest(func(_ context.Context, _ string, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errors.New("stop")
	}))
	if _, err := infraGuardedDialContext(context.Background(), "tcp", "harbor.internal:443"); err == nil || len(dialed) != 1 || dialed[0] != "10.0.0.8:443" {
		t.Fatalf("内网域名应解析后直拨已校验 IP, dialed=%v err=%v", dialed, err)
	}
	if _, err := infraGuardedDialContext(context.Background(), "tcp", "meta.attacker.example:443"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("解析到元数据地址的域名应拒绝, got %v", err)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: infraGuardedDialContext}}
	if _, err := client.Get("http://169.254.169.254/latest/meta-data"); err == nil || !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("受信客户端拨号层应拒绝元数据目标, got %v", err)
	}
}
