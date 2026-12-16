package service

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestTakeoverRejectsLegacyAutomaticOptions(t *testing.T) {
	svc := &TakeoverService{}
	for _, options := range []ExecuteOptions{{AutoSync: true}, {CreateMR: true}} {
		_, err := svc.Execute(context.Background(), ExecuteRequest{Options: options}, "admin", model.RoleAdmin)
		if err == nil {
			t.Fatalf("legacy option must be rejected: %+v", options)
		}
	}
}

func TestTakeoverTaskSyncStatus(t *testing.T) {
	success := func(status string) model.TakeoverItem {
		return model.TakeoverItem{Status: model.TakeoverStatusSuccess, SyncStatus: status}
	}
	for _, tc := range []struct {
		name  string
		items []model.TakeoverItem
		want  string
	}{
		{"no completed items", []model.TakeoverItem{{Status: model.TakeoverStatusFailed}}, ""},
		{"new takeover", []model.TakeoverItem{success("pending")}, "pending"},
		{"manual sync in progress", []model.TakeoverItem{success("syncing")}, "syncing"},
		{"failed sync remains taken over", []model.TakeoverItem{success("failed")}, "pending"},
		{"all synced", []model.TakeoverItem{success("synced")}, "synced"},
		{"mixed batch remains pending", []model.TakeoverItem{success("synced"), success("pending")}, "pending"},
		{"legacy success without evidence", []model.TakeoverItem{success("synced"), success("")}, ""},
		{"active sync wins over queued items", []model.TakeoverItem{success("pending"), success("syncing")}, "syncing"},
		{"unknown wins over active sync", []model.TakeoverItem{success("syncing"), success("unknown")}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := takeoverTaskSyncStatus(tc.items); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTakeoverSyncMatchesRequest(t *testing.T) {
	for _, tc := range []struct{ id, phase, want string }{
		{"older", "Succeeded", ""}, {"", "Succeeded", ""}, {"new", "Running", ""},
		{"new", "Succeeded", model.TakeoverSyncDone}, {"new", "Failed", model.TakeoverSyncFailed},
		{"new", "Error", model.TakeoverSyncFailed},
	} {
		state := map[string]any{
			"phase": tc.phase, "startedAt": "2026-09-24T10:00:00Z",
			"operation": map[string]any{"info": []any{map[string]any{"name": "unideploy.sync-request", "value": tc.id}}},
		}
		live := map[string]any{"status": map[string]any{"operationState": state, "sync": map[string]any{"status": "Synced"}}}
		if got, _, _ := takeoverSyncResult(live, "new"); got != tc.want {
			t.Errorf("id=%q phase=%q: got %q want %q", tc.id, tc.phase, got, tc.want)
		}
	}
}
