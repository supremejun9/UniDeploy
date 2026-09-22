package jenkins

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStageAPI(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "user" || token != "test-token" {
			t.Error("missing authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/team/job/build/8/wfapi/describe":
			w.Write([]byte(`{"stages":[{"id":"5","name":"Build","status":"SUCCESS","durationMillis":100},{"id":"8","name":"Test","status":"FAILED"}]}`))
		case "/job/team/job/build/8/execution/node/8/wfapi/describe":
			w.Write([]byte(`{"stageFlowNodes":[{"id":"9","name":"Shell","_links":{"log":{"href":"https://must-not-follow.invalid/log"}}},{"id":"10","name":"Test","_links":{"log":{"href":"/log"}}}]}`))
		case "/job/team/job/build/8/execution/node/9/wfapi/log":
			w.Write([]byte(`{"text":"<span class=\"timestamp\"><b>10:29:00</b> </span><span style=\"display: none\">[2026-09-20T02:29:00Z]</span>compile ok","hasMore":false}`))
		case "/job/team/job/build/8/execution/node/10/wfapi/log":
			w.Write([]byte(`{"text":"test failed","hasMore":true}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewClient(server.URL, "user", "test-token")
	stages, err := client.GetBuildStages(context.Background(), "team/build", 8)
	if err != nil || len(stages) != 2 || stages[1].Status != "FAILED" {
		t.Fatalf("stages=%+v error=%v", stages, err)
	}
	log, err := client.GetStageLog(context.Background(), "team/build", 8, "8")
	if err != nil || !log.HasMore || log.Text != "[Shell]\n10:29:00 compile ok\n[Test]\ntest failed\n" {
		t.Fatalf("log=%+v error=%v", log, err)
	}
	if _, err := client.GetStageLog(context.Background(), "team/build", 8, "../bad"); err == nil {
		t.Fatal("invalid node accepted")
	}
}

func TestStageAPIUnavailable(t *testing.T) {
	for _, code := range []int{401, 403, 404} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
		client := NewClient(server.URL, "user", "token")
		_, err := client.GetBuildStages(context.Background(), "job", 1)
		expected := ErrUnauthorized
		if code == 404 {
			expected = ErrBuildNotFound
		}
		if !errors.Is(err, expected) {
			t.Errorf("code %d: %v", code, err)
		}
		if err != nil && strings.Contains(err.Error(), "token") {
			t.Error("credential leaked")
		}
		server.Close()
	}
}
