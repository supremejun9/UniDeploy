package integration

import (
	"github.com/unideploy/unideploy/internal/model"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestPipelineStageEndpoints(t *testing.T) {
	var calls atomic.Int32
	var denied atomic.Bool
	server := newPipelineTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if denied.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/job/stage-job/7/wfapi/describe":
			w.Write([]byte(`{"stages":[{"id":"5","name":"Build","status":"FAILED","durationMillis":1200}]}`))
		case "/job/stage-job/7/execution/node/5/wfapi/describe":
			w.Write([]byte(`{"stageFlowNodes":[{"id":"6","name":"Shell","_links":{"log":{"href":"/log"}}}]}`))
		case "/job/stage-job/7/execution/node/6/wfapi/log":
			w.Write([]byte(`{"text":"compile failed","hasMore":false}`))
		default:
			t.Errorf("unexpected Jenkins request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	appID, _ := createAppAndEnv(t, server, "stage-app", "stage-env", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{"jenkins_job_name": "stage-job", "auto_trigger": false})
	run := model.PipelineRun{PipelineID: pipelineID, JenkinsBuildID: 7, Status: model.PipelineRunStatusFailed, TriggeredBy: "developer", Parameters: model.ParamMap{}}
	if err := testDB.Create(&run).Error; err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/pipeline-runs/" + run.ID
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages", developerTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages/5/log", developerTok, nil), http.StatusOK, 0)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages/99/log", developerTok, nil), http.StatusNotFound, 40401)
	before := calls.Load()
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages", "", nil), http.StatusUnauthorized, 40101)
	if calls.Load() != before {
		t.Fatal("unauthenticated request reached Jenkins")
	}
	denied.Store(true)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages", developerTok, nil), http.StatusBadRequest, 40001)
	requireEnvelope(t, doRequest(t, server, http.MethodGet, base+"/stages/5/log", developerTok, nil), http.StatusBadRequest, 40001)
}
