package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// P2-11: pipeline_approval 审计优先取 :nodeRunId 作为 ResourceID，而非 :id（runID）
func TestAuditPipelineApprovalUsesNodeRunID(t *testing.T) {
	repo := newFakeAuditRepo()
	r := newAuditTestRouter(repo, http.MethodPost, "/api/v1/pipeline-runs/:id/nodes/:nodeRunId/approval/approve")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/pipeline-runs/run-111/nodes/node-run-222/approval/approve", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	entry := repo.waitEntry(t)
	if entry.ResourceType != "pipeline_approval" {
		t.Fatalf("ResourceType = %q, want pipeline_approval", entry.ResourceType)
	}
	if entry.ResourceID != "node-run-222" {
		t.Fatalf("ResourceID = %q, want node-run-222（而非 run-111）", entry.ResourceID)
	}
}
