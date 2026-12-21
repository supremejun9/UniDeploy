package model

import (
	"github.com/unideploy/unideploy/pkg/crypto"
)

// pipelineConfigSecretKeys 节点 JSONB config 中需加密落库的敏感键集合
// （ssh_deploy 凭证字段与 notify 的 webhook_url，与 service 层 sensitiveNodeConfigKeys 掩码集合一致）。
// JSONB 内部分键加密无法套整列 EncryptIfPlain，由此 helper 遍历 map 处理，
// PipelineNode.Config 与 PipelineRunNode.ConfigSnapshot 共用
var pipelineConfigSecretKeys = []string{"password", "private_key", "webhook_url"}

// EncryptConfigSecrets 就地加密 config map 中的敏感键：明文加 AES-GCM 密文
// （enc:v1: 前缀），已密文幂等跳过（掩码回退取回的库中原值不得二次加密），
// 空值原样保留。加密密钥未配置（debug 未设 SECRET_ENCRYPT_KEY）时非空敏感值
// 返回 ErrNotInitialized，拒绝明文落库（与 Environment 等既有加密字段行为一致）
func EncryptConfigSecrets(cfg JSONMap) error {
	for _, key := range pipelineConfigSecretKeys {
		s, ok := cfg[key].(string)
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
	for _, key := range pipelineConfigSecretKeys {
		s, ok := cfg[key].(string)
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
