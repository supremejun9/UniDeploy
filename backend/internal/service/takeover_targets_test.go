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

func TestFindTarget(t *testing.T) {
	discovered := []takeover.DiscoveredDeployment{
		{Info: takeover.ScannedDeployment{Name: "a", Namespace: "ns1"}},
		{Info: takeover.ScannedDeployment{Name: "a", Namespace: "ns2"}},
	}
	hit := findTarget(discovered, "ns2", "a")
	if hit == nil {
		t.Fatal("同名异 ns 应命中第二个")
	}
	if hit.Info.Namespace != "ns2" {
		t.Fatalf("应命中 ns2 条目,实际 %q", hit.Info.Namespace)
	}
	if findTarget(discovered, "ns3", "a") != nil {
		t.Fatal("未命中应返回 nil")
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
		{Name: "plain"},
	}
	envNames := map[string]string{"env-1": "prod"}
	annotatePlatformManaged(items, apps, envNames)

	if !items[0].PlatformManaged || items[0].PlatformManagedEnv != "prod" || items[0].PlatformBindingStatus != "registered" {
		t.Fatalf("office 应标注平台占用(环境 prod, registered): %+v", items[0])
	}
	if !items[1].PlatformManaged || items[1].PlatformManagedEnv != "" || items[1].PlatformBindingStatus != "rolled_back" {
		t.Fatalf("rolled 应标注占用、无环境名且状态为 rolled_back: %+v", items[1])
	}
	if items[2].PlatformManaged {
		t.Fatalf("fresh 未被占用: %+v", items[2])
	}

	if err := rejectPlatformManaged(items, apps); err == nil {
		t.Fatal("存在占用项时应返回错误")
	}
	// registered + 环境缺失（envNames 无映射）→ 文案不带环境名括号
	registeredNoEnv := []takeover.ScannedDeployment{
		{Name: "office", Namespace: "ns-b", PlatformManaged: true},
	}
	if err := rejectPlatformManaged(registeredNoEnv, apps); err == nil {
		t.Fatal("registered 无环境名时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台接管，不能重复接管") {
		t.Fatalf("应提示已被接管且不带环境名,实际: %v", err)
	}
	rolledOnly := []takeover.ScannedDeployment{{Name: "rolled", Namespace: "ns-b", PlatformManaged: true}}
	if err := rejectPlatformManaged(rolledOnly, apps); err == nil {
		t.Fatal("存在历史接管记录时应返回错误")
	} else if !strings.Contains(err.Error(), "存在历史接管记录") {
		t.Fatalf("应提示历史接管记录,实际: %v", err)
	}
	// 普通应用占用（无接管绑定）→ 提示处理同名应用，避免误导删除在用应用
	plainOnly := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c", PlatformManaged: true}}
	if err := rejectPlatformManaged(plainOnly, apps); err == nil {
		t.Fatal("普通应用占用时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台普通应用占用") {
		t.Fatalf("应提示普通应用占用,实际: %v", err)
	}
	plainAnnotate := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c"}}
	annotatePlatformManaged(plainAnnotate, apps, envNames)
	if !plainAnnotate[0].PlatformManaged || plainAnnotate[0].PlatformBindingStatus != "" || plainAnnotate[0].PlatformManagedEnv != "" {
		t.Fatalf("plain 应标注占用且绑定状态为空: %+v", plainAnnotate[0])
	}
	free := []takeover.ScannedDeployment{{Name: "fresh", Namespace: "ns-a"}}
	if err := rejectPlatformManaged(free, nil); err != nil {
		t.Fatalf("无占用项不应报错: %v", err)
	}
}

func TestRetryableItems(t *testing.T) {
	failed := model.TakeoverItem{Status: model.TakeoverStatusFailed}
	skippedOverwrite := model.TakeoverItem{Status: model.TakeoverStatusSkipped, Error: takeover.ErrFileConflict.Error() + "，需显式 overwrite 才能覆盖: apps/a/values.yaml"}
	skippedOther := model.TakeoverItem{Status: model.TakeoverStatusSkipped, Error: "其他原因"}
	success := model.TakeoverItem{Status: model.TakeoverStatusSuccess}
	items := []model.TakeoverItem{failed, skippedOverwrite, skippedOther, success}

	got := retryableItems(items, false)
	if len(got) != 1 || got[0].Status != model.TakeoverStatusFailed {
		t.Fatalf("默认仅 failed 可重试: %+v", got)
	}
	got = retryableItems(items, true)
	if len(got) != 2 {
		t.Fatalf("含 overwrite skip 时应 2 项: %+v", got)
	}
}

func TestRollbackTaskStatus(t *testing.T) {
	cases := []struct {
		name           string
		rollbackFailed int
		want           string
	}{
		{"全部回滚成功", 0, model.TakeoverStatusSuccess},
		{"部分回滚失败", 1, model.TakeoverStatusFailed},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := rollbackTaskStatus(tt.rollbackFailed); got != tt.want {
				t.Fatalf("rollbackFailed=%d 应收敛为 %s,实际 %s", tt.rollbackFailed, tt.want, got)
			}
		})
	}
}
