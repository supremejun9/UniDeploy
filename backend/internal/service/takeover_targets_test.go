package service

import (
	"github.com/unideploy/unideploy/internal/takeover"
	"testing"
)

func TestResolveTakeoverTargets(t *testing.T) {
	all := []takeover.DiscoveredDeployment{
		{Info: takeover.ScannedDeployment{Name: "office", Namespace: "a"}},
		{Info: takeover.ScannedDeployment{Name: "office", Namespace: "b"}},
		{Info: takeover.ScannedDeployment{Name: "unique", Namespace: "b"}},
	}
	for _, tt := range []struct {
		name    string
		keys    []string
		wantErr bool
	}{
		{"canonical", []string{"b/office", "a/office"}, false},
		{"legacy unique", []string{"unique"}, false},
		{"ambiguous", []string{"office"}, true},
		{"missing", []string{"missing"}, true},
		{"duplicate aliases", []string{"unique", "b/unique"}, true},
		{"empty", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveTakeoverTargets(all, tt.keys)
			if (err != nil) != tt.wantErr {
				t.Fatalf("result %v error %v", got, err)
			}
			if err == nil && len(got) != len(tt.keys) {
				t.Fatal("lost targets")
			}
			if tt.name == "canonical" && got[0].Info.Namespace != "b" {
				t.Fatal("wrong namespace")
			}
		})
	}
}
