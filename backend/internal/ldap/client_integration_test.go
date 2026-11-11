package ldap

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newTestClient 对着 fake server 构造 Client（真实 TCP 往返，无任何 mock 注入）
func newTestClient(t *testing.T, s *fakeLDAPServer) *Client {
	t.Helper()
	host, port := s.addr()
	return NewClient(Config{
		Enabled:      true,
		Host:         host,
		Port:         port,
		BaseDN:       "dc=example,dc=org",
		BindDN:       s.bindDN,
		BindPassword: s.bindPassword,
	})
}

// TestAuthenticateSuccess 集成级认证链路：服务账号 Bind → (uid=%s) 搜索 → 用户 DN Bind。
// 回归锚点：两段式 Bind 语义（bindCalls 应恰为 [服务账号 DN, 用户 DN]）与属性回填
func TestAuthenticateSuccess(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := newTestClient(t, s)

	user, err := client.Authenticate(context.Background(), "alice", "alice-pass")
	if err != nil {
		t.Fatalf("认证应成功: %v", err)
	}
	if user.Username != "alice" || user.Email != "alice@example.org" {
		t.Fatalf("属性回填不符: %+v", user)
	}
	if user.DN != "uid=alice,ou=people,dc=example,dc=org" {
		t.Fatalf("DN 不符: %+v", user)
	}
	calls := s.bindCallsSnapshot()
	if len(calls) != 2 || calls[0] != s.bindDN || calls[1] != user.DN {
		t.Fatalf("应先服务账号后用户 DN 两段式绑定: %v", calls)
	}
}

// TestAuthenticateWrongPassword 用户密码错误：搜索定位成功但用户 DN 绑定失败，
// 对外文案固定为"用户名或密码错误"（不泄露 LDAP 内部细节）
func TestAuthenticateWrongPassword(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := newTestClient(t, s)

	_, err := client.Authenticate(context.Background(), "alice", "wrong")
	if err == nil || !strings.Contains(err.Error(), "用户名或密码错误") {
		t.Fatalf("密码错误应报统一文案，实际 %v", err)
	}
}

// TestAuthenticateUnknownUser 搜索无命中：明确报"未找到用户"
func TestAuthenticateUnknownUser(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := newTestClient(t, s)

	_, err := client.Authenticate(context.Background(), "ghost", "whatever")
	if err == nil || !strings.Contains(err.Error(), "未找到用户 ghost") {
		t.Fatalf("未知用户应报未找到，实际 %v", err)
	}
}

// TestAuthenticateEmptyPassword 空密码前置拒绝（防匿名 Bind 旁路认证）
func TestAuthenticateEmptyPassword(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := newTestClient(t, s)

	if _, err := client.Authenticate(context.Background(), "alice", ""); err == nil {
		t.Fatal("空密码应前置拒绝")
	}
	if calls := s.bindCallsSnapshot(); len(calls) != 0 {
		t.Fatalf("空密码不应发起任何 Bind: %v", calls)
	}
}

// TestAuthenticateServiceAccountDenied 服务账号密码错误：第一段 Bind 即失败
func TestAuthenticateServiceAccountDenied(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := NewClient(Config{
		Enabled:      true,
		Host:         func() string { h, _ := s.addr(); return h }(),
		Port:         func() int { _, p := s.addr(); return p }(),
		BaseDN:       "dc=example,dc=org",
		BindDN:       s.bindDN,
		BindPassword: "wrong-svc-secret",
	})

	_, err := client.Authenticate(context.Background(), "alice", "alice-pass")
	if err == nil || !strings.Contains(err.Error(), "Bind DN 认证失败") {
		t.Fatalf("服务账号密码错误应报 Bind DN 失败，实际 %v", err)
	}
}

// TestTestConnection 连通性测试：Bind DN + 探测搜索；密码错误即失败
func TestTestConnection(t *testing.T) {
	s := newFakeLDAPServer(t)
	if err := newTestClient(t, s).TestConnection(context.Background()); err != nil {
		t.Fatalf("正确配置应通过: %v", err)
	}

	client := newTestClient(t, s)
	client.cfg.BindPassword = "wrong"
	if err := client.TestConnection(context.Background()); err == nil {
		t.Fatal("Bind 密码错误应失败")
	}
}

// TestListUsers 同步过滤拉取用户列表（不含密码等敏感字段）
func TestListUsers(t *testing.T) {
	s := newFakeLDAPServer(t)
	client := newTestClient(t, s)

	users, err := client.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("ListUsers 应成功: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("应返回 2 个用户，实际 %d: %+v", len(users), users)
	}
	byName := map[string]LDAPUser{}
	for _, u := range users {
		byName[u.Username] = u
	}
	if byName["alice"].Email != "alice@example.org" || byName["bob"].Email != "bob@example.org" {
		t.Fatalf("邮箱属性回填不符: %+v", byName)
	}
}

// TestConnectRetryOnRefused 服务未就绪时经 rt.Do 带退避重试后放弃（传输层错误可重试），
// 验证拨号重试路径在真实网络层生效
func TestConnectRetryOnRefused(t *testing.T) {
	// 取一个确定已关闭的端口：先监听占用、拿到端口号后释放（避免 port+1 撞上其他监听者）
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占位监听失败: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	host, portStr, _ := net.SplitHostPort(closedAddr)
	port, _ := strconv.Atoi(portStr)
	client := NewClient(Config{
		Enabled:      true,
		Host:         host,
		Port:         port,
		BaseDN:       "dc=example,dc=org",
		BindDN:       "cn=svc,dc=example,dc=org",
		BindPassword: "svc-secret",
	})
	start := time.Now()
	_, err = client.Authenticate(context.Background(), "alice", "alice-pass")
	if err == nil {
		t.Fatal("连接拒绝应报错")
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("应经过退避重试而非立即失败，实际耗时 %v", elapsed)
	}
}
