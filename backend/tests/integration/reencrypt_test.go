package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/reencrypt"
	"github.com/unideploy/unideploy/pkg/crypto"
)

// reencrypt 集成测试（R02）：造旧密钥加密记录 → 跑工具 → 断言新密钥可解、旧密钥不可解。
// 全局 crypto 为单例，测试内切换密钥后必须在 Cleanup 恢复 TestMain 的默认密钥
const (
	reencryptTestMainKey = "01234567890123456789012345678901"
	reencryptOldKey      = "reencrypt-old-key-0123456789abcd"
	reencryptNewKey      = "reencrypt-new-key-0123456789abcd"
)

// reencryptKeyGuard 临时切换全局加密密钥，测试结束恢复 TestMain 默认密钥
func reencryptKeyGuard(t *testing.T, key string) {
	t.Helper()
	if err := crypto.Init(key); err != nil {
		t.Fatalf("初始化测试密钥失败: %v", err)
	}
	t.Cleanup(func() { _ = crypto.Init(reencryptTestMainKey) })
}

// reencryptResetTables 清空三张含加密字段的表并级联清空引用它们的业务表：
// 轮换是全表扫描，测试库中遗留的其他密钥加密数据会导致"单行失败即中止"
func reencryptResetTables(t *testing.T) {
	t.Helper()
	// 级联只沿"引用方"传播（应用/流水线/部署等），不会触碰 users 等基础数据
	if err := testDB.Exec("TRUNCATE environments, registry_credentials, system_settings CASCADE").Error; err != nil {
		t.Fatalf("清理加密字段表失败: %v", err)
	}
}

// seedReencryptData 用旧密钥经 GORM 钩子造三条加密记录（环境/凭证/系统设置），
// 返回行标识供断言与清理
func seedReencryptData(t *testing.T) (envID, credID, settingKey string) {
	t.Helper()
	reencryptResetTables(t)
	reencryptKeyGuard(t, reencryptOldKey)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	env := model.Environment{
		Name:          fmt.Sprintf("reenc-env-%s", suffix),
		K8sClusterURL: "https://k8s.example.com",
		K8sKubeconfig: "plain-kubeconfig-content",
		ArgoCDURL:     "https://argocd.example.com",
		ArgoCDToken:   "plain-argocd-token",
		RegistryURL:   "registry.example.com",
	}
	if err := testDB.Create(&env).Error; err != nil {
		t.Fatalf("造环境记录失败: %v", err)
	}
	cred := model.RegistryCredential{
		Name:   fmt.Sprintf("reenc-cred-%s", suffix),
		Type:   model.CredentialTypeHarbor,
		Secret: "plain-registry-secret",
	}
	if err := testDB.Create(&cred).Error; err != nil {
		t.Fatalf("造凭证记录失败: %v", err)
	}
	secretCipher, err := crypto.Encrypt("plain-dingtalk-secret")
	if err != nil {
		t.Fatalf("预加密设置字段失败: %v", err)
	}
	setting := model.SystemSetting{
		Key: fmt.Sprintf("notifications-reenc-%s", suffix),
		Value: model.JSONValue{
			"dingtalk_secret": secretCipher,
			"plain_field":     "keep-plain",
		},
	}
	if err := testDB.Create(&setting).Error; err != nil {
		t.Fatalf("造系统设置记录失败: %v", err)
	}
	t.Cleanup(func() {
		testDB.Unscoped().Delete(&model.Environment{}, "id = ?", env.ID)
		testDB.Unscoped().Delete(&model.RegistryCredential{}, "id = ?", cred.ID)
		testDB.Unscoped().Delete(&model.SystemSetting{}, "key = ?", setting.Key)
	})
	return env.ID, cred.ID, setting.Key
}

// rawEnvRow 绕过模型钩子读取原始密文行
func rawEnvRow(t *testing.T, id string) (kubeconfig, argocdToken string) {
	t.Helper()
	var row struct {
		K8sKubeconfig string `gorm:"column:k8s_kubeconfig"`
		ArgoCDToken   string `gorm:"column:argocd_token"`
	}
	if err := testDB.Table("environments").Select("k8s_kubeconfig", "argocd_token").Where("id = ?", id).Scan(&row).Error; err != nil {
		t.Fatalf("读取环境原始行失败: %v", err)
	}
	return row.K8sKubeconfig, row.ArgoCDToken
}

func rawCredSecret(t *testing.T, id string) string {
	t.Helper()
	var row struct{ Secret string }
	if err := testDB.Table("registry_credentials").Select("secret").Where("id = ?", id).Scan(&row).Error; err != nil {
		t.Fatalf("读取凭证原始行失败: %v", err)
	}
	return row.Secret
}

// rawSettingValue 绕过钩子读取系统设置原始 JSON 字符串
func rawSettingValue(t *testing.T, key string) map[string]any {
	t.Helper()
	var row struct {
		Value model.JSONValue `gorm:"column:value"`
	}
	if err := testDB.Table("system_settings").Select("value").Where("key = ?", key).Scan(&row).Error; err != nil {
		t.Fatalf("读取系统设置原始行失败: %v", err)
	}
	return map[string]any(row.Value)
}

// TestReencryptMigratesAllTables 全量迁移：dry-run 不改库；正式执行后
// 三表记录均可用新密钥解密、旧密钥不可解，JSONB 内非加密字段原样保留
func TestReencryptMigratesAllTables(t *testing.T) {
	envID, credID, settingKey := seedReencryptData(t)

	// dry-run：只校验，不写库
	count, err := reencrypt.Run(testDB, reencryptOldKey, reencryptNewKey, true)
	if err != nil {
		t.Fatalf("dry-run 不应报错: %v", err)
	}
	if count != 3 {
		t.Fatalf("dry-run 应报告 3 行记录，实际 %d", count)
	}
	reencryptKeyGuard(t, reencryptOldKey)
	if kube, _ := rawEnvRow(t, envID); !strings.HasPrefix(kube, cryptoPrefixForTest) {
		t.Fatalf("dry-run 后 kubeconfig 应保持旧密文，实际 %q", kube)
	}
	if plain, err := crypto.DecryptIfEncrypted(func() string { k, _ := rawEnvRow(t, envID); return k }()); err != nil || plain != "plain-kubeconfig-content" {
		t.Fatalf("dry-run 后旧密钥应仍可解密，plain=%q err=%v", plain, err)
	}

	// 正式执行
	count, err = reencrypt.Run(testDB, reencryptOldKey, reencryptNewKey, false)
	if err != nil {
		t.Fatalf("重加密不应报错: %v", err)
	}
	if count != 3 {
		t.Fatalf("应处理 3 行记录，实际 %d", count)
	}

	// 新密钥可解：环境两字段
	reencryptKeyGuard(t, reencryptNewKey)
	kube, token := rawEnvRow(t, envID)
	for name, cipher := range map[string]string{"kubeconfig": kube, "argocd_token": token} {
		if !strings.HasPrefix(cipher, cryptoPrefixForTest) {
			t.Fatalf("%s 应已变为密文，实际 %q", name, cipher)
		}
		plain, err := crypto.DecryptIfEncrypted(cipher)
		if err != nil {
			t.Fatalf("新密钥应可解 %s: %v", name, err)
		}
		want := "plain-kubeconfig-content"
		if name == "argocd_token" {
			want = "plain-argocd-token"
		}
		if plain != want {
			t.Fatalf("%s 明文不匹配: %q", name, plain)
		}
	}
	// 新密钥可解：凭证 secret
	secret := rawCredSecret(t, credID)
	if plain, err := crypto.DecryptIfEncrypted(secret); err != nil || plain != "plain-registry-secret" {
		t.Fatalf("新密钥应可解凭证 secret，plain=%q err=%v", plain, err)
	}
	// 新密钥可解：系统设置 JSONB 内加密字段，非加密字段原样保留
	value := rawSettingValue(t, settingKey)
	setSecret, _ := value["dingtalk_secret"].(string)
	if plain, err := crypto.DecryptIfEncrypted(setSecret); err != nil || plain != "plain-dingtalk-secret" {
		t.Fatalf("新密钥应可解 dingtalk_secret，plain=%q err=%v", plain, err)
	}
	if value["plain_field"] != "keep-plain" {
		t.Fatalf("非加密字段应原样保留，实际 %v", value["plain_field"])
	}

	// 旧密钥不可解
	reencryptKeyGuard(t, reencryptOldKey)
	if _, err := crypto.Decrypt(kube); err == nil {
		t.Fatal("旧密钥不应能解新密文（kubeconfig）")
	}
	if _, err := crypto.Decrypt(secret); err == nil {
		t.Fatal("旧密钥不应能解新密文（secret）")
	}
	if _, err := crypto.Decrypt(setSecret); err == nil {
		t.Fatal("旧密钥不应能解新密文（dingtalk_secret）")
	}
}

// TestReencryptAbortsOnUndecryptableRow 单行解密失败即中止并报告行 ID，
// 已收集的其他行不做任何写入（库保持原状）
func TestReencryptAbortsOnUndecryptableRow(t *testing.T) {
	envID, _, _ := seedReencryptData(t)

	// 注入一条旧密钥解不开的坏密文行
	broken := model.Environment{
		Name:          fmt.Sprintf("reenc-broken-%d", time.Now().UnixNano()),
		K8sClusterURL: "https://k8s.example.com",
		K8sKubeconfig: "enc:v1:!!!not-a-valid-ciphertext!!!",
		ArgoCDURL:     "https://argocd.example.com",
		ArgoCDToken:   "plain-token",
		RegistryURL:   "registry.example.com",
	}
	if err := testDB.Table("environments").Create(map[string]any{
		"id": model.NewUUID(), "name": broken.Name,
		"k8s_cluster_url": broken.K8sClusterURL, "k8s_kubeconfig": broken.K8sKubeconfig,
		"argocd_url": broken.ArgoCDURL, "argocd_token": broken.ArgoCDToken,
		"registry_url": broken.RegistryURL,
	}).Error; err != nil {
		t.Fatalf("造坏行失败: %v", err)
	}
	var brokenID string
	if err := testDB.Table("environments").Select("id").Where("name = ?", broken.Name).Scan(&brokenID).Error; err != nil || brokenID == "" {
		t.Fatalf("读取坏行 ID 失败: %v", err)
	}
	t.Cleanup(func() { testDB.Exec("DELETE FROM environments WHERE id = ?", brokenID) })

	_, err := reencrypt.Run(testDB, reencryptOldKey, reencryptNewKey, false)
	if err == nil {
		t.Fatal("存在解不开的行应中止并报错")
	}
	if !strings.Contains(err.Error(), brokenID) {
		t.Fatalf("错误信息应包含坏行 ID %s，实际 %v", brokenID, err)
	}
	if !strings.Contains(err.Error(), broken.Name) && !strings.Contains(err.Error(), "environment") {
		t.Fatalf("错误信息应可定位到 environment 行，实际 %v", err)
	}

	// 事务性：好行未被半量改写（仍可用旧密钥解密）
	reencryptKeyGuard(t, reencryptOldKey)
	if plain, err := crypto.DecryptIfEncrypted(func() string { k, _ := rawEnvRow(t, envID); return k }()); err != nil || plain != "plain-kubeconfig-content" {
		t.Fatalf("中止后好行应保持旧密文原状，plain=%q err=%v", plain, err)
	}
}

// TestReencryptRejectsMissingKeys 缺参防呆
func TestReencryptRejectsMissingKeys(t *testing.T) {
	if _, err := reencrypt.Run(testDB, "", reencryptNewKey, true); err == nil {
		t.Fatal("旧密钥为空应报错")
	}
	if _, err := reencrypt.Run(testDB, reencryptOldKey, "", true); err == nil {
		t.Fatal("新密钥为空应报错")
	}
}

const cryptoPrefixForTest = "enc:v1:"
