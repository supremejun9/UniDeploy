package jwtx

import (
	"testing"
	"time"
)

func TestGenerateAndParse(t *testing.T) {
	m := NewManager("test-secret", "unideploy", time.Hour)
	token, err := m.Generate("user-1", "alice", "admin", 0)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	claims, err := m.Parse(token)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claims.UserID != "user-1" || claims.Username != "alice" || claims.Role != "admin" {
		t.Fatalf("claims mismatch: %+v", claims)
	}
}

func TestParseWrongSecret(t *testing.T) {
	m1 := NewManager("secret-a", "unideploy", time.Hour)
	m2 := NewManager("secret-b", "unideploy", time.Hour)
	token, _ := m1.Generate("user-1", "alice", "admin", 0)
	if _, err := m2.Parse(token); err == nil {
		t.Fatal("expected error for wrong secret")
	}
}

func TestParseExpired(t *testing.T) {
	m := NewManager("test-secret", "unideploy", -time.Minute)
	token, _ := m.Generate("user-1", "alice", "admin", 0)
	if _, err := m.Parse(token); err != ErrExpiredToken {
		t.Fatalf("expected ErrExpiredToken, got %v", err)
	}
}
