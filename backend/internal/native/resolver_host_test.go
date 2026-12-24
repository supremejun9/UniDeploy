package native

import (
	"context"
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
