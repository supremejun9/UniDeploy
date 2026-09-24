package service

import (
	"strings"
	"testing"
)

func TestValidateApplicationValues(t *testing.T) {
	valid := "# keep comments\napp:\n  name: office-bpm\n  namespace: kr-local\nreplicas: 1\n"
	for _, tc := range []struct {
		name, body string
		bad        bool
	}{
		{"valid", valid, false},
		{"duplicate", valid + "replicas: 2\n", true},
		{"multiple documents", valid + "---\nfoo: bar\n", true},
		{"list", "- a\n- b", true},
		{"renamed", strings.Replace(valid, "office-bpm", "other", 1), true},
		{"namespace", strings.Replace(valid, "kr-local", "prod", 1), true},
		{"empty", "", true},
		{"oversized", strings.Repeat("x", 1<<20+1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateValues(tc.body, "office-bpm", "kr-local")
			if (err != nil) != tc.bad {
				t.Fatalf("error: %v", err)
			}
		})
	}
}
