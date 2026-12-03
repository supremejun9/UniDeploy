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
	annotatePlatformManaged(sameEnv, apps, envNames, "env-1", nil)
	if !sameEnv[0].PlatformManaged || sameEnv[0].PlatformManagedEnv != "prod" || sameEnv[0].PlatformBindingStatus != "registered" {
		t.Fatalf("office 在绑定环境应标注占用(prod, registered): %+v", sameEnv[0])
	}
	if !sameEnv[1].PlatformManaged || sameEnv[1].PlatformBindingStatus != "rolled_back" {
		t.Fatalf("rolled 在原环境应标注占用(rolled_back): %+v", sameEnv[1])
	}
	if !sameEnv[3].PlatformManaged || sameEnv[3].PlatformManagedEnv != "prod" {
		t.Fatalf("graduated 在毕业绑定环境应标注占用(prod): %+v", sameEnv[3])
	}
	if err := rejectPlatformManaged(sameEnv, apps, "env-1", envNames, nil); err == nil {
		t.Fatal("绑定环境扫描存在占用项时应返回错误")
	}

	// 在其他环境 env-2 扫描：office 暂锁（他环境接管中）、rolled/graduated 可跨环境挂靠、plain 保守占用
	otherEnv := append([]takeover.ScannedDeployment(nil), items...)
	annotatePlatformManaged(otherEnv, apps, envNames, "env-2", nil)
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
	if err := rejectPlatformManaged(otherEnv, apps, "env-2", envNames, nil); err == nil {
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
	if err := rejectPlatformManaged(passItems, apps, "env-2", envNames, nil); err != nil {
		t.Fatalf("跨环境可挂靠项应放行: %v", err)
	}

	// plain（无任何绑定）保守占用文案
	plainOnly := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c"}}
	if err := rejectPlatformManaged(plainOnly, apps, "env-2", envNames, nil); err == nil {
		t.Fatal("普通应用占用时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台普通应用占用") {
		t.Fatalf("应提示普通应用占用,实际: %v", err)
	}
	plainAnnotate := []takeover.ScannedDeployment{{Name: "plain", Namespace: "ns-c"}}
	annotatePlatformManaged(plainAnnotate, apps, envNames, "env-2", nil)
	if !plainAnnotate[0].PlatformManaged || plainAnnotate[0].PlatformBindingStatus != "" || plainAnnotate[0].PlatformManagedEnv != "" {
		t.Fatalf("plain 应标注占用且绑定状态为空: %+v", plainAnnotate[0])
	}

	// registered + 环境缺失（envNames 无映射）→ 文案不带环境名括号
	registeredNoEnv := []takeover.ScannedDeployment{
		{Name: "office", Namespace: "ns-b"},
	}
	if err := rejectPlatformManaged(registeredNoEnv, apps, "env-1", map[string]string{}, nil); err == nil {
		t.Fatal("registered 无环境名时应返回错误")
	} else if !strings.Contains(err.Error(), "已被本平台接管，不能重复接管") {
		t.Fatalf("应提示已被接管且不带环境名,实际: %v", err)
	}

	free := []takeover.ScannedDeployment{{Name: "fresh", Namespace: "ns-a"}}
	if err := rejectPlatformManaged(free, nil, "env-2", nil, nil); err != nil {
		t.Fatalf("无占用项不应报错: %v", err)
	}
}

// 绑定表登记的环境应被视为已管理（跨环境毕业转正后，原环境不能被重复接管）
func TestAnnotateRejectBindingTableEnvManaged(t *testing.T) {
	apps := []model.Application{
		{ID: "app-1", Name: "svc", GitOps: &model.GitOpsBinding{EnvironmentID: "env-1", ArgoCDApplication: "svc-prod"}},
	}
	// 绑定表登记了 env-2（跨环境毕业转正），但主绑定仍是 env-1
	bindingEnvs := map[string]map[string]struct{}{"app-1": {"env-1": {}, "env-2": {}}}
	envNames := map[string]string{"env-1": "prod", "env-2": "dev"}

	// 扫描 env-2：主绑定不指向 env-2，但绑定表登记了 → 应标注占用，不能重复接管
	items := []takeover.ScannedDeployment{{Name: "svc", Namespace: "ns-dev"}}
	annotatePlatformManaged(items, apps, envNames, "env-2", bindingEnvs)
	if !items[0].PlatformManaged || items[0].PlatformManagedEnv != "dev" {
		t.Fatalf("绑定表登记的环境应标注占用(dev): %+v", items[0])
	}
	if err := rejectPlatformManaged(items, apps, "env-2", envNames, bindingEnvs); err == nil {
		t.Fatal("绑定表登记环境应拒绝重复接管")
	}

	// 扫描 env-3：未登记 → 可跨环境挂靠
	items3 := []takeover.ScannedDeployment{{Name: "svc", Namespace: "ns-stg"}}
	annotatePlatformManaged(items3, apps, envNames, "env-3", bindingEnvs)
	if items3[0].PlatformManaged || !items3[0].PlatformCrossEnvAvailable {
		t.Fatalf("未登记环境应可跨环境挂靠: %+v", items3[0])
	}
	if err := rejectPlatformManaged(items3, apps, "env-3", envNames, bindingEnvs); err != nil {
		t.Fatalf("未登记环境应放行: %v", err)
	}
}

// 自家已毕业 ArgoCD 产物命中扫描目标时，清除 already_managed（重新纳管免清痕）
func TestRelaxAlreadyManagedForOwnArtifact(t *testing.T) {
	apps := []model.Application{
		{ID: "app-1", Name: "api", GitOps: &model.GitOpsBinding{EnvironmentID: "env-1", ArgoCDApplication: "api-prod"}},
	}
	// 跨环境毕业转正：env-2 登记一行，ArgoCD 应用名 api-dev
	rows := []model.ApplicationGitOpsBinding{
		{ApplicationID: "app-1", EnvironmentID: "env-2", ArgoCDApplication: "api-dev"},
	}
	bindingEnvs := map[string]map[string]struct{}{"app-1": {"env-1": {}, "env-2": {}}}
	envNames := map[string]string{"env-1": "prod", "env-2": "dev", "env-3": "stg"}

	// 扫描 env-3：同名 api，ArgoCD 命中本平台已毕业产物 api（跨环境）→ already_managed 应被清除
	items := []takeover.ScannedDeployment{{Name: "api", Namespace: "ns-stg", AlreadyManaged: true}}
	relaxAlreadyManagedForOwnArtifacts(items, apps, bindingEnvs, rows, envNames, "env-3")
	// 命中口径 <name>-<scanEnvName> = api-stg 不在 owned，但 owned 含 "api-prod"/"api-dev"；
	// 同时 owned 会为每个登记环境推导 api-<envName>，这里 ArgoCDApplication 非空所以只含显式名。
	// 扫描 env-3 的 inArgoCD 候选为 {api, api-stg}；owned 不含这两者 → 不清除（符合预期：未命中自家产物）
	if !items[0].AlreadyManaged {
		t.Fatalf("未命中自家产物时不应清除 already_managed: %+v", items[0])
	}

	// 扫描 env-2：本环境已登记（bindingEnvs 含 env-2）→ 即使命中也不放宽，保持 already_managed
	itemsEnv2 := []takeover.ScannedDeployment{{Name: "api", Namespace: "ns-dev", AlreadyManaged: true}}
	relaxAlreadyManagedForOwnArtifacts(itemsEnv2, apps, bindingEnvs, rows, envNames, "env-2")
	if !itemsEnv2[0].AlreadyManaged {
		t.Fatalf("本环境已管理时不应放宽 already_managed: %+v", itemsEnv2[0])
	}

	// 扫描 env-3：owned 显式包含 "api"（若主绑定 ArgoCDApplication 恰为裸名 api）→ 命中清除
	appsBare := []model.Application{
		{ID: "app-2", Name: "api", GitOps: &model.GitOpsBinding{EnvironmentID: "env-1", ArgoCDApplication: "api"}},
	}
	itemsBare := []takeover.ScannedDeployment{{Name: "api", Namespace: "ns-stg", AlreadyManaged: true}}
	relaxAlreadyManagedForOwnArtifacts(itemsBare, appsBare, nil, nil, envNames, "env-3")
	if itemsBare[0].AlreadyManaged {
		t.Fatalf("命中自家裸名 ArgoCD 产物应清除 already_managed: %+v", itemsBare[0])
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
