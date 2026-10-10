package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestListNamespaces(t *testing.T) {
	for _, forbidden := range []bool{false, true} {
		t.Run(fmt.Sprint(forbidden), func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != "GET" || r.URL.Path != "/api/v1/namespaces" || r.URL.Query().Get("limit") != "500" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if forbidden {
					w.WriteHeader(403)
					return
				}
				items := []any{
					map[string]any{"metadata": map[string]any{"name": "kr-local"}, "status": map[string]any{"phase": "Active"}},
					map[string]any{"metadata": map[string]any{"name": "deleting", "deletionTimestamp": "2026-10-10T00:00:00Z"}, "status": map[string]any{"phase": "Active"}},
					map[string]any{"metadata": map[string]any{"name": "terminating"}, "status": map[string]any{"phase": "Terminating"}},
				}
				metadata := map[string]any{"continue": "next"}
				if r.URL.Query().Get("continue") == "next" {
					metadata = map[string]any{}
					items = []any{map[string]any{"metadata": map[string]any{"name": "default"}, "status": map[string]any{"phase": "Active"}}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NamespaceList", "metadata": metadata, "items": items})
			}))
			defer srv.Close()
			config := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: %s\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user: {}\n", srv.URL)
			names, err := ListNamespaces(context.Background(), []byte(config))
			if forbidden {
				if err == nil {
					t.Fatal("RBAC failure must not become an empty success")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(names, []string{"default", "kr-local"}) || requests != 2 {
				t.Fatalf("names=%v err=%v requests=%d", names, err, requests)
			}
		})
	}
}
