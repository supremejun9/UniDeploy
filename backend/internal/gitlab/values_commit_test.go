package gitlab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValuesCommitPreservesContentAndVersion(t *testing.T) {
	content := "# preserve\napp:\n  name: office-bpm\n"
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" {
			t.Errorf("unexpected method %s", r.Method)
		}
		var payload struct {
			Branch  string              `json:"branch"`
			Actions []map[string]string `json:"actions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Branch != "master" || len(payload.Actions) != 1 {
			t.Fatalf("wrong payload %+v", payload)
		}
		a := payload.Actions[0]
		decoded, _ := base64.StdEncoding.DecodeString(a["content"])
		if a["last_commit_id"] != "old-sha" || a["file_path"] != "apps/office-bpm/values.yaml" || a["action"] != "update" || string(decoded) != content {
			t.Fatalf("wrong action %+v", a)
		}
		w.Write([]byte(`{"id":"new-sha"}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "token", WithRetries(1))
	sha, err := c.CommitFiles(context.Background(), "team/repo", "master", "update", []CommitAction{{Action: "update", FilePath: "apps/office-bpm/values.yaml", Content: content, LastCommitID: "old-sha"}})
	if err != nil || sha != "new-sha" || calls != 1 {
		t.Fatalf("sha=%s calls=%d err=%v", sha, calls, err)
	}
}
