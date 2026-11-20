package native

import (
	"encoding/base64"
	"strings"
	"testing"
)

// 平台托管 Dockerfile（template/inline 模式）：base64 env 注入 + 主容器落盘 +
// dockerfile local 指向独立目录，仓库内路径不再参与
func TestBuildJobSpecInlineDockerfile(t *testing.T) {
	in := validBuildInput()
	in.DockerfilePath = ""
	in.DockerfileInline = "FROM alpine:3.20\nRUN echo hello\n"
	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]

	var b64 string
	for _, e := range main.Env {
		if e.Name == envPlatformDockerfileB64 {
			b64 = e.Value
		}
	}
	if b64 == "" {
		t.Fatal("缺少 PLATFORM_DOCKERFILE_B64 环境变量")
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || string(decoded) != in.DockerfileInline {
		t.Fatalf("base64 内容不符: %q err=%v", decoded, err)
	}

	script := main.Command[2]
	if !strings.Contains(script, "mkdir -p "+platformDockerfileDir) ||
		!strings.Contains(script, "base64 -d > "+platformDockerfileDir+"/"+platformDockerfileName) {
		t.Fatalf("入口脚本缺少落盘步骤: %s", script)
	}
	if !strings.Contains(script, "exec buildctl-daemonless.sh") {
		t.Fatalf("入口脚本丢失构建命令: %s", script)
	}

	joined := strings.Join(main.Args, " ")
	if !strings.Contains(joined, "--local=dockerfile="+platformDockerfileDir) {
		t.Fatalf("dockerfile local 未指向托管目录: %s", joined)
	}
	if strings.Contains(joined, "--opt=filename=") {
		t.Fatalf("托管模式文件名恒为 Dockerfile，不应传 filename: %s", joined)
	}
	if !strings.Contains(joined, "--local=context=/workspace") {
		t.Fatalf("构建上下文应保持仓库工作区: %s", joined)
	}
}

// inline 与 buildkitd 配置并存：落盘步骤在前，配置注入保留
func TestBuildJobSpecInlineWithBuildkitdToml(t *testing.T) {
	in := validBuildInput()
	in.DockerfilePath = ""
	in.DockerfileInline = "FROM alpine\n"
	in.BuildkitdToml = "[registry.\"harbor.local\"]\n  http = true\n"
	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	script := job.Spec.Template.Spec.Containers[0].Command[2]
	inlineIdx := strings.Index(script, "base64 -d")
	tomlIdx := strings.Index(script, "BUILDKITD_TOML")
	if inlineIdx < 0 || tomlIdx < 0 || inlineIdx > tomlIdx {
		t.Fatalf("落盘应先于 buildkitd 配置注入: %s", script)
	}
}

// repo 模式不受影响：无托管 env、无落盘步骤
func TestBuildJobSpecRepoModeNoInline(t *testing.T) {
	job, err := BuildJobSpec(validBuildInput())
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	main := job.Spec.Template.Spec.Containers[0]
	for _, e := range main.Env {
		if e.Name == envPlatformDockerfileB64 {
			t.Fatal("repo 模式不应注入 PLATFORM_DOCKERFILE_B64")
		}
	}
	if strings.Contains(main.Command[2], "base64 -d") {
		t.Fatal("repo 模式不应有落盘步骤")
	}
}

func TestBuildJobSpecDockerfileSourceValidation(t *testing.T) {
	in := validBuildInput()
	in.DockerfilePath = ""
	if _, err := BuildJobSpec(in); err == nil {
		t.Fatal("路径与托管内容均为空应拒绝")
	}
	in.DockerfileInline = "   "
	if _, err := BuildJobSpec(in); err == nil {
		t.Fatal("托管内容纯空白应拒绝")
	}
}