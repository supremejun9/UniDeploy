package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"sync"
)

const prefix = "enc:v1:"

var (
	mu  sync.RWMutex
	aed cipher.AEAD
)

var (
	ErrNotInitialized = errors.New("SECRET_ENCRYPT_KEY 未配置，无法加密敏感字段")
	ErrInvalidKey     = errors.New("SECRET_ENCRYPT_KEY 必须为 32 字节（base64 或原文）")
)

// ParseKey 解析用户配置的加密密钥：优先按 base64 解码（须恰好 32 字节），
// 否则回退原始字节（同样要求 32 字节）；非法格式返回 ErrInvalidKey。
// Init 与 config.ValidateEncryptKey 共用此规则，保证启动校验与运行时解密行为一致
func ParseKey(encodedKey string) ([]byte, error) {
	if encodedKey == "" {
		return nil, ErrInvalidKey
	}
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != 32 {
		key = []byte(encodedKey)
	}
	if len(key) != 32 {
		return nil, ErrInvalidKey
	}
	return key, nil
}

func Init(encodedKey string) error {
	mu.Lock()
	defer mu.Unlock()
	aed = nil
	if encodedKey == "" {
		return nil
	}
	key, err := ParseKey(encodedKey)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	aed = gcm
	return nil
}

func Enabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return aed != nil
}

func Encrypt(plaintext string) (string, error) {
	mu.RLock()
	defer mu.RUnlock()
	if aed == nil {
		return "", ErrNotInitialized
	}
	nonce := make([]byte, aed.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := aed.Seal(nonce, nonce, []byte(plaintext), nil)
	return prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func Decrypt(ciphertext string) (string, error) {
	mu.RLock()
	defer mu.RUnlock()
	if aed == nil {
		return "", ErrNotInitialized
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, prefix))
	if err != nil {
		return "", err
	}
	nonceSize := aed.NonceSize()
	if len(raw) < nonceSize {
		return "", errors.New("密文格式非法")
	}
	plaintext, err := aed.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

func EncryptIfPlain(s string) (string, error) {
	if s == "" || IsEncrypted(s) {
		return s, nil
	}
	return Encrypt(s)
}

func DecryptIfEncrypted(s string) (string, error) {
	if s == "" || !IsEncrypted(s) {
		return s, nil
	}
	return Decrypt(s)
}

func IsEncrypted(s string) bool {
	return strings.HasPrefix(s, prefix)
}
