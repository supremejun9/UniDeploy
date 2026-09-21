package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/unideploy/unideploy/internal/registry"
)

func TestApplicationRegistryPreservesProjectAndCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2.0/projects/dist/repositories/office-bpm/artifacts" {
			t.Errorf("wrong repository: %s", r.URL.Path)
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "robot" || password != "test-secret" {
			t.Error("missing registry authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"tags":[{"name":"RC_260916_01-33"}]}]`))
	}))
	defer server.Close()
	endpoint, err := applicationRegistryURL(server.URL+"/dist", server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	client, prefix, err := registry.ClientForCredential(registry.CredentialParams{
		Type: "harbor", RegistryURL: endpoint, Username: "robot", Secret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	tags, err := client.ListTags(context.Background(), registry.JoinRepo(prefix, "office-bpm"), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || tags[0].Tag != "RC_260916_01-33" {
		t.Fatalf("unexpected tags: %+v", tags)
	}
}

func TestApplicationRegistryRejectsDifferentCredentialHost(t *testing.T) {
	if _, err := applicationRegistryURL("https://other.example/dist", "https://harbor.example"); err == nil {
		t.Fatal("must not send saved credentials to a different host")
	}
}

func TestApplicationRegistryFallback(t *testing.T) {
	for _, tc := range []struct{ app, credential, want string }{
		{"", "https://harbor.example/team", "https://harbor.example/team"},
		{"https://harbor.example/dist", "", "https://harbor.example/dist"},
	} {
		got, err := applicationRegistryURL(tc.app, tc.credential)
		if err != nil || got != tc.want {
			t.Fatalf("got %q, %v; want %q", got, err, tc.want)
		}
	}
}
