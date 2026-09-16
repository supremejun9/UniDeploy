package registry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// blockPrivateGuard 强制关闭内网放行（模拟 release 模式），返回恢复函数
func blockPrivateGuard(t *testing.T) {
	t.Helper()
	SetAllowPrivateEndpoints(false)
	t.Cleanup(func() { SetAllowPrivateEndpoints(true) })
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
