package executors

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/model"
)

func TestParseBuildSource(t *testing.T) {
	t.Run("缺省与 git 显式值均走原生克隆", func(t *testing.T) {
		for _, src := range []string{"", "git"} {
			cfg := model.JSONMap{}
			if src != "" {
				cfg["source"] = src
			}
			got, err := parseBuildSource(cfg, map[string]string{})
			if err != nil {
				t.Fatalf("source=%q 应合法: %v", src, err)
			}
			if got.mode != buildSourceGit || got.objectKey != "" {
				t.Errorf("source=%q 应为 git 模式, got %+v", src, got)
			}
		}
	})

	t.Run("upstream 缺 WORKSPACE_REF 立即报错", func(t *testing.T) {
		_, err := parseBuildSource(model.JSONMap{"source": "upstream"}, map[string]string{})
		if err == nil || !strings.Contains(err.Error(), "WORKSPACE_REF") {
			t.Errorf("缺上游产出应报错, got %v", err)
		}
	})

	t.Run("upstream 键非法拒绝", func(t *testing.T) {
		vars := map[string]string{"WORKSPACE_REF": "runs/../../etc/passwd"}
		_, err := parseBuildSource(model.JSONMap{"source": "upstream"}, vars)
		if err == nil || !strings.Contains(err.Error(), "非法") {
			t.Errorf("穿越键应拒绝, got %v", err)
		}
	})

	t.Run("upstream 合法键通过并保留对象键", func(t *testing.T) {
		vars := map[string]string{"WORKSPACE_REF": "runs/550e8400-e29b-41d4-a716-446655440000/ws.tar.gz"}
		got, err := parseBuildSource(model.JSONMap{"source": "upstream"}, vars)
		if err != nil {
			t.Fatalf("合法键应通过: %v", err)
		}
		if got.mode != buildSourceUpstream || got.objectKey != vars["WORKSPACE_REF"] {
			t.Errorf("解析结果不符: %+v", got)
		}
	})

	t.Run("非法 source 取值拒绝（防笔误静默走 git）", func(t *testing.T) {
		_, err := parseBuildSource(model.JSONMap{"source": "gitlab"}, map[string]string{})
		if err == nil || !strings.Contains(err.Error(), "仅允许 git / upstream") {
			t.Errorf("非法取值应报错, got %v", err)
		}
	})
}

func TestPipelineForBuildBaseImage(t *testing.T) {
	pipeline := &model.Pipeline{
		ID:           "p1",
		NativeConfig: model.ParamMap{"base_image": "harbor.example.com/base/jdk:17"},
	}

	t.Run("节点未配置基础镜像时保持流水线级原对象", func(t *testing.T) {
		got := pipelineForBuild(pipeline, model.JSONMap{})
		if got != pipeline {
			t.Fatalf("应原样返回流水线对象，实际产生了副本")
		}
	})

	t.Run("节点配置覆盖流水线级且不污染原对象", func(t *testing.T) {
		got := pipelineForBuild(pipeline, model.JSONMap{"base_image": " harbor.example.com/base/node:14 "})
		if got == pipeline {
			t.Fatalf("应返回副本而非原对象")
		}
		if got.NativeConfig["base_image"] != "harbor.example.com/base/node:14" {
			t.Errorf("覆盖值应 trim 后生效, got %v", got.NativeConfig["base_image"])
		}
		if pipeline.NativeConfig["base_image"] != "harbor.example.com/base/jdk:17" {
			t.Errorf("原 pipeline 的 NativeConfig 被污染: %v", pipeline.NativeConfig)
		}
	})

	t.Run("流水线无 NativeConfig 时副本可安全写入", func(t *testing.T) {
		bare := &model.Pipeline{ID: "p2"}
		got := pipelineForBuild(bare, model.JSONMap{"base_image": "harbor.example.com/base/jdk:21"})
		if got.NativeConfig["base_image"] != "harbor.example.com/base/jdk:21" {
			t.Errorf("Nil NativeConfig 应初始化后写入, got %v", got.NativeConfig)
		}
		if bare.NativeConfig != nil {
			t.Errorf("原 pipeline 的 NativeConfig 应保持 nil, got %v", bare.NativeConfig)
		}
	})

	t.Run("运行镜像覆盖且与编译镜像互不干扰", func(t *testing.T) {
		got := pipelineForBuild(pipeline, model.JSONMap{"runtime_base_image": " harbor.example.com/base/jre:21-slim "})
		if got.NativeConfig["base_image"] != "harbor.example.com/base/jdk:17" {
			t.Errorf("未配置节点值时应保留流水线级编译镜像, got %v", got.NativeConfig["base_image"])
		}
		if got.NativeConfig["runtime_base_image"] != "harbor.example.com/base/jre:21-slim" {
			t.Errorf("运行镜像应 trim 后写入, got %v", got.NativeConfig["runtime_base_image"])
		}
		if pipeline.NativeConfig["runtime_base_image"] != "" {
			t.Errorf("原 pipeline 被污染: %v", pipeline.NativeConfig)
		}
	})

	t.Run("仅配置运行镜像时也产生副本", func(t *testing.T) {
		bare := &model.Pipeline{ID: "p2"}
		got := pipelineForBuild(bare, model.JSONMap{"runtime_base_image": "harbor.example.com/base/nginx:alpine"})
		if got == bare {
			t.Fatalf("仅运行镜像也应返回副本")
		}
		if got.NativeConfig["runtime_base_image"] != "harbor.example.com/base/nginx:alpine" {
			t.Errorf("运行镜像应写入, got %v", got.NativeConfig)
		}
	})
}

func TestPipelineForBuildOverridesCredentialsAndContextDir(t *testing.T) {
	bare := &model.Pipeline{ID: "p3", NativeConfig: model.ParamMap{"build_credential_ids": "legacy-cred"}}
	got := pipelineForBuild(bare, model.JSONMap{
		"build_credential_ids": []any{"cred-a", " cred-b ", "cred-a", ""},
		"context_dir":          " services/api ",
	})
	if got.NativeConfig["build_credential_ids"] != "cred-a,cred-b" {
		t.Errorf("期望去重逗号串 cred-a,cred-b，实际 %q", got.NativeConfig["build_credential_ids"])
	}
	if got.NativeConfig["context_dir"] != "services/api" {
		t.Errorf("期望 context_dir=services/api，实际 %q", got.NativeConfig["context_dir"])
	}
	if bare.NativeConfig["build_credential_ids"] != "legacy-cred" || bare.NativeConfig["context_dir"] != "" {
		t.Errorf("原 pipeline 被污染: %+v", bare.NativeConfig)
	}

	gotStr := pipelineForBuild(bare, model.JSONMap{"build_credential_ids": "cred-x, cred-y"})
	if gotStr.NativeConfig["build_credential_ids"] != "cred-x,cred-y" {
		t.Errorf("逗号字符串形态应透传，实际 %q", gotStr.NativeConfig["build_credential_ids"])
	}
}

func TestPipelineForBuildResourceCacheNodeSelectorAndJobPullPolicy(t *testing.T) {
	base := &model.Pipeline{ID: "p-opt"}
	cfg := model.JSONMap{
		"resource_profile": "large",
		"disable_cache":    true,
		"node_selector":    map[string]any{"build-pool": "dedicated", "arch": "amd64"},
	}
	if err := validateBuildKitNodeOverrides(cfg); err != nil {
		t.Fatalf("合法节点覆盖校验不应报错: %v", err)
	}
	got := pipelineForBuild(base, cfg)
	if got.NativeConfig["resource_profile"] != "large" || got.NativeConfig["disable_cache"] != "true" {
		t.Fatalf("resource_profile/disable_cache 覆盖不符: %+v", got.NativeConfig)
	}
	if !strings.Contains(got.NativeConfig["node_selector"], `"build-pool":"dedicated"`) {
		t.Fatalf("node_selector 序列化不符: %s", got.NativeConfig["node_selector"])
	}
	if err := validateBuildKitNodeOverrides(model.JSONMap{"resource_profile": "huge"}); err == nil {
		t.Fatal("非法 resource_profile 应报错")
	}

	// 验证 git_clone / shell / ssh_deploy / ssh_probe 的容器 ImagePullPolicy 均为 PullIfNotPresent
	cloneJob := gitCloneJobSpec(gitCloneJobInput{name: "c1", namespace: "ns", image: "alpine/git:latest", secretName: "s1", cfg: &cloneConfig{depth: 1}})
	if cloneJob.Spec.Template.Spec.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatal("gitCloneJobSpec ImagePullPolicy 应为 PullIfNotPresent")
	}
	shJob := shellJobSpec(shellJobInput{name: "s1", namespace: "ns", image: "alpine:latest", script: "echo ok"})
	if shJob.Spec.Template.Spec.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatal("shellJobSpec ImagePullPolicy 应为 PullIfNotPresent")
	}
	sshJob := sshJobSpec(sshJobInput{name: "ssh1", namespace: "ns", image: "alpine:latest", secretName: "sec", cfg: &sshConfig{host: "10.0.0.1", port: 22, username: "root", authType: "password"}})
	if sshJob.Spec.Template.Spec.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatal("sshJobSpec ImagePullPolicy 应为 PullIfNotPresent")
	}
	probeJob, _, err := SSHProbeResources("probe-1", "ns", "alpine:latest", model.JSONMap{
		"host": "10.0.0.1", "username": "root", "auth_type": "password", "password": "secret",
	})
	if err != nil || probeJob.Spec.Template.Spec.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatalf("SSHProbeResources ImagePullPolicy 应为 PullIfNotPresent, err=%v", err)
	}
}
