package notification

import (
	"os"
	"testing"

	"github.com/unideploy/unideploy/internal/netguard"
)

// TestMain 本包测试大量经 httptest（监听 127.0.0.1）验证报文与错误分支，
// 出站客户端拨号层会拦截环回地址，这里放行 127.0.0.1/32；
// 断言 SSRF 拦截的用例自行清空 allowlist
func TestMain(m *testing.M) {
	if err := netguard.SetAllowlist([]string{"127.0.0.1/32"}); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}
