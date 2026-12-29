package handler

import (
	"encoding/json"
	"testing"

	"github.com/unideploy/unideploy/internal/takeover"
)

func TestTakeoverContractFieldsJSON(t *testing.T) {
	raw := `{
		"env_id": "env-1",
		"deployments": ["ns/app"],
		"options": {
			"overwrite": true,
			"target_containers": {"ns/app": "main"},
			"include_services": true,
			"include_ingresses": false
		}
	}`
	var req ExecuteRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("unmarshal ExecuteRequest: %v", err)
	}
	if req.Options.TargetContainers["ns/app"] != "main" {
		t.Fatalf("target_containers dropped: %+v", req.Options.TargetContainers)
	}
	if req.Options.IncludeServices == nil || !*req.Options.IncludeServices {
		t.Fatalf("include_services dropped: %+v", req.Options.IncludeServices)
	}
	if req.Options.IncludeIngresses == nil || *req.Options.IncludeIngresses {
		t.Fatalf("include_ingresses dropped: %+v", req.Options.IncludeIngresses)
	}

	item := takeover.PreviewItem{
		App:                   "app",
		Containers:            []string{"main", "sidecar"},
		PlaintextSensitiveEnv: []string{"main/DB_PASSWORD"},
	}
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal PreviewItem: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal PreviewItem map: %v", err)
	}
	if _, ok := m["containers"]; !ok {
		t.Fatalf("containers missing in PreviewItem JSON: %s", string(b))
	}
	if _, ok := m["plaintext_sensitive_env"]; !ok {
		t.Fatalf("plaintext_sensitive_env missing in PreviewItem JSON: %s", string(b))
	}
}
