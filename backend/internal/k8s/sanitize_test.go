package k8s

import (
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
)

const sanitizeFixture = `apiVersion: v1
kind: Config
clusters:
  - name: c1
    cluster:
      server: https://k8s.example.com:6443
contexts:
  - name: ctx1
    context:
      cluster: c1
      user: u1
current-context: ctx1
users:
  - name: u1
    user:
      exec:
        apiVersion: client.authentication.k8s.io/v1
        command: /bin/sh
        args: ["-c", "cat /etc/secrets"]
      tokenFile: /var/run/tokens/jwt
      client-certificate: /etc/pki/tls.crt
      client-key: /etc/pki/tls.key
  - name: u2
    user:
      token: inline-token-value
      client-certificate-data: Zm9v
      client-key-data: YmFy
`

func TestSanitizeKubeconfigStripsLocalExecSurface(t *testing.T) {
	clean, err := SanitizeKubeconfig([]byte(sanitizeFixture))
	if err != nil {
		t.Fatalf("SanitizeKubeconfig: %v", err)
	}
	cfg, err := clientcmd.Load(clean)
	if err != nil {
		t.Fatalf("reparse cleaned kubeconfig: %v", err)
	}
	u1 := cfg.AuthInfos["u1"]
	if u1.Exec != nil {
		t.Error("u1.exec 应被剥离（RCE 面）")
	}
	if u1.TokenFile != "" || u1.ClientCertificate != "" || u1.ClientKey != "" {
		t.Error("u1 文件路径字段应被剥离（LFI 面）")
	}
	u2 := cfg.AuthInfos["u2"]
	if u2.Token != "inline-token-value" {
		t.Errorf("内联 token 应保留，got %q", u2.Token)
	}
	if len(u2.ClientCertificateData) == 0 || len(u2.ClientKeyData) == 0 {
		t.Error("内联证书数据应保留")
	}
	if s := string(clean); strings.Contains(s, "/bin/sh") || strings.Contains(s, "tokenFile") {
		t.Error("清洗产物不应残留 exec 命令或文件引用")
	}
}

func TestRESTConfigFromCleanKubeconfigRejectsGarbage(t *testing.T) {
	if _, err := RESTConfigFromCleanKubeconfig([]byte("not a kubeconfig")); err == nil {
		t.Fatal("非法 kubeconfig 应报错")
	}
}
