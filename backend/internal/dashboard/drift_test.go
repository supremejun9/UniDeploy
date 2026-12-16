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
