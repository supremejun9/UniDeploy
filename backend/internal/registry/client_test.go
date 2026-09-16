package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSplitBaseAndPrefix(t *testing.T) {
	cases := []struct {
		in     string
		base   string
		prefix string
	}{
		{"", "", ""},
		{"https://harbor.example.com", "https://harbor.example.com", ""},
		{"https://harbor.example.com/team", "https://harbor.example.com", "team"},
		{"https://hub.docker.com/myuser/", "https://hub.docker.com", "myuser"},
	}
	for _, c := range cases {
		base, prefix := SplitBaseAndPrefix(c.in)
		if base != c.base || prefix != c.prefix {
			t.Fatalf("SplitBaseAndPrefix(%q) = (%q, %q)，期望 (%q, %q)", c.in, base, prefix, c.base, c.prefix)
		}
	}
}

func TestHarborClientListTags(t *testing.T) {
	pushTime := time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC)
	var gotAuth, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		switch {
		case r.Header.Get("Authorization") == "Basic dXNlcjpwYXNz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"size": 100, "tags": [{"name": "v1.2.3", "push_time": "` + pushTime.Format(time.RFC3339) + `"}]},
				{"size": 90, "tags": [{"name": "v1.2.2", "push_time": "` + pushTime.Add(-24*time.Hour).Format(time.RFC3339) + `"}]}
			]`))
		case r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	tags, err := client.ListTags(context.Background(), "team/user-service", 50)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if gotAuth != "Basic dXNlcjpwYXNz" {
		t.Fatalf("应携带 Basic 认证，实际 %q", gotAuth)
	}
	if !strings.HasSuffix(gotPath, "/api/v2.0/projects/team/repositories/user-service/artifacts") {
		t.Fatalf("harbor 路径不正确: %s", gotPath)
	}
	if len(tags) != 2 || tags[0].Tag != "v1.2.3" || tags[1].Tag != "v1.2.2" {
		t.Fatalf("tags 不符合预期: %+v", tags)
	}
	if tags[0].Size != 100 {
		t.Fatalf("size 不符合预期: %d", tags[0].Size)
	}
	if !tags[0].CreatedAt.Equal(pushTime) {
		t.Fatalf("时间不符合预期: %v", tags[0].CreatedAt)
	}

	noAuth := NewHarborClient(server.URL, "", "")
	if _, err := noAuth.ListTags(context.Background(), "team/user-service", 50); err != ErrUnauthorized {
		t.Fatalf("期望 ErrUnauthorized，实际 %v", err)
	}
}

func TestHarborClientRepositoryNotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("with_tag") != "true" {
			t.Fatalf("应携带 with_tag=true")
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewHarborClient(server.URL, "user", "pass")
	if _, err := client.ListTags(context.Background(), "team/missing", 50); err != ErrRepositoryNotFound {
		t.Fatalf("期望 ErrRepositoryNotFound，实际 %v", err)
	}
}

func TestDockerHubClientListTags(t *testing.T) {
	created := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	configDigest := "sha256:config"
	mux := http.NewServeMux()

	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") != "repository:library/nginx:pull" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"token": "dh-token"}`))
	})
	mux.HandleFunc("/v2/library/nginx/tags/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name": "library/nginx", "tags": ["latest", "v1.2.3", "v1.2.2"]}`))
	})
	mux.HandleFunc("/v2/library/nginx/manifests/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
		_, _ = w.Write([]byte(`{
			"config": {"digest": "` + configDigest + `", "size": 100},
			"layers": [{"size": 50}, {"size": 60}]
		}`))
	})
	mux.HandleFunc("/v2/library/nginx/blobs/"+configDigest, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"created": "` + created.Format(time.RFC3339) + `"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	client.username = ""
	client.token = ""
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	tags, err := dh.ListTags(context.Background(), "library/nginx", 2)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if len(tags) != 2 {
		t.Fatalf("应受 limit 限制为 2，实际 %d", len(tags))
	}
	for _, tag := range tags {
		if tag.Size != 210 {
			t.Fatalf("size 应为 100+50+60=210，实际 %d", tag.Size)
		}
		if !tag.CreatedAt.Equal(created) {
			t.Fatalf("created 不符合预期: %v", tag.CreatedAt)
		}
	}
}

func TestDockerHubClientNotFound(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token": "t"}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/missing/repo/tags/list" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := &DockerHubClient{http: server.Client()}
	dh := client.withEndpoints(server.URL, server.URL+"/token")
	if _, err := dh.ListTags(context.Background(), "missing/repo", 10); err != ErrRepositoryNotFound {
		t.Fatalf("期望 ErrRepositoryNotFound，实际 %v", err)
	}
}
