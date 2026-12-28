package native

import (
	"context"
	"strings"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"k8s.io/client-go/kubernetes/fake"
)

type stubEnvSource struct {
	envs map[string]*model.Environment
}

func (s *stubEnvSource) FindByID(ctx context.Context, id string) (*model.Environment, error) {
	env, ok := s.envs[id]
	if !ok {
		return nil, model.ErrEnvironmentNotFound
	}
	return env, nil
}

const sampleBuildClusterKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: test-build-cluster
  cluster:
    server: https://127.0.0.1:16443
contexts:
- name: test-build-cluster
  context:
    cluster: test-build-cluster
    user: builder
current-context: test-build-cluster
users:
- name: builder
  user:
    token: test-builder-token
`

func TestResolverHostEnvFallsBackToDefaultClient(t *testing.T) {
	defClient := NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset())
	hostEnv := &model.Environment{
		ID:      "env-host-1",
		Name:    "host-prod",
		EnvType: model.EnvTypeHost,
	}
	r := NewResolver(defClient, &stubEnvSource{
		envs: map[string]*model.Environment{hostEnv.ID: hostEnv},
	})

	got, err := r.ClientForEnvID(context.Background(), hostEnv.ID)
	if err != nil {
		t.Fatalf("Host environment without kubeconfig should fall back to default client, got error: %v", err)
	}
	if got != defClient {
		t.Fatalf("expected default build client, got %v", got)
	}
}

func TestResolverHostEnvRejectsInvalidBuildEnvID(t *testing.T) {
	defClient := NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset())
	badBuildID := "env-host-2"
	hostEnv1 := &model.Environment{
		ID:         "env-host-1",
		Name:       "host-prod",
		EnvType:    model.EnvTypeHost,
		BuildEnvID: &badBuildID,
	}
	hostEnv2 := &model.Environment{
		ID:      "env-host-2",
		Name:    "host-test",
		EnvType: model.EnvTypeHost,
	}
	r := NewResolver(defClient, &stubEnvSource{
		envs: map[string]*model.Environment{
			hostEnv1.ID: hostEnv1,
			hostEnv2.ID: hostEnv2,
		},
	})

	if _, err := r.ClientForEnvID(context.Background(), hostEnv1.ID); err == nil {
		t.Fatal("host environment referencing another host env as build_env_id must fail")
	}
}

func TestResolverGitOpsEnvBorrowsBuildCluster(t *testing.T) {
	defClient := NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset())
	testClusterID := "env-k8s-test"
	testEnv := &model.Environment{
		ID:            testClusterID,
		Name:          "test",
		EnvType:       model.EnvTypeGitOps,
		K8sKubeconfig: sampleBuildClusterKubeconfig,
	}
	// 生产 K8s 环境借用 test 集群作为构建池（自身无需拥有构建特权 Pod，甚至其最小权限 kubeconfig 无权建 Job）
	prodEnv := &model.Environment{
		ID:            "env-k8s-prod",
		Name:          "prod",
		EnvType:       model.EnvTypeGitOps,
		BuildEnvID:    &testClusterID,
		K8sKubeconfig: "", // 证明未读取 prod 自身 kubeconfig 构造构建客户端
	}
	r := NewResolver(defClient, &stubEnvSource{
		envs: map[string]*model.Environment{
			testEnv.ID: testEnv,
			prodEnv.ID: prodEnv,
		},
	})

	testClient, err := r.ClientForEnvID(context.Background(), testEnv.ID)
	if err != nil {
		t.Fatalf("resolve test cluster: %v", err)
	}
	prodBuildClient, err := r.ClientForEnvID(context.Background(), prodEnv.ID)
	if err != nil {
		t.Fatalf("prod gitops env borrowing test build cluster failed: %v", err)
	}
	if prodBuildClient != testClient {
		t.Fatalf("expected prod env to transparently reuse borrowed test cluster client")
	}

	// Locator 回查（轮询/日志）同样透明命中借用的构建集群
	locClient, jobName, err := r.Client(context.Background(), Locator(prodEnv.ID, "build-prod-123"))
	if err != nil || jobName != "build-prod-123" || locClient != testClient {
		t.Fatalf("Locator resolution mismatch: client=%v jobName=%q err=%v", locClient, jobName, err)
	}
}

func TestResolverRejectsBuildEnvCycleAndHostTargetForGitOps(t *testing.T) {
	defClient := NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset())
	idA, idB, idHost := "env-a", "env-b", "env-host"
	envA := &model.Environment{ID: idA, Name: "uat", EnvType: model.EnvTypeGitOps, BuildEnvID: &idB, K8sKubeconfig: sampleBuildClusterKubeconfig}
	envB := &model.Environment{ID: idB, Name: "prod", EnvType: model.EnvTypeGitOps, BuildEnvID: &idA, K8sKubeconfig: sampleBuildClusterKubeconfig}
	hostEnv := &model.Environment{ID: idHost, Name: "host-1", EnvType: model.EnvTypeHost}
	envToHost := &model.Environment{ID: "env-bad", Name: "bad-k8s", EnvType: model.EnvTypeGitOps, BuildEnvID: &idHost}

	r := NewResolver(defClient, &stubEnvSource{
		envs: map[string]*model.Environment{
			idA:          envA,
			idB:          envB,
			idHost:       hostEnv,
			envToHost.ID: envToHost,
		},
	})

	if _, err := r.ClientForEnvID(context.Background(), idA); err == nil || !strings.Contains(err.Error(), "循环依赖") {
		t.Fatalf("expected cycle detection error, got: %v", err)
	}
	if _, err := r.ClientForEnvID(context.Background(), envToHost.ID); err == nil {
		t.Fatal("gitops env referencing host env as build_env_id must fail")
	}
}
