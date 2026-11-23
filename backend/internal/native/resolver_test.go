package native

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/unideploy/unideploy/internal/model"
)

func TestLocatorRoundTrip(t *testing.T) {
	if got := Locator("", "build-1"); got != "build-1" {
		t.Fatalf("默认集群引用应为纯 Job 名: %s", got)
	}
	envID := "00000000-0000-0000-0000-00000000e001"
	loc := Locator(envID, "build-1")
	if !strings.HasPrefix(loc, envID+"/") {
		t.Fatalf("环境引用应带前缀: %s", loc)
	}
	if e, job := SplitLocator(loc); e != envID || job != "build-1" {
		t.Fatalf("解析回退失败: %q %q", e, job)
	}
	if e, job := SplitLocator("legacy-job"); e != "" || job != "legacy-job" {
		t.Fatalf("历史纯引用应落默认集群: %q %q", e, job)
	}
}

type mapEnvSource map[string]*model.Environment

func (m mapEnvSource) FindByID(_ context.Context, id string) (*model.Environment, error) {
	if e, ok := m[id]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("环境不存在: %s", id)
}

func TestResolverClientForEnvID(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()
	kube := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: %s, insecure-skip-tls-verify: true}}]\ncontexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: tok}}]\n", srv.URL)
	envs := mapEnvSource{
		"env-a": {ID: "env-a", Name: "uat", K8sKubeconfig: kube},
		"env-b": {ID: "env-b", Name: "broken", K8sKubeconfig: " "},
	}
	def := NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset())
	r := NewResolver(def, envs)

	if got, err := r.ClientForEnvID(context.Background(), ""); err != nil || got != def {
		t.Fatalf("空环境应回默认集群: %v %v", got, err)
	}
	c1, err := r.ClientForEnvID(context.Background(), "env-a")
	if err != nil || c1 == def {
		t.Fatalf("环境集群客户端构造失败: %v", err)
	}
	if c1.Namespace() != "unideploy-builds" {
		t.Fatalf("环境客户端命名空间应与默认一致: %s", c1.Namespace())
	}
	if _, err := c1.Clientset(); err != nil {
		t.Fatalf("kubeconfig 解析失败: %v", err)
	}
	c2, _ := r.ClientForEnvID(context.Background(), "env-a")
	if c1 != c2 {
		t.Fatal("同环境应复用缓存客户端")
	}
	if _, err := r.ClientForEnvID(context.Background(), "env-x"); err == nil || !strings.Contains(err.Error(), "环境凭证不存在") {
		t.Fatalf("环境缺失应报可行动错误: %v", err)
	}
	if _, err := r.ClientForEnvID(context.Background(), "env-b"); err == nil || !strings.Contains(err.Error(), "kubeconfig") {
		t.Fatalf("空 kubeconfig 应报错: %v", err)
	}

	// locator 解析：带前缀走环境、纯名走默认
	if got, job, err := r.Client(context.Background(), Locator("env-a", "j1")); err != nil || got != c1 || job != "j1" {
		t.Fatalf("前缀引用解析失败: %v %v", err, job)
	}
	if got, job, err := r.Client(context.Background(), "legacy"); err != nil || got != def || job != "legacy" {
		t.Fatalf("纯引用解析失败: %v %v", err, job)
	}
}

// 环境 kubeconfig 轮换后无需重启：下一次解析即按新凭证重建客户端
func TestResolverRebuildsClientAfterKubeconfigRotation(t *testing.T) {
	kubeWith := func(token string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters: [{name: c, cluster: {server: https://127.0.0.1:6443, insecure-skip-tls-verify: true}}]\ncontexts: [{name: x, context: {cluster: c, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: %s}}]\n", token)
	}
	env := &model.Environment{ID: "env-a", Name: "uat", K8sKubeconfig: kubeWith("old")}
	envs := mapEnvSource{"env-a": env}
	r := NewResolver(NewClientWithClientset("unideploy-builds", fake.NewSimpleClientset()), envs)

	c1, err := r.ClientForEnvID(context.Background(), "env-a")
	if err != nil {
		t.Fatalf("首次解析失败: %v", err)
	}
	env.K8sKubeconfig = kubeWith("new")
	c2, err := r.ClientForEnvID(context.Background(), "env-a")
	if err != nil {
		t.Fatalf("轮换后解析失败: %v", err)
	}
	if c1 == c2 {
		t.Fatal("kubeconfig 轮换后应重建客户端，而不是复用旧凭证")
	}
	if c3, _ := r.ClientForEnvID(context.Background(), "env-a"); c3 != c2 {
		t.Fatal("凭证未变时应复用轮换后的客户端")
	}

	delete(envs, "env-a")
	if _, err := r.ClientForEnvID(context.Background(), "env-a"); err == nil {
		t.Fatal("环境删除后不应继续返回缓存客户端")
	}
}
