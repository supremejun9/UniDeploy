package ldap

import "testing"

// dialURL 拼接 go-ldap DialURL 要求的带 scheme 地址：
// 裸 host:port 会被 DialURL 把主机名整段当 scheme 解析（Unknown scheme）
func TestDialURL(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"明文 389", Config{Host: "ldap.bitv.com", Port: 389}, "ldap://ldap.bitv.com:389"},
		{"TLS 636", Config{Host: "ldap.bitv.com", Port: 636, UseTLS: true}, "ldaps://ldap.bitv.com:636"},
		{"明文自定义端口", Config{Host: "10.0.0.1", Port: 10389}, "ldap://10.0.0.1:10389"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.dialURL(); got != tc.want {
				t.Fatalf("期望 %q，实际 %q", tc.want, got)
			}
		})
	}
}
