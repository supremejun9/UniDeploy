package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 触发失败场景验收：Jenkins 返回明确原因时，触发接口与日志接口都能给出
// 脱敏后的结构化原因，失败记录落库后刷新/重启仍可回看。
func TestPipelineTriggerFailureDiagnostic(t *testing.T) {
	failHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/job/fail-job/build") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message": "This job requires a parameterized build (password=hunter2 token=abc123xyz)"}`))
			return
		}
		http.NotFound(w, r)
	})
	server := newPipelineTestServer(t, failHandler)
	appID, _ := createAppAndEnv(t, server, "pipeline-fail", "staging-fail", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "fail-job",
		"jenkins_params":   map[string]string{},
		"auto_trigger":     false,
	})

	var runID string

	t.Run("触发失败响应携带原因与追踪编号", func(t *testing.T) {
		w := doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, nil)
		env := requireEnvelope(t, w, http.StatusServiceUnavailable, 50301)
		var data struct {
			RunID         string `json:"run_id"`
			RequestID     string `json:"request_id"`
			FailureDetail struct {
				Stage          string `json:"stage"`
				Category       string `json:"category"`
				Summary        string `json:"summary"`
				Evidence       string `json:"evidence"`
				Suggestion     string `json:"suggestion"`
				UpstreamStatus int    `json:"upstream_status"`
				Method         string `json:"method"`
				Path           string `json:"path"`
				RequestID      string `json:"request_id"`
				Source         string `json:"source"`
			} `json:"failure_detail"`
		}
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatalf("解析失败响应 data: %v（%s）", err, string(env.Data))
		}
		runID = data.RunID
		if runID == "" {
			t.Fatal("失败响应应携带 run_id，前端凭此打开失败记录")
		}
		if data.RequestID == "" {
			t.Fatal("失败响应应携带 request_id")
		}
		detail := data.FailureDetail
		if detail.Category != "params" || detail.Source != "jenkins" || detail.UpstreamStatus != 400 {
			t.Fatalf("失败详情不正确: %+v", detail)
		}
		if !strings.Contains(detail.Evidence, "This job requires a parameterized build") {
			t.Fatalf("Evidence 应保留 Jenkins 原文: %q", detail.Evidence)
		}
		if !strings.HasPrefix(detail.Path, "/job/fail-job/") || detail.Method != "POST" {
			t.Fatalf("应保留请求方法与路径: %s %s", detail.Method, detail.Path)
		}
		raw := w.Body.String()
		for _, secret := range []string{"hunter2", "abc123xyz"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("响应泄露敏感值 %q: %s", secret, raw)
			}
		}
	})

	t.Run("失败记录落库且日志接口返回诊断行", func(t *testing.T) {
		if runID == "" {
			t.Skip("前置用例未取得 run_id")
		}
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+runID+"/logs?since=0", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Lines       []string `json:"lines"`
			Diagnostics []string `json:"diagnostics"`
			Status      string   `json:"status"`
			Finished    bool     `json:"finished"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析日志结果: %v", err)
		}
		if result.Status != "failed" || !result.Finished {
			t.Fatalf("记录应为 failed 终态: %s %v", result.Status, result.Finished)
		}
		joined := strings.Join(result.Diagnostics, "\n")
		if joined == "" {
			t.Fatal("无构建号的失败记录应返回诊断行")
		}
		for _, want := range []string{"[失败原因]", "[失败阶段]", "[原因来源] Jenkins 原文", "run_id="} {
			if !strings.Contains(joined, want) {
				t.Fatalf("诊断行缺少 %q：\n%s", want, joined)
			}
		}
		if strings.Contains(joined, "hunter2") {
			t.Fatalf("诊断行泄露敏感值: %s", joined)
		}
		if len(result.Lines) != 0 {
			t.Fatalf("无构建号时不应有引擎日志行: %v", result.Lines)
		}
	})

	t.Run("状态接口返回落库的失败详情", func(t *testing.T) {
		if runID == "" {
			t.Skip("前置用例未取得 run_id")
		}
		run := getRunStatus(t, server, runID)
		if run["status"] != "failed" {
			t.Fatalf("状态应为 failed，实际 %v", run["status"])
		}
		raw, _ := json.Marshal(run["failure_detail"])
		var detail struct {
			Source   string `json:"source"`
			Category string `json:"category"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil || detail.Source != "jenkins" {
			t.Fatalf("失败详情应随记录持久化: %s（%v）", raw, err)
		}
	})
}

func TestPipelineCredentialFailureKeepsSession(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := newPipelineTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			appID, _ := createAppAndEnv(t, server, "cred-"+strings.ToLower(http.StatusText(status)), "cred-env-"+strings.ToLower(http.StatusText(status)), "http://argocd-unused")
			pipelineID := createPipelineForApp(t, server, appID, map[string]any{"jenkins_job_name": "fail-job", "jenkins_params": map[string]string{}, "auto_trigger": false})
			result := doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, nil)
			env := requireEnvelope(t, result, http.StatusBadRequest, 40001)
			var data struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal(env.Data, &data); err != nil || data.RunID == "" {
				t.Fatalf("missing failure record: %s", env.Data)
			}
			requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+data.RunID+"/logs", developerTok, nil), http.StatusOK, 0)
		})
	}
}
