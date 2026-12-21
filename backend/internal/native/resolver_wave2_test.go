package native

import (
	"context"
	"errors"
	"fmt"
	"testing"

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
