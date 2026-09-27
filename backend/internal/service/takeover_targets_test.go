package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/takeover"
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

func TestAnnotateAndRejectPlatformManaged(t *testing.T) {
	items := []takeover.ScannedDeployment{
		{Name: "office", Namespace: "ns-b"},
		{Name: "rolled", Namespace: "ns-b"},
		{Name: "fresh", Namespace: "ns-a"},
	}
	apps := []model.Application{
		{Name: "office", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: "env-1", Namespace: "ns-b"}},
		{Name: "rolled", Takeover: &model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-1"}},
	}
	envNames := map[string]string{"env-1": "prod"}
	annotatePlatformManaged(items, apps, envNames)

	if !items[0].PlatformManaged || items[0].PlatformManagedEnv != "prod" {
		t.Fatalf("office 应标注平台占用(环境 prod): %+v", items[0])
	}
	if !items[1].PlatformManaged || items[1].PlatformManagedEnv != "" {
		t.Fatalf("rolled 应标注占用且无环境名: %+v", items[1])
	}
	if items[2].PlatformManaged {
		t.Fatalf("fresh 未被占用: %+v", items[2])
	}

	if err := rejectPlatformManaged(items); err == nil {
		t.Fatal("存在占用项时应返回错误")
	}
	rolledOnly := []takeover.ScannedDeployment{{Name: "rolled", Namespace: "ns-b", PlatformManaged: true}}
	if err := rejectPlatformManaged(rolledOnly); err == nil {
		t.Fatal("存在历史接管记录时应返回错误")
	} else if !strings.Contains(err.Error(), "存在历史接管记录") {
		t.Fatalf("应提示历史接管记录,实际: %v", err)
	}
	free := []takeover.ScannedDeployment{{Name: "fresh", Namespace: "ns-a"}}
	if err := rejectPlatformManaged(free); err != nil {
		t.Fatalf("无占用项不应报错: %v", err)
	}
}
