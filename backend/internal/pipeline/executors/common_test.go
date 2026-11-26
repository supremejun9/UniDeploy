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

func TestImageRepoOf(t *testing.T) {
	cases := []struct {
		ref  string
		repo string
		ok   bool
	}{
		{"harbor.local/dist/app:v1.2.3", "harbor.local/dist/app", true},
		{"harbor.local:8443/dist/app:v1", "harbor.local:8443/dist/app", true}, // 端口冒号不干扰
		{"app:latest", "app", true},
		{"harbor.local/dist/app", "", false},
		{"harbor.local:8443/app", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		repo, err := imageRepoOf(c.ref)
		if c.ok && (err != nil || repo != c.repo) {
			t.Errorf("imageRepoOf(%q) = (%q, %v), want repo %q", c.ref, repo, err, c.repo)
		}
		if !c.ok && err == nil {
			t.Errorf("imageRepoOf(%q) 应报错", c.ref)
		}
	}
}

func TestConfigBool(t *testing.T) {
	cfg := model.JSONMap{"t": "true", "f": "false", "bad": "yes", "spaced": " true "}
	for key, want := range map[string]bool{"t": true, "f": false, "spaced": true, "absent": false} {
		got, err := configBool(cfg, key)
		if err != nil || got != want {
			t.Errorf("configBool(%q) = (%v, %v), want %v", key, got, err, want)
		}
	}
	if _, err := configBool(cfg, "bad"); err == nil {
		t.Error("非法布尔取值应报配置错误")
	}
}

// TestJobPollGuard 轮询失败计数：阈值内放行继续等，连续达阈值判死并带最后误差，成功清零
func TestJobPollGuard(t *testing.T) {
	g := &jobPollGuard{target: "job-x"}
	for i := 1; i < jobPollMaxFailures; i++ {
		if err := g.onErr(errSentinel); err != nil {
			t.Fatalf("第 %d 次失败不应判死: %v", i, err)
		}
	}
	err := g.onErr(errSentinel)
	if err == nil {
		t.Fatal("连续失败达阈值应判死")
	}
	if !strings.Contains(err.Error(), "job-x") || !strings.Contains(err.Error(), "连续 5 次失败") {
		t.Errorf("错误应含目标与次数: %v", err)
	}
	// 成功查询清零后重新计数
	g.ok()
	if err := g.onErr(errSentinel); err != nil {
		t.Fatalf("清零后单次失败不应判死: %v", err)
	}
}

// errSentinel 轮询误差占位错误
var errSentinel = &testPollError{}

type testPollError struct{}

func (*testPollError) Error() string { return "etcdserver: request timed out" }
