package crypto

import (
	"bytes"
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
