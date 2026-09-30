package service

import (
	"context"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
)

func TestTakeoverRejectsLegacyAutomaticOptions(t *testing.T) {
	svc := &TakeoverService{}
	for _, options := range []ExecuteOptions{{AutoSync: true}, {CreateMR: true}} {
		_, err := svc.Execute(context.Background(), ExecuteRequest{Options: options}, "admin")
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
		{"legacy success already synced", []model.TakeoverItem{success("")}, "synced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := takeoverTaskSyncStatus(tc.items); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestApplicationOperationStart(t *testing.T) {
	app := map[string]any{"status": map[string]any{"operationState": map[string]any{"startedAt": "2026-09-24T10:00:00Z"}}}
	if got := applicationOperationStart(app); got != "2026-09-24T10:00:00Z" {
		t.Fatalf("operation start = %q", got)
	}
	if got := applicationOperationStart(map[string]any{}); got != "" {
		t.Fatalf("missing operation start = %q", got)
	}
}
