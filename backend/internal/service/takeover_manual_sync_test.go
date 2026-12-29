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

func TestSelectBatchSyncItems(t *testing.T) {
	items := []model.TakeoverItem{
		{ID: "i1", AppName: "app-pending", Status: model.TakeoverStatusSuccess, ApplicationID: "a1", ArgoCDAppName: "app-pending-uat", SyncStatus: model.TakeoverSyncPending},
		{ID: "i2", AppName: "app-failed", Status: model.TakeoverStatusSuccess, ApplicationID: "a2", ArgoCDAppName: "app-failed-uat", SyncStatus: model.TakeoverSyncFailed},
		{ID: "i3", AppName: "app-synced", Status: model.TakeoverStatusSuccess, ApplicationID: "a3", ArgoCDAppName: "app-synced-uat", SyncStatus: model.TakeoverSyncDone},
		{ID: "i4", AppName: "app-running", Status: model.TakeoverStatusSuccess, ApplicationID: "a4", ArgoCDAppName: "app-running-uat", SyncStatus: model.TakeoverSyncRunning},
		{ID: "i5", AppName: "app-unreg", Status: model.TakeoverStatusSuccess, ApplicationID: "", ArgoCDAppName: "app-unreg-uat", SyncStatus: model.TakeoverSyncPending},
	}

	// 空 itemIDs 默认选中全部可同步项（pending + failed）
	all, fails := selectBatchSyncItems(items, nil)
	if len(all) != 2 || len(fails) != 0 {
		t.Fatalf("empty selection: got %d candidates, %d failures; want 2, 0", len(all), len(fails))
	}
	if all[0].ID != "i1" || all[1].ID != "i2" {
		t.Fatalf("unexpected candidates order: %+v", all)
	}

	// 指定 itemIDs 时去重、跳过不可同步项并收集失败原因
	picked, fails := selectBatchSyncItems(items, []string{"i1", "i1", "i3", "i4", "missing-id"})
	if len(picked) != 1 || picked[0].ID != "i1" {
		t.Fatalf("picked = %+v, want [i1]", picked)
	}
	if len(fails) != 3 {
		t.Fatalf("failures = %+v, want 3 (i3 synced, i4 running, missing-id)", fails)
	}
}

func TestApplySubsequentChangeFlags(t *testing.T) {
	items := []model.TakeoverItem{
		{ID: "i1", ApplicationID: "app-1", Status: model.TakeoverStatusSuccess, GitCommitSHA: "sha-takeover-1"},
		{ID: "i2", ApplicationID: "app-2", Status: model.TakeoverStatusSuccess, GitCommitSHA: "sha-takeover-2"},
		{ID: "i3", ApplicationID: "app-3", Status: model.TakeoverStatusSuccess, GitCommitSHA: "sha-takeover-3"},
	}
	bindings := []model.ApplicationGitOpsBinding{
		{ApplicationID: "app-1", EnvironmentID: "env-uat", LastSyncedCommitSHA: "sha-config-edit"},
		{ApplicationID: "app-2", EnvironmentID: "env-uat", LastSyncedCommitSHA: "sha-takeover-2"},
		{ApplicationID: "app-3", EnvironmentID: "env-prod", LastSyncedCommitSHA: "sha-other-env"},
	}
	applySubsequentChangeFlags("env-uat", items, bindings)
	if !items[0].HasSubsequentChanges {
		t.Fatalf("app-1 expected HasSubsequentChanges=true when binding commit differs")
	}
	if items[1].HasSubsequentChanges {
		t.Fatalf("app-2 expected HasSubsequentChanges=false when binding commit matches takeover commit")
	}
	if items[2].HasSubsequentChanges {
		t.Fatalf("app-3 expected HasSubsequentChanges=false when only other env differs")
	}
}
