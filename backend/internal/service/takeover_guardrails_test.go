package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/takeover"
	"github.com/unideploy/unideploy/pkg/errx"
)

func TestRejectGuardrailBlocking(t *testing.T) {
	clean := takeover.ScannedDeployment{Name: "app"}
	if err := rejectGuardrailBlocking(clean); err != nil {
		t.Fatalf("clean deployment must pass guardrails: %v", err)
	}
	warnOnly := takeover.ScannedDeployment{Name: "app", HasHPA: true, HPAManaged: true, CompanionWorkloads: []string{"StatefulSet/app"}, Sidecars: []string{"sidecar"}}
	if err := rejectGuardrailBlocking(warnOnly); err != nil {
		t.Fatalf("warn/info findings (including v2.0 HPA-managed) must not block: %v", err)
	}
	blocked := takeover.ScannedDeployment{Name: "app", HPAProbeWarning: "autoscaling forbidden", PlaintextSensitiveEnv: []string{"main/DB_PASSWORD", "init/INIT_SECRET"}}
	err := rejectGuardrailBlocking(blocked)
	if err == nil {
		t.Fatal("blocking findings must reject takeover")
	}
	if errx.Code(err) != 40001 {
		t.Fatalf("expected 400 validation error, got %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "HPA") || !strings.Contains(msg, "DB_PASSWORD") {
		t.Fatalf("rejection must name every blocking finding: %s", msg)
	}

	// 非生产环境显式放行明文敏感 env 时：仅 plaintext_env 放行，但 HPA 探测失败仍强制阻断
	plaintextOnly := takeover.ScannedDeployment{Name: "app", PlaintextSensitiveEnv: []string{"main/APOLLO_ACCESS_KEY_SECRET"}}
	if err := rejectGuardrailBlockingWithOptions(plaintextOnly, false); err == nil {
		t.Fatal("plaintext env must block by default")
	}
	if err := rejectGuardrailBlockingWithOptions(plaintextOnly, true); err != nil {
		t.Fatalf("plaintext env should pass when explicitly overridden on non-prod: %v", err)
	}
	if err := rejectGuardrailBlockingWithOptions(blocked, true); err == nil || !strings.Contains(err.Error(), "HPA") {
		t.Fatalf("HPA probe failure must still block even when plaintext env is overridden, got: %v", err)
	}
}
