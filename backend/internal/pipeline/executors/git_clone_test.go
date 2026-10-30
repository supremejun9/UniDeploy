package executors

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/native"
	"github.com/unideploy/unideploy/internal/storage"
)

func TestParseCloneConfig(t *testing.T) {
	t.Run("显式配置全量通过", func(t *testing.T) {
		c, err := parseCloneConfig(model.JSONMap{"git_ref": "release/v2.1", "depth": "3", "submodules": true}, nil)
		if err != nil {
			t.Fatalf("合法配置不应报错: %v", err)
		}
		if c.ref != "release/v2.1" || c.depth != 3 || !c.submodules {
			t.Errorf("配置解析不符: %+v", c)
		}
	})

	t.Run("缺省 ref 走触发参数 TAG 优先回退 BRANCH", func(t *testing.T) {
		c, err := parseCloneConfig(model.JSONMap{}, map[string]string{"TAG": "v1.0.0", "BRANCH": "main"})
		if err != nil || c.ref != "v1.0.0" {
			t.Errorf("TAG 应优先, got (%q, %v)", c.ref, err)
		}
		c, err = parseCloneConfig(model.JSONMap{}, map[string]string{"BRANCH": "main"})
		if err != nil || c.ref != "main" {
			t.Errorf("无 TAG 应回退 BRANCH, got (%q, %v)", c.ref, err)
		}
		c, err = parseCloneConfig(model.JSONMap{}, nil)
		if err != nil || c.ref != "" {
			t.Errorf("无触发参数应为默认分支, got (%q, %v)", c.ref, err)
		}
	})

	t.Run("缺省 depth 回落 1，submodules 兼容字符串", func(t *testing.T) {
		c, err := parseCloneConfig(model.JSONMap{"submodules": "true"}, nil)
		if err != nil || c.depth != 1 || !c.submodules {
			t.Errorf("缺省值解析不符: %+v, %v", c, err)
		}
	})

	t.Run("ref 注入载荷被白名单拒绝", func(t *testing.T) {
		cases := []string{
			"main; reboot",
			"main$(id)",
			"--upload-pack=rm -rf /",
			"a b",
			"main~1",
			"main^2",
			"feature/x:tag",
			"-oProxyCommand=evil",
		}
		for _, ref := range cases {
			if _, err := parseCloneConfig(model.JSONMap{"git_ref": ref}, nil); err == nil {
				t.Errorf("git_ref=%q 应被拒绝", ref)
			}
		}
	})

	t.Run("触发参数中的注入 ref 同样被拒", func(t *testing.T) {
		vars := map[string]string{"BRANCH": "main; reboot"}
		if _, err := parseCloneConfig(model.JSONMap{}, vars); err == nil {
			t.Error("触发参数 ref 注入应被拒绝")
		}
	})

	t.Run("depth 边界校验", func(t *testing.T) {
		for _, bad := range []string{"0", "-1", "1001", "abc", "1 2"} {
			if _, err := parseCloneConfig(model.JSONMap{"depth": bad}, nil); err == nil {
				t.Errorf("depth=%q 应报错", bad)
			}
		}
	})
}

func TestCloneScript(t *testing.T) {
	cfg := &cloneConfig{ref: "v1.0", depth: 5, submodules: true}
	s := cloneScript(cfg)
	for _, want := range []string{
		// 镜像自带 git+curl，脚本不再 apk 装包（集群 Pod 解析不了外网软件源）
		`clone_once() { git clone --depth 5 --branch 'v1.0' "$GIT_URL" /workspace; }`,
		"clone_once || (sleep 2 && rm -rf /workspace && clone_once) || (sleep 5 && rm -rf /workspace && clone_once)",
		"git -C /workspace submodule update --init --recursive",
		`echo "GIT_COMMIT=$(git -C /workspace rev-parse HEAD)"`,
		"tar -czf /tmp/ws.tar.gz --exclude=.git -C /workspace .",
		`-T /tmp/ws.tar.gz "$UPLOAD_URL"`,
		"--max-time 1800",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("脚本缺少 %s\n完整脚本:\n%s", want, s)
		}
	}
	// 凭证经 envFrom 注入：脚本按变量引用，不出现 GIT_URL 值与签名
	if !strings.Contains(s, `"$GIT_URL"`) || !strings.Contains(s, `"$UPLOAD_URL"`) {
		t.Errorf("凭证必须经环境变量引用:\n%s", s)
	}
	if strings.Contains(s, "https://oauth2:") {
		t.Errorf("脚本不得内嵌含 token 的 URL:\n%s", s)
	}

	// 默认分支：无 --branch 段；未开 submodules 无子模块行
	def := cloneScript(&cloneConfig{depth: 1})
	if strings.Contains(def, "--branch") || strings.Contains(def, "submodule") {
		t.Errorf("默认配置不应包含 --branch/submodule:\n%s", def)
	}
}

func TestGitCommitLineCapture(t *testing.T) {
	if m := gitCommitLine.FindStringSubmatch("GIT_COMMIT=0123456789abcdef0123456789abcdef01234567"); m == nil || m[1] != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("完整 SHA 应捕获, got %v", m)
	}
	if m := gitCommitLine.FindStringSubmatch("GIT_COMMIT=abc1234"); m == nil || m[1] != "abc1234" {
		t.Errorf("短 SHA 应捕获, got %v", m)
	}
	for _, no := range []string{"GIT_COMMIT=", "git commit abc", "GIT_COMMIT=NOT-HEX", "echo GIT_COMMIT=abc"} {
		if gitCommitLine.MatchString(no) {
			t.Errorf("非定版行不应匹配: %q", no)
		}
	}
}

func TestGitCloneJobSpec(t *testing.T) {
	in := gitCloneJobInput{
		name: "clone-build-abc-1", namespace: "unideploy-test",
		pipelineID: "p1", runID: "run-1", secretName: "clone-x-gitclone",
		image: native.DefaultGitCloneImage, cfg: &cloneConfig{ref: "main", depth: 1},
	}
	job := gitCloneJobSpec(in)
	if len(job.Spec.Template.Spec.Containers) != 1 {
		t.Fatal("应为单容器")
	}
	main := job.Spec.Template.Spec.Containers[0]
	if main.Name != shellContainerName {
		t.Errorf("容器名应为 main（日志 WS 兼容）, got %s", main.Name)
	}
	if main.Image != native.DefaultGitCloneImage {
		t.Errorf("镜像应为 alpine/git, got %s", main.Image)
	}
	if len(main.EnvFrom) != 1 || main.EnvFrom[0].SecretRef.Name != in.secretName {
		t.Errorf("凭证应经 envFrom Secret 注入, got %+v", main.EnvFrom)
	}
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != gitCloneDeadline {
		t.Errorf("Job 应带超时兜底, got %v", job.Spec.ActiveDeadlineSeconds)
	}
	if job.Labels[native.LabelRunID] != "run-1" {
		t.Errorf("Job 应打 run 标签, got %v", job.Labels)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Error("失败不应重试（重试语义归平台）")
	}
}

func TestCloneSecretSpec(t *testing.T) {
	s := cloneSecretSpec("clone-x-gitclone", "p1", "run-1", "https://oauth2:tok@gitlab.example.com/t/a.git", "https://minio/upload?sig=1")
	if string(s.Data["GIT_URL"]) != "https://oauth2:tok@gitlab.example.com/t/a.git" {
		t.Errorf("Secret 应承载 GIT_URL, got %q", s.Data["GIT_URL"])
	}
	if !strings.Contains(string(s.Data["UPLOAD_URL"]), "sig=1") {
		t.Errorf("Secret 应承载上传签名, got %q", s.Data["UPLOAD_URL"])
	}
	if s.Labels[native.LabelRunID] != "run-1" {
		t.Errorf("Secret 应打 run 标签, got %v", s.Labels)
	}
	if s.Type != corev1.SecretTypeOpaque {
		t.Errorf("应为 Opaque, got %s", s.Type)
	}
}

// storage 未启用是最前置检查：其余依赖（repo/provider 为 nil）不应被触达
func TestGitCloneExecutorRequiresStorage(t *testing.T) {
	disabled, err := storage.New(storage.Config{})
	if err != nil {
		t.Fatalf("Disabled 构造失败: %v", err)
	}
	e := NewGitCloneExecutor(nil, nil, nil, disabled)
	tc, outputs := sshTaskContext(model.JSONMap{}) // 复用手工 TaskContext 构造
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Execute(ctx, tc); err == nil || !strings.Contains(err.Error(), "对象存储") {
		t.Errorf("未配置对象存储应报可诊断错误, got %v", err)
	}
	if len(*outputs) != 0 {
		t.Errorf("失败路径不应有产出, got %v", *outputs)
	}
}
