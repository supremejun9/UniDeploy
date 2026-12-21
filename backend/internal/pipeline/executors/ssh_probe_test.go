package executors

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

// validProbeConfig 连通性探测的最小合法配置：host/username/auth_type/凭证必备，
// 镜像/容器名/端口映射为部署语义字段，探测不要求
func validProbeConfig() model.JSONMap {
	return model.JSONMap{
		"host":      "192.168.1.10",
		"port":      "2222",
		"username":  "deployer",
		"auth_type": "password",
		"password":  "s3cret",
	}
}

func TestParseSSHProbeConfig(t *testing.T) {
	t.Run("最小合法配置通过且端口默认 22", func(t *testing.T) {
		cfg := validProbeConfig()
		delete(cfg, "port")
		got, err := ParseSSHProbeConfig(cfg)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got.port != defaultSSHPort {
			t.Fatalf("port = %d, want %d", got.port, defaultSSHPort)
		}
		if got.host != "192.168.1.10" || got.username != "deployer" || got.authType != "password" {
			t.Fatalf("basic fields mismatch: %+v", got)
		}
	})

	t.Run("缺 host/username/凭证 报错", func(t *testing.T) {
		for _, key := range []string{"host", "username", "password"} {
			cfg := validProbeConfig()
			delete(cfg, key)
			if _, err := ParseSSHProbeConfig(cfg); err == nil {
				t.Fatalf("missing %q: want error", key)
			}
		}
	})

	t.Run("host 注入字符被白名单拒绝", func(t *testing.T) {
		cfg := validProbeConfig()
		cfg["host"] = "evil.com;rm -rf /"
		if _, err := ParseSSHProbeConfig(cfg); err == nil {
			t.Fatal("want error for injection host")
		}
	})

	t.Run("端口超出范围报错", func(t *testing.T) {
		cfg := validProbeConfig()
		cfg["port"] = "70000"
		if _, err := ParseSSHProbeConfig(cfg); err == nil {
			t.Fatal("want error for out-of-range port")
		}
	})

	t.Run("private_key 模式取私钥不需要密码", func(t *testing.T) {
		cfg := validProbeConfig()
		delete(cfg, "password")
		cfg["auth_type"] = "private_key"
		cfg["private_key"] = "-----KEY-----"
		got, err := ParseSSHProbeConfig(cfg)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if got.privateKey != "-----KEY-----" {
			t.Fatalf("privateKey mismatch")
		}
	})
}

func TestProbeScript(t *testing.T) {
	t.Run("密码模式安装 sshpass 且远端只执行 echo 探针", func(t *testing.T) {
		cfg, err := ParseSSHProbeConfig(validProbeConfig())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		script := probeScript(cfg)
		if !strings.Contains(script, "sshpass") {
			t.Fatal("password mode must install sshpass")
		}
		if !strings.Contains(script, "SSH_PROBE_OK") {
			t.Fatal("script must echo probe marker")
		}
		if strings.Contains(script, "docker") {
			t.Fatal("probe must not run deploy commands")
		}
		// 探测连接超时应短于部署（15s），保证接口在可等待时间内返回
		if strings.Contains(script, "ConnectTimeout=15") {
			t.Fatal("probe should use a shorter connect timeout")
		}
	})

	t.Run("私钥模式使用 -i 且不安装 sshpass", func(t *testing.T) {
		cfg := validProbeConfig()
		delete(cfg, "password")
		cfg["auth_type"] = "private_key"
		cfg["private_key"] = "-----KEY-----"
		parsed, err := ParseSSHProbeConfig(cfg)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		script := probeScript(parsed)
		if !strings.Contains(script, "-i /root/.ssh/private_key") {
			t.Fatal("private key mode must pass -i")
		}
		if strings.Contains(script, "sshpass") {
			t.Fatal("private key mode must not install sshpass")
		}
	})

	t.Run("known_hosts 非空启用严格指纹校验", func(t *testing.T) {
		cfg := validProbeConfig()
		cfg["known_hosts"] = "192.168.1.10 ssh-ed25519 AAAA"
		parsed, err := ParseSSHProbeConfig(cfg)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !strings.Contains(probeScript(parsed), "StrictHostKeyChecking=yes") {
			t.Fatal("known_hosts must enable strict host key checking")
		}
	})
}

func TestSSHProbeResources(t *testing.T) {
	t.Run("合法配置产出 Job 与 Secret，短时限、探针脚本、凭证入 Secret", func(t *testing.T) {
		job, secret, err := SSHProbeResources("ssh-probe-abc", "unideploy-builds", "registry.example.test/tasks/alpine:test", validProbeConfig())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if job.Namespace != "unideploy-builds" || job.Name != "ssh-probe-abc" {
			t.Fatalf("job name/ns mismatch: %s/%s", job.Namespace, job.Name)
		}
		if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
			t.Fatal("backoff limit must be 0")
		}
		if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds > 300 {
			t.Fatalf("probe job deadline must be short, got %v", job.Spec.ActiveDeadlineSeconds)
		}
		if got := job.Spec.Template.Spec.Containers[0].Image; got != "registry.example.test/tasks/alpine:test" {
			t.Fatalf("probe image = %q", got)
		}
		script := job.Spec.Template.Spec.Containers[0].Command[2]
		if !strings.Contains(script, "SSH_PROBE_OK") {
			t.Fatal("container must run probe script")
		}
		if secret == nil || string(secret.Data["password"]) != "s3cret" {
			t.Fatalf("secret must carry password, got %v", secret.Data)
		}
		if job.Spec.Template.Spec.AutomountServiceAccountToken == nil || *job.Spec.Template.Spec.AutomountServiceAccountToken {
			t.Fatal("ssh_probe Pod 应关闭 automountServiceAccountToken（与 native/job.go 同规则）")
		}
	})

	t.Run("非法配置直接报错不产出资源", func(t *testing.T) {
		cfg := validProbeConfig()
		cfg["host"] = "bad host"
		_, _, err := SSHProbeResources("ssh-probe-abc", "ns", "registry.example.test/tasks/alpine:test", cfg)
		if err == nil {
			t.Fatal("want validation error")
		}
	})
}

// 探测目标安全网段校验：元数据/环回/本机名拒绝，私网目标允许
func TestSSHProbeHostSafety(t *testing.T) {
	blocked := []string{"169.254.169.254", "127.0.0.1", "0.0.0.0", "224.0.0.1", "localhost"}
	for _, host := range blocked {
		cfg := validProbeConfig()
		cfg["host"] = host
		if _, err := ParseSSHProbeConfig(cfg); err == nil {
			t.Fatalf("host %q 应被拒绝", host)
		}
	}
	cfg := validProbeConfig()
	cfg["host"] = "10.0.0.8"
	if _, err := ParseSSHProbeConfig(cfg); err != nil {
		t.Fatalf("私网目标不应被拒绝: %v", err)
	}
}
