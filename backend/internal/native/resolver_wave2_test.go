package native

import (
	"context"
	"errors"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/unideploy/unideploy/internal/model"
)

type toggleErrEnvSource struct {
	env *model.Environment
	err error
}

func (s *toggleErrEnvSource) FindByID(_ context.Context, id string) (*model.Environment, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.env != nil && s.env.ID == id {
		return s.env, nil
	}
	return nil, fmt.Errorf("not found: %s", id)
}

// P0-6: 单次查询超时或取消不得驱逐已缓存的健康构建集群客户端
func TestResolverDoesNotEvictCacheOnContextCancelOrTimeout(t *testing.T) {
	kube := "apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: https://127.0.0.1:6443, insecure-skip-tls-verify: true}}]\ncontexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: tok}}]\n"
	src := &toggleErrEnvSource{
		env: &model.Environment{ID: "env-a", Name: "uat", K8sKubeconfig: kube},
	}
	r := NewResolver(NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset()), src)

	c1, err := r.ClientForEnvID(context.Background(), "env-a")
	if err != nil {
		t.Fatalf("首次解析失败: %v", err)
	}

	for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
		src.err = fmt.Errorf("db query: %w", ctxErr)
		if _, err := r.ClientForEnvID(context.Background(), "env-a"); !errors.Is(err, ctxErr) {
			t.Fatalf("期望返回 %v，实际 %v", ctxErr, err)
		}
		// 缓存中仍应保留该环境客户端，未被误驱逐
		r.mu.Lock()
		_, exists := r.clients["env-a"]
		r.mu.Unlock()
		if !exists {
			t.Fatalf("遇到 %v 时不应驱逐健康缓存客户端", ctxErr)
		}
	}

	// 恢复正常后仍复用同一客户端实例
	src.err = nil
	c2, err := r.ClientForEnvID(context.Background(), "env-a")
	if err != nil {
		t.Fatalf("恢复后解析失败: %v", err)
	}
	if c1 != c2 {
		t.Fatal("瞬时取消/超时后恢复应继续复用原缓存客户端")
	}
}

func TestResolverBuildkitOptionsGlobalFallbackAndOfflinePullPolicy(t *testing.T) {
	src := &toggleErrEnvSource{
		env: &model.Environment{
			ID:           "env-job-default",
			Name:         "dev",
			BuildkitMode: "job",
		},
	}
	r := NewResolver(NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset()), src)
	r.SetDefaultBuildkitOptions("daemon", "tcp://global-buildkitd:1234")

	// 1) 未绑定环境（envID=""）回退全局配置
	mode, addr := r.ResolveBuildkitOptions(context.Background(), "")
	if mode != "daemon" || addr != "tcp://global-buildkitd:1234" {
		t.Fatalf("未绑定环境应回退平台全局配置，实际 mode=%q addr=%q", mode, addr)
	}

	// 2) 环境为默认 job 且无独立 daemon 地址时回退全局 daemon 池
	mode, addr = r.ResolveBuildkitOptions(context.Background(), "env-job-default")
	if mode != "daemon" || addr != "tcp://global-buildkitd:1234" {
		t.Fatalf("默认 job 环境无独立地址应回退全局 daemon 池，实际 mode=%q addr=%q", mode, addr)
	}

	// 3) 环境显式配置了独立 daemon 地址时优先采用环境级地址
	src.env = &model.Environment{
		ID:                 "env-custom",
		Name:               "uat",
		BuildkitMode:       "daemon",
		BuildkitDaemonAddr: "tcp://uat-buildkitd:1234",
	}
	mode, addr = r.ResolveBuildkitOptions(context.Background(), "env-custom")
	if mode != "daemon" || addr != "tcp://uat-buildkitd:1234" {
		t.Fatalf("环境显式配置应优先，实际 mode=%q addr=%q", mode, addr)
	}

	// 4) BuildJobSpec 离线集群防护：Init 与主容器显式声明 PullIfNotPresent
	job, err := BuildJobSpec(BuildInput{
		JobName:            "build-offline-1",
		RunID:              "run-1",
		PipelineID:         "pipe-1",
		GitSecretName:      "git-sec",
		RegistrySecretName: "reg-sec",
		ImageRef:           "harbor.local/team/app:v1",
		DockerfilePath:     "/Dockerfile",
	})
	if err != nil {
		t.Fatalf("BuildJobSpec 失败: %v", err)
	}
	if job.Spec.Template.Spec.InitContainers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatalf("InitContainer ImagePullPolicy 应为 PullIfNotPresent")
	}
	if job.Spec.Template.Spec.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatalf("主容器 ImagePullPolicy 应为 PullIfNotPresent")
	}
}
