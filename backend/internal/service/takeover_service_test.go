package service

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/takeover"
)

// TestEnsureRequestedResolved 预览目标兜底校验：纯名与 namespace/name 两种
// 传参格式都必须命中（页面以 ns/name 传参，严格相等误报曾致预览必现 500）
func TestEnsureRequestedResolved(t *testing.T) {
	selected := []takeover.DiscoveredDeployment{
		{Info: takeover.ScannedDeployment{Name: "capol-external-db-server", Namespace: "custody"}},
		{Info: takeover.ScannedDeployment{Name: "aml-ruleserver", Namespace: "kr-local"}},
	}

	// 纯名与 ns/name 均应通过
	if err := ensureRequestedResolved(selected, []string{"capol-external-db-server", "custody/capol-external-db-server", "kr-local/aml-ruleserver"}); err != nil {
		t.Fatalf("合法请求不应报错: %v", err)
	}
	// 不存在的目标应报错
	err := ensureRequestedResolved(selected, []string{"custody/ghost"})
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("未命中目标应报不存在,实际: %v", err)
	}
}
