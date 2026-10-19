package crypto

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestInitRejectsInvalidKey(t *testing.T) {
	if err := Init("short-key"); err == nil {
		t.Fatal("expected error for short key")
	}
	if err := Init(""); err != nil {
		t.Fatalf("empty key should be allowed: %v", err)
	}
}

func TestParseKey(t *testing.T) {
	t.Run("32 字节原文", func(t *testing.T) {
		key, err := ParseKey("01234567890123456789012345678901")
		if err != nil || len(key) != 32 {
			t.Fatalf("32 字节原文应通过: %v", err)
		}
	})
	t.Run("base64 编码的 32 字节", func(t *testing.T) {
		encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32))
		key, err := ParseKey(encoded)
		if err != nil || len(key) != 32 {
			t.Fatalf("base64(32B) 应通过: %v", err)
		}
	})
	t.Run("空串非法", func(t *testing.T) {
		if _, err := ParseKey(""); err != ErrInvalidKey {
			t.Fatalf("空串应返回 ErrInvalidKey: %v", err)
		}
	})
	t.Run("解码后不足 32 字节", func(t *testing.T) {
		if _, err := ParseKey(base64.StdEncoding.EncodeToString([]byte("too-short"))); err != ErrInvalidKey {
			t.Fatalf("base64(短) 应返回 ErrInvalidKey: %v", err)
		}
	})
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte("a"), 32)
	if err := Init(string(key)); err != nil {
		t.Fatalf("init: %v", err)
	}
	plaintext := "kubeconfig-content-with-秘密"
	encrypted, err := Encrypt(plaintext)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !IsEncrypted(encrypted) {
		t.Fatal("ciphertext should carry prefix")
	}
	if encrypted == plaintext {
		t.Fatal("ciphertext equals plaintext")
	}
	decrypted, err := Decrypt(encrypted)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if decrypted != plaintext {
		t.Fatalf("round trip mismatch: %q", decrypted)
	}
}

func TestEncryptIfPlainIdempotent(t *testing.T) {
	key := bytes.Repeat([]byte("b"), 32)
	_ = Init(string(key))
	once, err := EncryptIfPlain("token-123")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	twice, err := EncryptIfPlain(once)
	if err != nil {
		t.Fatalf("re-encrypt: %v", err)
	}
	if once != twice {
		t.Fatal("already-encrypted value should not be double-encrypted")
	}
	plain, err := DecryptIfEncrypted("legacy-plaintext")
	if err != nil {
		t.Fatalf("legacy: %v", err)
	}
	if plain != "legacy-plaintext" {
		t.Fatal("legacy plaintext should pass through")
	}
}

func TestDisabledWhenUninitialized(t *testing.T) {
	_ = Init("")
	if Enabled() {
		t.Fatal("should be disabled without key")
	}
	if _, err := Encrypt("x"); err != ErrNotInitialized {
		t.Fatalf("expected ErrNotInitialized, got %v", err)
	}
}
