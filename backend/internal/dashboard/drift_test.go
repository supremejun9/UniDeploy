package dashboard

import (
	"testing"

	"github.com/unideploy/unideploy/internal/argocd"
	"github.com/unideploy/unideploy/internal/model"
)

// 一致性 = 100 × (1 - 漂移占比)；曾误写为 (1-漂移数)/总数×100（漂移≥1 即负分）
func TestGitopsConsistencyValue(t *testing.T) {
	if got := gitopsConsistencyValue(82, 14); got != 82.9 {
		t.Fatalf("14/82 漂移应得 82.9，实际 %v", got)
	}
	if got := gitopsConsistencyValue(82, 0); got != 100 {
		t.Fatalf("无漂移应得 100，实际 %v", got)
	}
	if got := gitopsConsistencyValue(10, 10); got != 0 {
		t.Fatalf("全部漂移应得 0，实际 %v", got)
	}
}

func TestArgoAppTargetsEnv(t *testing.T) {
	env := &model.Environment{K8sClusterURL: "https://10.90.8.5:6443"}
	cases := []struct {
		server string
		want   bool
	}{
		{"https://10.90.8.5:6443", true},         // 与环境集群 URL 一致（平台应用形态）
		{"https://kubernetes.default.svc", true}, // in-cluster（接管应用形态）
		{"https://kubernetes.default.svc.cluster.local", true},
		{"http://kubernetes.default.svc", true},
		{"https://kubernetes.default", true},
		{"", true},                        // 空 destination 视为指向本实例集群
		{"https://10.80.8.5:6443", false}, // 其他集群
		{"https://other-argocd.example.com", false},
	}
	for _, c := range cases {
		app := &argocd.ApplicationSummary{DestinationServer: c.server}
		if got := argoAppTargetsEnv(app, env); got != c.want {
			t.Fatalf("argoAppTargetsEnv(%q)=%v，期望 %v", c.server, got, c.want)
		}
	}
}

// 共享同一 ArgoCD 的多个环境：in-cluster / 空 destination 按 -{envName} 最长后缀
// 归属对应环境，无匹配归组内首个环境兜底；独占 ArgoCD 环境保持 in-cluster 恒归属
func TestSharedArgoCDInClusterOwnership(t *testing.T) {
	envs := []model.Environment{
		{ID: "e1", Name: "dev", ArgoCDURL: "https://argo.shared", K8sClusterURL: "https://dev-cluster"},
		{ID: "e2", Name: "uat", ArgoCDURL: "https://argo.shared", K8sClusterURL: "https://uat-cluster"},
		{ID: "e3", Name: "solo", ArgoCDURL: "https://argo.solo", K8sClusterURL: "https://solo-cluster"},
	}
	groups := buildArgoEnvGroups(envs)
	if !groups["e1"].shared || !groups["e2"].shared || groups["e1"] != groups["e2"] {
		t.Fatalf("共享 URL 环境应同组且 shared: %+v %+v", groups["e1"], groups["e2"])
	}
	if groups["e3"].shared {
		t.Fatal("独占 ArgoCD 环境不应标记 shared")
	}

	uatApp := &argocd.ApplicationSummary{Name: "order-uat", DestinationServer: "https://kubernetes.default.svc"}
	if argoAppOwnedByEnv(uatApp, &envs[0], groups["e1"]) {
		t.Fatal("共享组内 -uat 后缀应用不应归属首个环境 dev")
	}
	if !argoAppOwnedByEnv(uatApp, &envs[1], groups["e2"]) {
		t.Fatal("共享组内 -uat 后缀应用应归属 uat")
	}
	// 空 destination 同样走共享组归属规则
	emptyDest := &argocd.ApplicationSummary{Name: "order-uat"}
	if !argoAppOwnedByEnv(emptyDest, &envs[1], groups["e2"]) || argoAppOwnedByEnv(emptyDest, &envs[0], groups["e1"]) {
		t.Fatal("空 destination 应按共享组后缀归属 uat")
	}
	// 后缀不匹配任何环境：仅首个环境兜底
	orphan := &argocd.ApplicationSummary{Name: "legacy-app", DestinationServer: "https://kubernetes.default.svc"}
	if !argoAppOwnedByEnv(orphan, &envs[0], groups["e1"]) {
		t.Fatal("无后缀匹配的 in-cluster 应用应由首个环境兜底")
	}
	if argoAppOwnedByEnv(orphan, &envs[1], groups["e2"]) {
		t.Fatal("无后缀匹配的 in-cluster 应用不应重复归属后续环境")
	}
	// 独占 ArgoCD：in-cluster 恒归属
	if !argoAppOwnedByEnv(orphan, &envs[2], groups["e3"]) {
		t.Fatal("独占 ArgoCD 的 in-cluster 应用应归属该环境")
	}
	// 显式 destination 仍按集群 URL 匹配，不受共享组影响
	explicit := &argocd.ApplicationSummary{Name: "order-uat", DestinationServer: "https://uat-cluster"}
	if argoAppOwnedByEnv(explicit, &envs[0], groups["e1"]) || !argoAppOwnedByEnv(explicit, &envs[1], groups["e2"]) {
		t.Fatal("显式 destination 应按 k8s_cluster_url 匹配归属")
	}
}

func TestResolveInClusterOwnerLongestSuffix(t *testing.T) {
	names := []string{"env", "prod-env"}
	if got := resolveInClusterOwner("app-prod-env", names, "env"); got != "prod-env" {
		t.Fatalf("最长后缀匹配应选 prod-env，实际 %s", got)
	}
	if got := resolveInClusterOwner("app-env", names, "env"); got != "env" {
		t.Fatalf("应匹配 env，实际 %s", got)
	}
	if got := resolveInClusterOwner("orphan", names, "env"); got != "env" {
		t.Fatalf("无匹配应回退 fallback，实际 %s", got)
	}
}

// 空 ArgoCDURL 的环境互不成组，避免多个未配置环境误触发共享消歧
func TestBuildArgoEnvGroupsEmptyURLIndependent(t *testing.T) {
	envs := []model.Environment{
		{ID: "a", Name: "a"},
		{ID: "b", Name: "b"},
	}
	groups := buildArgoEnvGroups(envs)
	if groups["a"] == groups["b"] || groups["a"].shared || groups["b"].shared {
		t.Fatal("空 URL 环境应各自独立成组")
	}
}
