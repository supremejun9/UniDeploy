package redact

import (
	"strings"
	"testing"
)

func TestLineRedactsCredentials(t *testing.T) {
	cases := []struct{ name, in, mustNotContain string }{
		{"authorization 头", "curl -H 'Authorization: Bearer abc123' http://x", "abc123"},
		{"KV 密码", "export DB_PASSWORD=sup3rsecret", "sup3rsecret"},
		{"KV token", "TOKEN: \"abc-def\"", "abc-def"},
		{"URL Basic Auth", "git clone https://oauth2:ghp_secret@github.com/team/repo.git", "ghp_secret"},
		{"access_token 下划线变体", "access_token=xyz789", "xyz789"},
		{"webhook_url", "webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=aaa", "key=aaa"},
		{"PEM 头", "-----BEGIN RSA PRIVATE KEY-----", "BEGIN RSA"},
	}
	for _, c := range cases {
		out := Line(c.in)
		if strings.Contains(out, c.mustNotContain) {
			t.Errorf("%s: 未脱敏，输出 %s", c.name, out)
		}
	}
}

func TestLineIdempotent(t *testing.T) {
	in := "password=abc url=https://u:p@h/x"
	once := Line(in)
	if again := Line(once); again != once {
		t.Fatalf("重复脱敏应幂等：%q vs %q", once, again)
	}
}

func TestTextRemovesPEMBlock(t *testing.T) {
	pem := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n"
	out := Text("before\n" + pem + "after")
	if strings.Contains(out, "b3BlbnNzaC1rZXktdjEAAAAA") || strings.Contains(out, "OPENSSH") {
		t.Fatalf("PEM 块应整体摘除：%s", out)
	}
	if !strings.Contains(out, "before") || !strings.Contains(out, "after") {
		t.Fatalf("块外内容应保留：%s", out)
	}
}

func TestTextKeepsDigests(t *testing.T) {
	line := "digest sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 pushed"
	if strings.Contains(Text(line), "REDACTED") {
		t.Fatalf("哈希/摘要不应误脱敏：%s", Text(line))
	}
}
