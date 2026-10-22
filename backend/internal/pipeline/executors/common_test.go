package executors

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestConfigStr(t *testing.T) {
	cfg := model.JSONMap{"image": "  alpine:3.19  ", "count": 3}
	if got := configStr(cfg, "image"); got != "alpine:3.19" {
		t.Errorf("configStr = %q, want 去空白后的镜像名", got)
	}
	if got := configStr(cfg, "missing"); got != "" {
		t.Errorf("缺失字段应返回空串，got %q", got)
	}
	if got := configStr(cfg, "count"); got != "" {
		t.Errorf("非字符串值应返回空串，got %q", got)
	}
}

func TestRequireConfig(t *testing.T) {
	if _, err := requireConfig(model.JSONMap{}, "script"); err == nil {
		t.Error("缺失必填字段应报错")
	} else if !strings.Contains(err.Error(), "script") {
		t.Errorf("错误信息应指名缺失字段，got %v", err)
	}
	if v, err := requireConfig(model.JSONMap{"script": " echo hi "}, "script"); err != nil || v != "echo hi" {
		t.Errorf("requireConfig = (%q, %v), want 去空白值", v, err)
	}
}

func TestImageTagOf(t *testing.T) {
	cases := []struct {
		ref string
		tag string
		ok  bool
	}{
		{"harbor.local/dist/app:v1.2.3", "v1.2.3", true},
		{"harbor.local:8443/dist/app:v1", "v1", true}, // 端口冒号不干扰
		{"app:latest", "latest", true},
		{"harbor.local/dist/app", "", false},  // 无 tag
		{"harbor.local/dist/app:", "", false}, // 空 tag
		{"harbor.local:8443/app", "", false},  // 仅 host:port
		{"", "", false},
	}
	for _, c := range cases {
		tag, err := imageTagOf(c.ref)
		if c.ok && (err != nil || tag != c.tag) {
			t.Errorf("imageTagOf(%q) = (%q, %v), want tag %q", c.ref, tag, err, c.tag)
		}
		if !c.ok && err == nil {
			t.Errorf("imageTagOf(%q) 应报错", c.ref)
		}
	}
}
