package errx

import (
	"errors"
	"testing"
)

// 调用点 message 常以冒号空格结尾（供日志引出细节），客户端文案须去掉再拼接兜底话术
func TestDetailErrorsTrimTrailingColon(t *testing.T) {
	cases := map[string]string{
		"ArgoCD 调用失败: ":    "ArgoCD 调用失败",
		"ArgoCD 同步失败：":     "ArgoCD 同步失败",
		"清理制品文件失败: ":       "清理制品文件失败",
		"拉取镜像 Tag 失败":      "拉取镜像 Tag 失败",
		"解析 LDAP 配置失败 :  ": "解析 LDAP 配置失败",
	}
	for in, want := range cases {
		if got := clientMessage(in); got != want {
			t.Fatalf("clientMessage(%q) = %q, want %q", in, got, want)
		}
	}
	if msg := InternalDetail("清理制品文件失败: ", errors.New("boom")).Message; msg != "清理制品文件失败，请稍后重试或联系管理员" {
		t.Fatalf("InternalDetail msg = %q", msg)
	}
	if msg := ServiceUnavailableDetail("ArgoCD 调用失败: ", errors.New("boom")).Message; msg != "ArgoCD 调用失败，请稍后重试或联系管理员" {
		t.Fatalf("ServiceUnavailableDetail msg = %q", msg)
	}
}
