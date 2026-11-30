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
		{Name: "graduated", Namespace: "ns-b"},
	}
	apps := []model.Application{
		{Name: "office", Takeover: &model.TakeoverBinding{Status: "registered", EnvironmentID: "env-1", Namespace: "ns-b"}},
		{Name: "rolled", Takeover: &model.TakeoverBinding{Status: "rolled_back", EnvironmentID: "env-1"}},
		{Name: "plain"},
		{Name: "graduated", GitOps: &model.GitOpsBinding{EnvironmentID: "env-1", RepoURL: "https://git.example/gitops.git"}},
	}
	envNames := map[string]string{"env-1": "prod", "env-2": "dev"}

	// 在绑定环境 env-1 扫描：office 占用、rolled 占用（历史回滚）、graduated 占用（毕业绑定）、plain 占用
	sameEnv := append([]takeover.ScannedDeployment(nil), items...)
	annotatePlatformManaged(sameEnv, apps, envNames, "env-1")
	if !sameEnv[0].PlatformManaged || sameEnv[0].PlatformManagedEnv != "prod" || sameEnv[0].PlatformBindingStatus != "registered" {
		t.Fatalf("office 在绑定环境应标注占用(prod, registered): %+v", sameEnv[0])
	}
	if !sameEnv[1].PlatformManaged || sameEnv[1].PlatformBindingStatus != "rolled_back" {
		t.Fatalf("rolled 在原环境应标注占用(rolled_back): %+v", sameEnv[1])
	}
	if !sameEnv[3].PlatformManaged || sameEnv[3].PlatformManagedEnv != "prod" {
		t.Fatalf("graduated 在毕业绑定环境应标注占用(prod): %+v", sameEnv[3])
	}
	if err := rejectPlatformManaged(sameEnv, apps, "env-1", envNames); err == nil {
		t.Fatal("绑定环境扫描存在占用项时应返回错误")
	}

	// 在其他环境 env-2 扫描：office 暂锁（他环境接管中）、rolled/graduated 可跨环境挂靠、plain 保守占用
	otherEnv := append([]takeover.ScannedDeployment(nil), items...)
	annotatePlatformManaged(otherEnv, apps, envNames, "env-2")
	if !otherEnv[0].PlatformCrossEnvLocked || !otherEnv[0].PlatformManaged || otherEnv[0].PlatformManagedEnv != "prod" {
		t.Fatalf("office 他环境接管中应标注暂锁: %+v", otherEnv[0])
	}
	if otherEnv[1].PlatformManaged || !otherEnv[1].PlatformCrossEnvAvailable {
		t.Fatalf("rolled 在其他环境应可跨环境挂靠: %+v", otherEnv[1])
	}
	if otherEnv[2].PlatformManaged || otherEnv[2].PlatformCrossEnvAvailable {
		t.Fatalf("fresh 无同名应用不应有任何标注: %+v", otherEnv[2])
	}
	if !otherEnv[3].PlatformCrossEnvAvailable || otherEnv[3].PlatformManagedEnv != "prod" {
		t.Fatalf("graduated 在其他环境应可跨环境挂靠: %+v", otherEnv[3])
	}
	if err := rejectPlatformManaged(otherEnv, apps, "env-2", envNames); err == nil {
		t.Fatal("他环境接管中暂锁项应整体拒绝")
	} else if !strings.Contains(err.Error(), "正在其他环境接管中") {
		t.Fatalf("应提示他环境接管中,实际: %v", err)
	}

	// 仅暂锁外的项（rolled/graduated/fresh）在 env-2 放行
	passItems := []takeover.ScannedDeployment{
		{Name: "rolled", Namespace: "ns-b"},
		{Name: "graduated", Namespace: "ns-b"},
		{Name: "fresh", Namespace: "ns-a"},
	}
	if err := rejectPlatformManaged(passItems, apps, "env-2", envNames); err != nil {
		t.Fatalf("跨环境可挂靠项应放行: %v", err)
	}

	// plain（无任何绑定）保守占用文案
	plainOnly := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c"}}
	if err := rejectPlatformManaged(plainOnly, apps, "env-2", envNames); err == nil {
		t.Fatal("普通应用占用时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台普通应用占用") {
		t.Fatalf("应提示普通应用占用,实际: %v", err)
	}
	plainAnnotate := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c"}}
	annotatePlatformManaged(plainAnnotate, apps, envNames, "env-2")
	if !plainAnnotate[0].PlatformManaged || plainAnnotate[0].PlatformBindingStatus != "" || plainAnnotate[0].PlatformManagedEnv != "" {
		t.Fatalf("plain 应标注占用且绑定状态为空: %+v", plainAnnotate[0])
	}

	// registered + 环境缺失（envNames 无映射）→ 文案不带环境名括号
	registeredNoEnv := []takeover.ScannedDeployment{
		{Name: "office", Namespace: "ns-b"},
	}
	if err := rejectPlatformManaged(registeredNoEnv, apps, "env-1", map[string]string{}); err == nil {
		t.Fatal("registered 无环境名时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台接管，不能重复接管") {
		t.Fatalf("应提示已被接管且不带环境名,实际: %v", err)
	}

	free := []takeover.ScannedDeployment{{Name: "fresh", Namespace: "ns-a"}}
	if err := rejectPlatformManaged(free, nil, "env-2", nil); err != nil {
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
