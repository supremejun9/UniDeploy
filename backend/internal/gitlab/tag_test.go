package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateTagPostsRepositoryTagsEndpoint(t *testing.T) {
	var gotPath, gotToken string
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotToken = r.Header.Get("PRIVATE-TOKEN")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"name":"release-prod-v1.2.3"}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "glpat-test-token", WithRetries(1))
	err := c.CreateTag(context.Background(), "team/order-service", "release-prod-v1.2.3", "main", "Auto archive release")
	if err != nil {
		t.Fatalf("CreateTag failed: %v", err)
	}
	if gotPath != "/api/v4/projects/team%2Forder-service/repository/tags" {
		t.Fatalf("unexpected GitLab tag endpoint path: %s", gotPath)
	}
	if gotToken != "glpat-test-token" {
		t.Fatalf("expected PRIVATE-TOKEN header, got %q", gotToken)
	}
	if gotBody["tag_name"] != "release-prod-v1.2.3" || gotBody["ref"] != "main" || gotBody["message"] != "Auto archive release" {
		t.Fatalf("unexpected CreateTag payload: %+v", gotBody)
	}
}
