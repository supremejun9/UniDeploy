package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestSanitizeSecurityScannersInputPreservesEmailAndValidatesRAM(t *testing.T) {
	existing := &model.SecurityScannersSettings{
		MonkeyCode: model.MonkeyCodeScannerConfig{
			BaseURL:  "https://monkeycode.example.com",
			Email:    "secops@example.com",
			Password: "old-password",
			APIToken: "mc-token-old",
		},
	}

	// 前端不回传 email 时，保存不得静默清空已有 email
	in := &model.SecurityScannersSettings{
		CodeQL: model.CodeQLScannerConfig{
			DefaultThreads:    2,
			DefaultRAMMB:      4096,
			MaxConcurrentJobs: 2,
		},
		MonkeyCode: model.MonkeyCodeScannerConfig{
			BaseURL: "https://monkeycode.example.com",
		},
	}
	if err := sanitizeSecurityScannersInput(in, existing); err != nil {
		t.Fatalf("sanitizeSecurityScannersInput failed: %v", err)
	}
	if in.MonkeyCode.Email != "secops@example.com" {
		t.Fatalf("expected existing MonkeyCode.Email to be preserved, got %q", in.MonkeyCode.Email)
	}
	if in.MonkeyCode.APIToken != "mc-token-old" || in.MonkeyCode.Password != "old-password" {
		t.Fatalf("expected existing MonkeyCode secrets to be preserved")
	}

	// 显式传 __CLEAR__ 可清空 email
	inClear := &model.SecurityScannersSettings{
		MonkeyCode: model.MonkeyCodeScannerConfig{Email: clearSecretSentinel},
	}
	if err := sanitizeSecurityScannersInput(inClear, existing); err != nil {
		t.Fatalf("sanitizeSecurityScannersInput(clear) failed: %v", err)
	}
	if inClear.MonkeyCode.Email != "" {
		t.Fatalf("expected MonkeyCode.Email to be cleared, got %q", inClear.MonkeyCode.Email)
	}

	// DefaultRAMMB 下限与前端及执行器统一为 2048 MB
	lowRAM := &model.SecurityScannersSettings{
		CodeQL: model.CodeQLScannerConfig{DefaultRAMMB: 1024},
	}
	if err := sanitizeSecurityScannersInput(lowRAM, existing); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Fatalf("expected DefaultRAMMB=1024 to be rejected with 2048 minimum, got: %v", err)
	}

	// ApplyDefaults 不得回填任何内网硬编码地址或 UUID
	fresh := &model.SecurityScannersSettings{}
	fresh.ApplyDefaults()
	for _, field := range []string{
		fresh.MurphySec.ServerURL,
		fresh.SonarQube.ServerURL,
		fresh.MonkeyCode.BaseURL,
		fresh.MonkeyCode.GitIdentityID,
		fresh.MonkeyCode.HostID,
		fresh.MonkeyCode.ImageID,
		fresh.MonkeyCode.ModelID,
		fresh.MonkeyCode.OBSEndpoint,
		fresh.MonkeyCode.OBSBucket,
	} {
		if field != "" {
			t.Fatalf("expected portable empty default, got %q", field)
		}
	}
	if strings.Contains(fresh.MurphySec.ScannerImage, "bitv-ex") ||
		strings.Contains(fresh.SonarQube.ScannerImage, "bitv-ex") ||
		strings.Contains(fresh.CodeQL.BundleImage, "bitv-ex") ||
		strings.Contains(fresh.CodeQL.AnalyzerImage, "bitv-ex") ||
		strings.Contains(fresh.CodeQL.DefaultMavenImage, "bitv-ex") {
		t.Fatalf("scanner default images must not hardcode internal registry: %+v", fresh)
	}
	if fresh.CodeQL.QueriesPath != "codeql/java-queries" {
		t.Fatalf("expected portable builtin CodeQL queries_path 'codeql/java-queries', got %q", fresh.CodeQL.QueriesPath)
	}

	// maskSecurityScannersSettings 必须隐藏 obs_access_key 与 email 并设置 obs_access_key_set
	masked := maskSecurityScannersSettings(&model.SecurityScannersSettings{
		MonkeyCode: model.MonkeyCodeScannerConfig{
			Email:        "secops@example.com",
			OBSAccessKey: "AKIA-DEMO",
			OBSSecretKey: "SK-DEMO",
		},
	})
	if masked.MonkeyCode.OBSAccessKey != "" || !masked.MonkeyCode.OBSAccessKeySet {
		t.Fatalf("expected obs_access_key to be masked with obs_access_key_set=true, got %+v", masked.MonkeyCode)
	}
	if masked.MonkeyCode.Email != "" {
		t.Fatalf("expected monkeycode email not to be echoed in plaintext, got %q", masked.MonkeyCode.Email)
	}
}
