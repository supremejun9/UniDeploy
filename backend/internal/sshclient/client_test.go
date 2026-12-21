package sshclient

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestValidateHost(t *testing.T) {
	valid := []string{"10.0.0.1", "192.168.1.50", "8.8.8.8", "prod-node-1.internal", "app.example.com"}
	for _, h := range valid {
		if err := ValidateHost(h); err != nil {
			t.Errorf("ValidateHost(%q) unexpected error: %v", h, err)
		}
	}

	invalid := []string{
		"",
		"localhost",
		"sub.localhost",
		"127.0.0.1",
		"169.254.169.254", // AWS/云元数据 SSRF
		"0.0.0.0",
		"224.0.0.1",
		"10.0.0.1; rm -rf /",
		"bad host",
	}
	for _, h := range invalid {
		if err := ValidateHost(h); err == nil {
			t.Errorf("ValidateHost(%q) expected error, got nil", h)
		}
	}
}

func TestValidateUsernameAndPort(t *testing.T) {
	if err := ValidateUsername("root"); err != nil {
		t.Fatalf("root should be valid: %v", err)
	}
	if err := ValidateUsername("deploy_user-1"); err != nil {
		t.Fatalf("deploy_user-1 should be valid: %v", err)
	}
	if err := ValidateUsername("bad user"); err == nil {
		t.Error("username with space should be rejected")
	}
	if err := ValidatePort(22); err != nil {
		t.Fatalf("port 22 should be valid: %v", err)
	}
	if err := ValidatePort(0); err == nil {
		t.Error("port 0 should be rejected")
	}
	if err := ValidatePort(70000); err == nil {
		t.Error("port 70000 should be rejected")
	}
}

func TestHostKeyCallbackFromKnownHosts(t *testing.T) {
	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub1, err := ssh.NewPublicKey(pub1)
	if err != nil {
		t.Fatal(err)
	}
	sshPub2, err := ssh.NewPublicKey(pub2)
	if err != nil {
		t.Fatal(err)
	}

	line := "10.0.0.5 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub1))) + "\n"
	cb, err := hostKeyCallbackFromKnownHosts(line)
	if err != nil {
		t.Fatalf("parse known_hosts failed: %v", err)
	}
	if err := cb("10.0.0.5:22", nil, sshPub1); err != nil {
		t.Errorf("matching key should pass: %v", err)
	}
	if err := cb("10.0.0.5:22", nil, sshPub2); err == nil {
		t.Error("mismatched key must be rejected")
	}
	if err := cb("10.0.0.6:22", nil, sshPub1); err == nil {
		t.Error("unlisted host must be rejected")
	}
}

func TestBuildClientConfigRequireKnownHosts(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}

	// RequireKnownHosts=true 且 KnownHosts 为空必须拒绝
	if _, err := buildClientConfig(Config{
		Host:              "10.0.0.5",
		Port:              22,
		Username:          "deploy",
		AuthType:          "password",
		Password:          "secret",
		RequireKnownHosts: true,
	}); err == nil {
		t.Fatal("RequireKnownHosts=true with empty known_hosts must fail")
	}

	// formatKnownHostLine 生成的条目必须能通过严格校验回调
	line := formatKnownHostLine("10.0.0.5:2222", sshPub)
	if !strings.HasPrefix(line, "[10.0.0.5]:2222 ") {
		t.Fatalf("unexpected formatted line for non-22 port: %q", line)
	}
	cc, err := buildClientConfig(Config{
		Host:              "10.0.0.5",
		Port:              2222,
		Username:          "deploy",
		AuthType:          "password",
		Password:          "secret",
		KnownHosts:        line,
		RequireKnownHosts: true,
	})
	if err != nil {
		t.Fatalf("buildClientConfig with formatted known_hosts failed: %v", err)
	}
	if err := cc.HostKeyCallback("10.0.0.5:2222", nil, sshPub); err != nil {
		t.Fatalf("HostKeyCallback rejected matching formatted line: %v", err)
	}
}
