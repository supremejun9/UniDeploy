package model

import (
	"strings"

	"github.com/unideploy/unideploy/pkg/crypto"
)

// pipelineConfigSecretKeys 节点 JSONB config 中需加密落库的精确敏感键集合
// （ssh_deploy 凭证、notify webhook_url 及 sonarqube 等扫描节点的裸 token，与 service 层掩码集合一致）。
var pipelineConfigSecretKeys = map[string]struct{}{
	"password":    {},
	"private_key": {},
	"webhook_url": {},
	"token":       {},
}

// IsSensitivePipelineConfigKey 统一判断节点 config 键是否属于敏感凭据（供落库 AES-GCM 加密与 API 回显掩码共用）
func IsSensitivePipelineConfigKey(key string) bool {
	if _, ok := pipelineConfigSecretKeys[key]; ok {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(key))
	return strings.HasSuffix(lower, "_webhook_url") ||
		strings.HasSuffix(lower, "_token") ||
		strings.HasSuffix(lower, "_password") ||
		strings.HasSuffix(lower, "_secret") ||
		strings.HasSuffix(lower, "_sk")
}

// EncryptConfigSecrets 就地加密 config map 中的敏感键：明文加 AES-GCM 密文
// （enc:v1: 前缀），已密文幂等跳过（掩码回退取回的库中原值不得二次加密），
// 空值原样保留。加密密钥未配置（debug 未设 SECRET_ENCRYPT_KEY）时非空敏感值
// 返回 ErrNotInitialized，拒绝明文落库（与 Environment 等既有加密字段行为一致）
func EncryptConfigSecrets(cfg JSONMap) error {
	for key, val := range cfg {
		if !IsSensitivePipelineConfigKey(key) {
			continue
		}
		s, ok := val.(string)
		if !ok || s == "" {
			continue
		}
		encrypted, err := crypto.EncryptIfPlain(s)
		if err != nil {
			return err
		}
		cfg[key] = encrypted
	}
	return nil
}

// DecryptConfigSecrets 就地解密 config map 中的敏感键：密文还原明文，
// 无前缀的历史明文原样返回（双读兼容——加密上线前的存量行不解自明）
func DecryptConfigSecrets(cfg JSONMap) error {
	for key, val := range cfg {
		if !IsSensitivePipelineConfigKey(key) {
			continue
		}
		s, ok := val.(string)
		if !ok || s == "" {
			continue
		}
		decrypted, err := crypto.DecryptIfEncrypted(s)
		if err != nil {
			return err
		}
		cfg[key] = decrypted
	}
	return nil
}
