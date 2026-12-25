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
}
