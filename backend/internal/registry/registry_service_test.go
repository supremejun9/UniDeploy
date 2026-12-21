package registry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// blockPrivateGuard 强制关闭内网放行（模拟 release 模式），返回恢复函数；
// release 模式下 guard 会做 DNS 复查，注入假 resolver 固定解析到公网 IP，
// 保证测试不依赖外部 DNS 且公网域名用例可放行
func blockPrivateGuard(t *testing.T) {
	t.Helper()
	prevAllow := allowPrivateEndpoints
	prevResolver := dnsResolver
	SetAllowPrivateEndpoints(false)
	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}})
	t.Cleanup(func() {
		// 恢复进入时旧值而非硬编码：CI 若以 APP_MODE=release 跑测试，
		// 泄漏 true 会放行后续用例的内网断言
		SetDNSResolver(prevResolver)
		SetAllowPrivateEndpoints(prevAllow)
	})
}

// TestValidateEndpointURLBlocksInternalTargets SSRF 白名单：
// release 模式下内网/回环/链路本地地址与内网域名一律拒绝
func TestValidateEndpointURLBlocksInternalTargets(t *testing.T) {
	blockPrivateGuard(t)
	blocked := []string{
		"http://127.0.0.1:8080",
		"https://127.0.0.1",
		"https://169.254.169.254/latest/meta-data",
		"https://10.1.2.3:443",
		"https://192.168.1.10",
		"https://172.16.0.9",
		"http://[::1]:8080",
		"https://0.0.0.0",
		"http://localhost",
		"https://harbor.internal",
		"https://registry.local",
		"ftp://harbor.example.com",
	}
	for _, raw := range blocked {
		if err := ValidateEndpointURL(raw); err == nil {
			t.Fatalf("内网端点 %q 应被拒绝", raw)
		} else if !errors.Is(err, ErrRegistryConnectionFailed) {
			t.Fatalf("拒绝错误应包装 ErrRegistryConnectionFailed，实际 %v", err)
		}
	}
	allowed := []string{
		"https://harbor.example.com",
		"https://registry.example.com",
		"https://harbor.corp.example.com:443",
	}
	for _, raw := range allowed {
		if err := ValidateEndpointURL(raw); err != nil {
			t.Fatalf("公网端点 %q 不应被拒绝: %v", raw, err)
		}
	}
}

// TestValidateEndpointURLAllowsPrivateInDev 开发模式显式放行内网端点
// （本地/内网 Harbor 是常见部署形态）
func TestValidateEndpointURLAllowsPrivateInDev(t *testing.T) {
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(true) })
	for _, raw := range []string{"http://127.0.0.1:8080", "https://10.0.0.5", "https://harbor.internal.example"} {
		if err := ValidateEndpointURL(raw); err != nil {
			t.Fatalf("开发模式内网端点 %q 应放行: %v", raw, err)
		}
	}
}

// fakeResolver 假 DNS 解析器：固定返回预设解析结果（模拟公网域名解析到内网 IP）
type fakeResolver struct {
	ips []net.IPAddr
	err error
}

func (f *fakeResolver) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f.ips, f.err
}

// TestValidateEndpointURLDNSRecheck 域名解析出的全部 IP 复查黑名单：
// 公网域名指向内网 IP（如 rebinding.harbor.example → 10.0.0.8）在 release 模式被拒绝
func TestValidateEndpointURLDNSRecheck(t *testing.T) {
	blockPrivateGuard(t)
	inner := net.ParseIP("10.0.0.8")
	public := net.ParseIP("93.184.216.34")

	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{{IP: public}}})
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })
	if err := ValidateEndpointURL("https://harbor.example.com"); err != nil {
		t.Fatalf("解析到公网 IP 的域名不应被拒绝: %v", err)
	}

	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{{IP: public}, {IP: inner}}})
	if err := ValidateEndpointURL("https://harbor.example.com"); err == nil {
		t.Fatal("多记录中任一 IP 命中内网段应整体拒绝")
	}

	SetDNSResolver(&fakeResolver{ips: []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}})
	if err := ValidateEndpointURL("https://metadata.example.com"); err == nil {
		t.Fatal("解析到云元数据链路本地地址应拒绝")
	}

	SetDNSResolver(&fakeResolver{err: errors.New("nxdomain")})
	if err := ValidateEndpointURL("https://harbor.example.com"); err == nil {
		t.Fatal("解析失败应按不可确认公网处理并拒绝")
	}
}

// TestValidateEndpointURLDNSRecheckSkippedInDev 开发模式不触发 DNS 复查
// （假 resolver 一旦被调用即失败，证明跳过了查询）
func TestValidateEndpointURLDNSRecheckSkippedInDev(t *testing.T) {
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(true) })
	SetDNSResolver(&fakeResolver{err: errors.New("开发模式不应发起 DNS 查询")})
	t.Cleanup(func() { SetDNSResolver(net.DefaultResolver) })
	if err := ValidateEndpointURL("https://harbor.example.com"); err != nil {
		t.Fatalf("开发模式不应做 DNS 复查: %v", err)
	}
}

// TestClientForRejectsInternalRegistryURL 应用仓库地址入口校验
func TestClientForRejectsInternalRegistryURL(t *testing.T) {
	blockPrivateGuard(t)
	m := NewManager("", "", "", "")
	if _, _, err := m.ClientFor("harbor", "http://127.0.0.1:8080/team"); err == nil {
		t.Fatal("内网 Harbor 地址应被拒绝")
	}
	if _, _, err := m.ClientFor("harbor", "https://169.254.169.254/team"); err == nil {
		t.Fatal("云元数据地址应被拒绝")
	}
}

// TestProbeCredentialRejectsInternalURL 凭证连通性测试入口校验
func TestProbeCredentialRejectsInternalURL(t *testing.T) {
	blockPrivateGuard(t)
	err := ProbeCredential(context.Background(), CredentialParams{
		Type:        CredentialTypeHarbor,
		RegistryURL: "http://127.0.0.1:8080",
		Username:    "u",
		Secret:      "p",
	})
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("内网凭证探测应被拒绝并包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// TestValidateSWRRegion 拼入端点的 region 必须是合法区域标识，
// 防止特殊字符改写请求目标主机
func TestValidateSWRRegion(t *testing.T) {
	blockPrivateGuard(t)
	if err := ValidateSWRRegion("cn-north-4"); err != nil {
		t.Fatalf("合法区域不应被拒绝: %v", err)
	}
	if err := ValidateSWRRegion(""); err != nil {
		t.Fatalf("空区域交由必填校验处理，不应在此拒绝: %v", err)
	}
	for _, region := range []string{"cn-north-4.evil.com", "cn-north@4", "../x", "a b"} {
		if err := ValidateSWRRegion(region); err == nil {
			t.Fatalf("非法区域 %q 应被拒绝", region)
		}
	}
}

// TestHarborErrorBodyMasked 下游错误响应体不进入对外错误文案
// （半盲 SSRF 收敛：失败仅暴露统一错误与状态码）
func TestHarborErrorBodyMasked(t *testing.T) {
	const sensitiveBody = `{"error":"internal-secret-planet-x","trace":"10.0.0.99"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(sensitiveBody))
	}))
	t.Cleanup(srv.Close)

	client := NewHarborClient(srv.URL, "u", "p")
	_, err := client.ListTags(context.Background(), "team/app", 10)
	if err == nil {
		t.Fatal("500 响应应返回错误")
	}
	if strings.Contains(err.Error(), "internal-secret-planet-x") || strings.Contains(err.Error(), "10.0.0.99") {
		t.Fatalf("错误文案泄露下游响应体: %v", err)
	}
	if !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("错误应包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("错误应保留状态码供排障: %v", err)
	}

	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("Ping 500 响应应返回错误")
	} else if strings.Contains(err.Error(), "internal-secret-planet-x") {
		t.Fatalf("Ping 错误文案泄露下游响应体: %v", err)
	} else if !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("Ping 错误应包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// TestSWRErrorBodyMasked SWR 错误路径同样收敛
func TestSWRErrorBodyMasked(t *testing.T) {
	const sensitiveBody = `{"secret":"swr-internal-value"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(sensitiveBody))
	}))
	t.Cleanup(srv.Close)

	client := &SWRClient{
		cfg: SWRConfig{
			Region:    "cn-north-4",
			AccessKey: "ak",
			SecretKey: "sk",
			ProjectID: "pid",
		},
		http:             srv.Client(),
		endpointOverride: srv.URL,
	}
	_, err := client.ListTags(context.Background(), "repo", 10)
	if err == nil {
		t.Fatal("SWR 错误路径应返回错误")
	}
	if strings.Contains(err.Error(), "swr-internal-value") {
		t.Fatalf("错误文案泄露下游响应体: %v", err)
	}
	if !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("错误应包装 ErrRegistryConnectionFailed，实际 %v", err)
	}
}

// 链路本地/云元数据地址不属于内网 Harbor 放行范围：即使显式开启内网放行也必须拒绝
func TestValidateEndpointURLBlocksMetadataEvenWhenPrivateAllowed(t *testing.T) {
	prev := allowPrivateEndpoints
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prev) })
	for _, raw := range []string{"https://169.254.169.254/latest/meta-data", "http://[fe80::1]:8080"} {
		if err := ValidateEndpointURL(raw); err == nil {
			t.Fatalf("链路本地/元数据端点 %q 任何模式都应被拒绝", raw)
		}
	}
	for _, raw := range []string{"http://10.0.0.5:5000", "http://127.0.0.1:8080"} {
		if err := ValidateEndpointURL(raw); err != nil {
			t.Fatalf("内网放行模式下私有端点 %q 不应被拒绝: %v", raw, err)
		}
	}
}
