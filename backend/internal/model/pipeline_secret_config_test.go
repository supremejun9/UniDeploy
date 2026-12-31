package model

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/pkg/crypto"
)

// 加密组件为进程级单例，测试切换密钥后必须恢复默认密钥（与集成测试约定一致）
const testEncryptKey = "01234567890123456789012345678901"

func initTestEncryptKey(t *testing.T) {
	t.Helper()
	if err := crypto.Init(testEncryptKey); err != nil {
		t.Fatalf("初始化测试密钥失败: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Init(testEncryptKey) })
}

func TestEncryptConfigSecrets(t *testing.T) {
	initTestEncryptKey(t)
	cfg := JSONMap{
		"password":    "s3cret",
		"private_key": "-----BEGIN OPENSSH PRIVATE KEY-----",
		"webhook_url": "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=hook-secret",
		"host":        "10.0.0.1",
		"port":        22,
	}
	if err := EncryptConfigSecrets(cfg); err != nil {
		t.Fatalf("加密 config 失败: %v", err)
	}
	for _, key := range []string{"password", "private_key", "webhook_url"} {
		s, _ := cfg[key].(string)
		if !strings.HasPrefix(s, "enc:v1:") {
			t.Fatalf("%s 应带密文前缀，实际 %q", key, s)
		}
		plain, err := crypto.Decrypt(s)
		if err != nil {
			t.Fatalf("%s 密文应可解密: %v", key, err)
		}
		if key == "password" && plain != "s3cret" {
			t.Fatalf("password 密文解密不匹配: %q", plain)
		}
		if key == "private_key" && plain != "-----BEGIN OPENSSH PRIVATE KEY-----" {
			t.Fatalf("private_key 密文解密不匹配: %q", plain)
		}
		if key == "webhook_url" && plain != "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=hook-secret" {
			t.Fatalf("webhook_url 密文解密不匹配: %q", plain)
		}
	}
	if cfg["host"] != "10.0.0.1" || cfg["port"] != 22 {
		t.Fatalf("非敏感键应原样保留: host=%v port=%v", cfg["host"], cfg["port"])
	}
}

// 已密文的值再次加密必须原样保留（幂等，防掩码回退/重复保存双重加密）
func TestEncryptConfigSecretsIdempotent(t *testing.T) {
	initTestEncryptKey(t)
	cipher, err := crypto.Encrypt("s3cret")
	if err != nil {
		t.Fatalf("预加密失败: %v", err)
	}
	cfg := JSONMap{"password": cipher, "private_key": "", "webhook_url": cipher}
	if err := EncryptConfigSecrets(cfg); err != nil {
		t.Fatalf("加密已密文 config 失败: %v", err)
	}
	if cfg["password"] != cipher {
		t.Fatalf("已密文值应原样保留，实际 %q", cfg["password"])
	}
	if cfg["private_key"] != "" {
		t.Fatalf("空值应原样保留，实际 %q", cfg["private_key"])
	}
	if cfg["webhook_url"] != cipher {
		t.Fatalf("webhook_url 已密文值应原样保留，实际 %q", cfg["webhook_url"])
	}
}

// 未配置 SECRET_ENCRYPT_KEY 时非空敏感值必须报错拒绝落库（照搬环境密钥先例），空值放行
func TestEncryptConfigSecretsWithoutKey(t *testing.T) {
	if err := crypto.Init(""); err != nil {
		t.Fatalf("清空密钥失败: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Init(testEncryptKey) })
	cfg := JSONMap{"password": "s3cret"}
	if err := EncryptConfigSecrets(cfg); err == nil {
		t.Fatal("未配置密钥加密非空敏感值应报错")
	}
	if err := EncryptConfigSecrets(JSONMap{"password": ""}); err != nil {
		t.Fatalf("空敏感值不应报错: %v", err)
	}
}

func TestDecryptConfigSecrets(t *testing.T) {
	initTestEncryptKey(t)
	pwdCipher, err := crypto.Encrypt("s3cret")
	if err != nil {
		t.Fatalf("预加密失败: %v", err)
	}
	keyCipher, err := crypto.Encrypt("-----BEGIN KEY-----")
	if err != nil {
		t.Fatalf("预加密失败: %v", err)
	}
	hookCipher, err := crypto.Encrypt("https://example.com/hook?key=hook-secret")
	if err != nil {
		t.Fatalf("预加密失败: %v", err)
	}
	cfg := JSONMap{"password": pwdCipher, "private_key": keyCipher, "webhook_url": hookCipher, "host": "10.0.0.1"}
	if err := DecryptConfigSecrets(cfg); err != nil {
		t.Fatalf("解密 config 失败: %v", err)
	}
	if cfg["password"] != "s3cret" || cfg["private_key"] != "-----BEGIN KEY-----" {
		t.Fatalf("解密结果不匹配: password=%v private_key=%v", cfg["password"], cfg["private_key"])
	}
	if cfg["webhook_url"] != "https://example.com/hook?key=hook-secret" {
		t.Fatalf("webhook_url 解密不匹配: %v", cfg["webhook_url"])
	}
	if cfg["host"] != "10.0.0.1" {
		t.Fatalf("非敏感键应原样保留: %v", cfg["host"])
	}
}

// 历史明文（无前缀）解密时必须原样返回（双读兼容）
func TestDecryptConfigSecretsPlainPassthrough(t *testing.T) {
	initTestEncryptKey(t)
	cfg := JSONMap{"password": "legacy-plain", "private_key": ""}
	if err := DecryptConfigSecrets(cfg); err != nil {
		t.Fatalf("解密历史明文失败: %v", err)
	}
	if cfg["password"] != "legacy-plain" || cfg["private_key"] != "" {
		t.Fatalf("历史明文应原样返回: password=%v private_key=%v", cfg["password"], cfg["private_key"])
	}
}

func TestPipelineNodeHooks(t *testing.T) {
	initTestEncryptKey(t)
	node := &PipelineNode{Config: JSONMap{"password": "s3cret", "script": "echo hi"}}
	if err := node.BeforeCreate(nil); err != nil {
		t.Fatalf("BeforeCreate 失败: %v", err)
	}
	pwd, _ := node.Config["password"].(string)
	if !strings.HasPrefix(pwd, "enc:v1:") || node.Config["script"] != "echo hi" {
		t.Fatalf("BeforeCreate 应加密敏感键: %v", node.Config)
	}
	if err := node.AfterFind(nil); err != nil {
		t.Fatalf("AfterFind 失败: %v", err)
	}
	if node.Config["password"] != "s3cret" {
		t.Fatalf("AfterFind 应解密敏感键: %v", node.Config["password"])
	}
}

func TestPipelineRunNodeHooks(t *testing.T) {
	initTestEncryptKey(t)
	runNode := &PipelineRunNode{ConfigSnapshot: JSONMap{"private_key": "pem-body", "host": "10.0.0.1"}}
	if err := runNode.BeforeCreate(nil); err != nil {
		t.Fatalf("BeforeCreate 失败: %v", err)
	}
	key, _ := runNode.ConfigSnapshot["private_key"].(string)
	if !strings.HasPrefix(key, "enc:v1:") || runNode.ConfigSnapshot["host"] != "10.0.0.1" {
		t.Fatalf("BeforeCreate 应加密快照敏感键: %v", runNode.ConfigSnapshot)
	}
	if err := runNode.AfterFind(nil); err != nil {
		t.Fatalf("AfterFind 失败: %v", err)
	}
	if runNode.ConfigSnapshot["private_key"] != "pem-body" {
		t.Fatalf("AfterFind 应解密快照敏感键: %v", runNode.ConfigSnapshot["private_key"])
	}
}

func TestIsSensitivePipelineConfigKeyCoversBareToken(t *testing.T) {
	initTestEncryptKey(t)
	for _, key := range []string{"token", "api_token", "sonar_token", "password", "private_key", "webhook_url", "obs_sk"} {
		if !IsSensitivePipelineConfigKey(key) {
			t.Fatalf("expected %q to be treated as sensitive pipeline config key", key)
		}
	}
	for _, key := range []string{"server_url", "project_key", "policy", "token_set"} {
		if IsSensitivePipelineConfigKey(key) {
			t.Fatalf("expected %q NOT to be treated as sensitive pipeline config key", key)
		}
	}
	cfg := JSONMap{"token": "sqp_secret_value", "api_token": "mp_secret_value", "server_url": "https://sonar.example.com"}
	if err := EncryptConfigSecrets(cfg); err != nil {
		t.Fatalf("EncryptConfigSecrets failed: %v", err)
	}
	for _, k := range []string{"token", "api_token"} {
		s, _ := cfg[k].(string)
		if !strings.HasPrefix(s, "enc:v1:") {
			t.Fatalf("expected %s to be encrypted, got %q", k, s)
		}
	}
	if err := DecryptConfigSecrets(cfg); err != nil {
		t.Fatalf("DecryptConfigSecrets failed: %v", err)
	}
	if cfg["token"] != "sqp_secret_value" || cfg["api_token"] != "mp_secret_value" {
		t.Fatalf("unexpected decrypted values: %v", cfg)
	}
}
