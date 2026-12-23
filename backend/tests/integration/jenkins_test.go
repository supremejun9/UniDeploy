package integration

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// newPipelineTestServer 构建指向 mock Jenkins 的测试服务器
func newPipelineTestServer(t *testing.T, jenkinsHandler http.Handler, opts ...testServerOption) *gin.Engine {
	t.Helper()
	jenkinsSrv := httptest.NewServer(jenkinsHandler)
	t.Cleanup(jenkinsSrv.Close)
	return newTestServer(t, append(opts, withJenkins(jenkinsSrv.URL))...)
}

// ---- mock Jenkins ----

type mockJenkinsBuild struct {
	building bool
	result   string
	log      strings.Builder
}

type mockJenkinsServer struct {
	mu     sync.Mutex
	builds map[int]*mockJenkinsBuild
	next   int
}

func newMockJenkinsServer() *mockJenkinsServer {
	return &mockJenkinsServer{builds: map[int]*mockJenkinsBuild{}, next: 0}
}

// handler 返回 mock Jenkins 的 HTTP Handler；jobName 可带参数化构建
func (m *mockJenkinsServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/job/integration-job/buildWithParameters", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Basic dXNlcjp0b2tlbg==" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.next++
		number := m.next
		build := &mockJenkinsBuild{building: true}
		build.log.WriteString("Started by user unideploy\n")
		build.log.WriteString("Building with BRANCH=" + r.FormValue("BRANCH") + "\n")
		m.builds[number] = build
		m.mu.Unlock()
		w.Header().Set("Location", fmt.Sprintf("/queue/item/%d/", number))
		w.WriteHeader(http.StatusCreated)
	})
	// 无参数构建（Jenkins 触发路径为 /build）
	mux.HandleFunc("/job/integration-job/build", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Basic dXNlcjp0b2tlbg==" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		m.mu.Lock()
		m.next++
		number := m.next
		build := &mockJenkinsBuild{building: true}
		build.log.WriteString("Started by user unideploy\n")
		m.builds[number] = build
		m.mu.Unlock()
		w.Header().Set("Location", fmt.Sprintf("/queue/item/%d/", number))
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/queue/item/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"executable": {"number": ` + strings.Split(strings.Trim(r.URL.Path, "/"), "/")[2] + `}}`))
	})
	// lastBuild：触发快返回后 refreshRun 无构建号时的兜底数据源（返回最新构建号，无构建时 404）
	mux.HandleFunc("/job/integration-job/lastBuild/api/json", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		next := m.next
		m.mu.Unlock()
		if next == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"number": ` + strconv.Itoa(next) + `, "building": true, "result": null}`))
	})
	mux.HandleFunc("/job/integration-job/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/job/integration-job/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		id, err := strconv.Atoi(parts[0])
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		m.mu.Lock()
		build, ok := m.builds[id]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch strings.Join(parts[1:], "/") {
		case "api/json":
			result := "null"
			if !build.building && build.result != "" {
				result = `"` + build.result + `"`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number": ` + strconv.Itoa(id) + `, "building": ` + strconv.FormatBool(build.building) + `, "result": ` + result + `}`))
		case "consoleText":
			m.mu.Lock()
			log := build.log.String()
			m.mu.Unlock()
			_, _ = w.Write([]byte(log))
		case "logText/progressiveText":
			m.mu.Lock()
			log := build.log.String()
			m.mu.Unlock()
			start := 0
			if v := r.URL.Query().Get("start"); v != "" {
				start, _ = strconv.Atoi(v)
			}
			if start > len(log) {
				start = len(log)
			}
			w.Header().Set("X-Text-Size", strconv.Itoa(len(log)))
			_, _ = w.Write([]byte(log[start:]))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return mux
}

// finish 将指定构建标记为终态并追加日志
func (m *mockJenkinsServer) finish(number int, result string, extraLog string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if build, ok := m.builds[number]; ok {
		build.building = false
		build.result = result
		build.log.WriteString(extraLog)
	}
}

// githubSignature 计算 GitHub X-Hub-Signature-256 签名
func githubSignature(secret string, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// rawJSONRequest 构造携带原始 JSON 字节的请求（不经过 json.Encoder 压缩，保证签名与字节一致）
func rawJSONRequest(t *testing.T, method, path string, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// ---- helpers ----

func createPipelineForApp(t *testing.T, server *gin.Engine, appID string, body map[string]any) string {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, body), http.StatusCreated, 0)
	var pipeline struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &pipeline); err != nil {
		t.Fatalf("解析流水线配置失败: %v", err)
	}
	return pipeline.ID
}

func getRunStatus(t *testing.T, server *gin.Engine, runID string) map[string]any {
	t.Helper()
	env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+runID+"/status", developerTok, nil), http.StatusOK, 0)
	var run map[string]any
	if err := json.Unmarshal(env.Data, &run); err != nil {
		t.Fatalf("解析运行状态失败: %v", err)
	}
	return run
}

// ---- tests ----

func TestPipelineConfigAndBuild(t *testing.T) {
	mock := newMockJenkinsServer()
	server := newPipelineTestServer(t, mock.handler())
	appID, _ := createAppAndEnv(t, server, "pipeline-svc", "staging-pipe", "http://argocd-unused")

	var pipelineID string

	t.Run("developer 不能配置流水线", func(t *testing.T) {
		requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", developerTok, map[string]any{
			"jenkins_job_name": "integration-job",
		}), http.StatusForbidden, 40301)
	})

	t.Run("为应用配置流水线", func(t *testing.T) {
		pipelineID = createPipelineForApp(t, server, appID, map[string]any{
			"jenkins_job_name": "integration-job",
			"jenkins_params":   map[string]string{"BRANCH": "main"},
			"auto_trigger":     false,
		})
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+appID+"/pipeline", developerTok, nil), http.StatusOK, 0)
		var pipeline struct {
			JenkinsJob    string            `json:"jenkins_job_name"`
			JenkinsParams map[string]string `json:"jenkins_params"`
		}
		_ = json.Unmarshal(env.Data, &pipeline)
		if pipeline.JenkinsJob != "integration-job" || pipeline.JenkinsParams["BRANCH"] != "main" {
			t.Fatalf("流水线配置不正确: %+v", pipeline)
		}
	})

	t.Run("重复提交更新配置", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications/"+appID+"/pipeline", adminTok, map[string]any{
			"jenkins_job_name": "integration-job",
			"jenkins_params":   map[string]string{"BRANCH": "develop"},
			"auto_trigger":     true,
		}), http.StatusOK, 0)
		var pipeline struct {
			ID          string `json:"id"`
			AutoTrigger bool   `json:"auto_trigger"`
		}
		_ = json.Unmarshal(env.Data, &pipeline)
		if pipeline.ID != pipelineID || !pipeline.AutoTrigger {
			t.Fatalf("更新配置不正确: id=%s auto=%v", pipeline.ID, pipeline.AutoTrigger)
		}
	})

	var runID string
	var buildID int

	t.Run("手动触发构建", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, map[string]any{
			"parameters": map[string]string{"BRANCH": "feature/login"},
		}), http.StatusCreated, 0)
		var run struct {
			ID             string            `json:"id"`
			Status         string            `json:"status"`
			JenkinsBuildID int               `json:"jenkins_build_id"`
			TriggeredBy    string            `json:"triggered_by"`
			Parameters     map[string]string `json:"parameters"`
		}
		if err := json.Unmarshal(env.Data, &run); err != nil {
			t.Fatalf("解析运行记录失败: %v", err)
		}
		runID = run.ID
		// 快返回（批次 3.3）：构建号由后台 ResolveQueue 异步回填，响应只保证 pending run；
		// 此处轮询等待回填，验证「最终构建号正确回填」
		deadline := time.Now()
		for {
			got := getRunStatus(t, server, runID)
			if v, _ := got["jenkins_build_id"].(float64); int(v) > 0 {
				buildID = int(v)
				break
			}
			if time.Since(deadline) > 10*time.Second {
				t.Fatalf("10 秒内未回填构建号: %v", got["jenkins_build_id"])
			}
			time.Sleep(100 * time.Millisecond)
		}
		if run.Status != "pending" {
			t.Fatalf("初始状态应为 pending，实际 %s", run.Status)
		}
		if run.TriggeredBy != "dev-user" {
			t.Fatalf("触发人应为 dev-user，实际 %s", run.TriggeredBy)
		}
		if run.Parameters["BRANCH"] != "feature/login" {
			t.Fatalf("参数覆盖不生效: %+v", run.Parameters)
		}
	})

	t.Run("状态实时更新为 running", func(t *testing.T) {
		run := getRunStatus(t, server, runID)
		if run["status"] != "running" {
			t.Fatalf("应刷新为 running，实际 %v", run["status"])
		}
	})

	t.Run("日志增量拉取", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+runID+"/logs?since=0", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Lines  []string `json:"lines"`
			Next   int      `json:"next"`
			Status string   `json:"status"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析日志失败: %v", err)
		}
		if len(result.Lines) != 2 || !strings.Contains(result.Lines[1], "BRANCH=feature/login") {
			t.Fatalf("日志内容不正确: %v", result.Lines)
		}
		// 从偏移继续拉取：无新增
		env2 := requireEnvelope(t, doRequest(t, server, http.MethodGet, fmt.Sprintf("/api/v1/pipeline-runs/%s/logs?since=%d", runID, result.Next), developerTok, nil), http.StatusOK, 0)
		var result2 struct {
			Lines []string `json:"lines"`
		}
		_ = json.Unmarshal(env2.Data, &result2)
		if len(result2.Lines) != 0 {
			t.Fatalf("无新增时不应返回行: %v", result2.Lines)
		}
		// 追加日志后可增量拉到
		mock.mu.Lock()
		mock.builds[buildID].log.WriteString("step 1 done\n")
		mock.mu.Unlock()
		env3 := requireEnvelope(t, doRequest(t, server, http.MethodGet, fmt.Sprintf("/api/v1/pipeline-runs/%s/logs?since=%d", runID, result.Next), developerTok, nil), http.StatusOK, 0)
		var result3 struct {
			Lines []string `json:"lines"`
		}
		_ = json.Unmarshal(env3.Data, &result3)
		if len(result3.Lines) != 1 || result3.Lines[0] != "step 1 done" {
			t.Fatalf("增量日志不正确: %v", result3.Lines)
		}
	})

	t.Run("构建成功终态与耗时", func(t *testing.T) {
		mock.finish(buildID, "SUCCESS", "Finished: SUCCESS\n")
		deadline := time.Now()
		var run map[string]any
		for {
			run = getRunStatus(t, server, runID)
			if run["status"] == "success" {
				break
			}
			if time.Since(deadline) > 30*time.Second {
				t.Fatalf("30 秒内未达到 success: %v", run["status"])
			}
			time.Sleep(300 * time.Millisecond)
		}
		if run["duration_seconds"] == nil {
			t.Fatal("终态应写入 duration_seconds")
		}
		// 终态后日志走快照
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs/"+runID+"/logs?since=0", developerTok, nil), http.StatusOK, 0)
		var logs struct {
			Finished bool `json:"finished"`
		}
		_ = json.Unmarshal(env.Data, &logs)
		if !logs.Finished {
			t.Fatal("终态后 logs.finished 应为 true")
		}
	})

	t.Run("构建历史列表", func(t *testing.T) {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?pipeline_id="+pipelineID+"&page=1&page_size=10", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Total int64 `json:"total"`
			Items []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if result.Total < 1 || result.Items[0].ID != runID {
			t.Fatalf("构建历史不正确: total=%d", result.Total)
		}
		// 聚合路由
		env2 := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?page=1&page_size=10", developerTok, nil), http.StatusOK, 0)
		var agg struct {
			Total int64 `json:"total"`
		}
		_ = json.Unmarshal(env2.Data, &agg)
		if agg.Total < 1 {
			t.Fatal("聚合路由应返回构建记录")
		}
	})
}

func TestJenkinsCallbackWebhook(t *testing.T) {
	mock := newMockJenkinsServer()
	const jenkinsToken = "it-jenkins-token"
	server := newPipelineTestServer(t, mock.handler(), withJenkinsToken(jenkinsToken))
	appID, _ := createAppAndEnv(t, server, "callback-svc", "staging-cb", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "integration-job",
	})

	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, nil), http.StatusCreated, 0)
	var run struct {
		ID             string `json:"id"`
		JenkinsBuildID int    `json:"jenkins_build_id"`
	}
	_ = json.Unmarshal(env.Data, &run)
	// 快返回（批次 3.3）：构建号后台异步回填，等回填后再用真实构建号构造回调
	deadline := time.Now()
	for run.JenkinsBuildID == 0 {
		if time.Since(deadline) > 10*time.Second {
			t.Fatalf("10 秒内未回填构建号")
		}
		time.Sleep(100 * time.Millisecond)
		got := getRunStatus(t, server, run.ID)
		v, _ := got["jenkins_build_id"].(float64)
		run.JenkinsBuildID = int(v)
	}
	jenkinsNotify := func(t *testing.T, payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/jenkins", payload, "")
		req.Header.Set("X-UniDeploy-Token", jenkinsToken)
		return doRawRequest(t, server, req)
	}

	t.Run("缺少令牌返回 401", func(t *testing.T) {
		w := doRawRequest(t, server, httptestRequest(t, http.MethodPost, "/api/v1/webhooks/jenkins", map[string]any{
			"job":   map[string]any{"name": "integration-job"},
			"build": map[string]any{"number": 1, "phase": "STARTED"},
		}, ""))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("期望 401，实际 %d", w.Code)
		}
	})

	t.Run("令牌错误返回 401", func(t *testing.T) {
		req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/jenkins", map[string]any{
			"job":   map[string]any{"name": "integration-job"},
			"build": map[string]any{"number": 1, "phase": "STARTED"},
		}, "")
		req.Header.Set("X-UniDeploy-Token", "wrong-token")
		if w := doRawRequest(t, server, req); w.Code != http.StatusUnauthorized {
			t.Fatalf("期望 401，实际 %d", w.Code)
		}
	})

	t.Run("非法 Payload 返回 400", func(t *testing.T) {
		w := jenkinsNotify(t, map[string]any{"foo": 1})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("期望 400，实际 %d", w.Code)
		}
	})

	t.Run("STARTED 置为 running", func(t *testing.T) {
		w := jenkinsNotify(t, map[string]any{
			"job":   map[string]any{"name": "integration-job"},
			"build": map[string]any{"number": run.JenkinsBuildID, "phase": "STARTED", "status": ""},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d", w.Code)
		}
		got := getRunStatus(t, server, run.ID)
		if got["status"] != "running" {
			t.Fatalf("回调 STARTED 后应为 running，实际 %v", got["status"])
		}
	})

	t.Run("COMPLETED FAILURE 置为 failed", func(t *testing.T) {
		w := jenkinsNotify(t, map[string]any{
			"job":   map[string]any{"name": "integration-job"},
			"build": map[string]any{"number": run.JenkinsBuildID, "phase": "COMPLETED", "status": "FAILURE"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d", w.Code)
		}
		got := getRunStatus(t, server, run.ID)
		if got["status"] != "failed" {
			t.Fatalf("回调 FAILURE 后应为 failed，实际 %v", got["status"])
		}
	})
}

func TestGitWebhookAutoTrigger(t *testing.T) {
	mock := newMockJenkinsServer()
	server := newPipelineTestServer(t, mock.handler(), withGitSecret("git-secret"))
	appID, _ := createAppAndEnv(t, server, "auto-svc", "staging-git", "http://argocd-unused")
	createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "integration-job",
		"auto_trigger":     true,
	})

	payload := `{"ref": "refs/heads/feature/login", "after": "abc123", "deleted": false, "repository": {"clone_url": "https://git.example.com/team/auto-svc.git"}}`
	signature := githubSignature("git-secret", payload)

	t.Run("错误签名返回 401", func(t *testing.T) {
		req := rawJSONRequest(t, http.MethodPost, "/api/v1/webhooks/git", payload)
		req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("期望 401，实际 %d", w.Code)
		}
	})

	t.Run("GitHub push 自动触发构建", func(t *testing.T) {
		req := rawJSONRequest(t, http.MethodPost, "/api/v1/webhooks/git", payload)
		req.Header.Set("X-Hub-Signature-256", signature)
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d，响应 %s", w.Code, w.Body.String())
		}
		var resp struct {
			Data struct {
				Triggered int `json:"triggered"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Data.Triggered != 1 {
			t.Fatalf("应触发 1 次构建，实际 %d", resp.Data.Triggered)
		}
		// 运行记录：triggered_by=webhook，参数带 GIT_BRANCH
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/pipeline-runs?page=1&page_size=10", developerTok, nil), http.StatusOK, 0)
		var result struct {
			Items []struct {
				TriggeredBy    string            `json:"triggered_by"`
				Status         string            `json:"status"`
				Parameters     map[string]string `json:"parameters"`
				JenkinsBuildID int               `json:"jenkins_build_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &result); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(result.Items) == 0 {
			t.Fatal("应有构建记录")
		}
		// 列表包含其他测试插入的记录，按 triggered_by=webhook 过滤本测试的记录
		var first *struct {
			TriggeredBy    string            `json:"triggered_by"`
			Status         string            `json:"status"`
			Parameters     map[string]string `json:"parameters"`
			JenkinsBuildID int               `json:"jenkins_build_id"`
		}
		for i := range result.Items {
			if result.Items[i].TriggeredBy == "webhook" {
				first = &result.Items[i]
				break
			}
		}
		if first == nil {
			t.Fatal("应存在 triggered_by=webhook 的构建记录")
		}
		if first.Parameters["GIT_BRANCH"] != "feature/login" {
			t.Fatalf("应注入 GIT_BRANCH 参数: %+v", first.Parameters)
		}
		if first.Status != "pending" && first.Status != "running" {
			t.Fatalf("状态不正确: %s", first.Status)
		}
	})

	t.Run("未匹配仓库不触发", func(t *testing.T) {
		other := `{"ref": "refs/heads/main", "after": "abc", "repository": {"clone_url": "https://git.example.com/other/unknown.git"}}`
		req := rawJSONRequest(t, http.MethodPost, "/api/v1/webhooks/git", other)
		req.Header.Set("X-Hub-Signature-256", githubSignature("git-secret", other))
		w := doRawRequest(t, server, req)
		var resp struct {
			Data struct {
				Triggered int `json:"triggered"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Data.Triggered != 0 {
			t.Fatalf("未匹配仓库不应触发: %d", resp.Data.Triggered)
		}
	})

	t.Run("auto_trigger 关闭时不触发", func(t *testing.T) {
		appID2, _ := createAppAndEnv(t, server, "manual-svc", "staging-git2", "http://argocd-unused")
		createPipelineForApp(t, server, appID2, map[string]any{
			"jenkins_job_name": "integration-job",
			"auto_trigger":     false,
		})
		payload2 := `{"ref": "refs/heads/main", "after": "def", "repository": {"clone_url": "https://git.example.com/team/manual-svc.git"}}`
		req := rawJSONRequest(t, http.MethodPost, "/api/v1/webhooks/git", payload2)
		req.Header.Set("X-Hub-Signature-256", githubSignature("git-secret", payload2))
		w := doRawRequest(t, server, req)
		var resp struct {
			Data struct {
				Triggered int `json:"triggered"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Data.Triggered != 0 {
			t.Fatalf("auto_trigger=false 不应触发: %d", resp.Data.Triggered)
		}
	})

	t.Run("GitLab Token 头可触发", func(t *testing.T) {
		appID3, _ := createAppAndEnv(t, server, "gitlab-svc", "staging-git3", "http://argocd-unused")
		createPipelineForApp(t, server, appID3, map[string]any{
			"jenkins_job_name": "integration-job",
			"auto_trigger":     true,
		})
		payload3 := `{"object_kind": "push", "ref": "refs/heads/main", "after": "ghi", "project": {"git_http_url": "git@git.example.com:team/gitlab-svc.git"}}`
		req := rawJSONRequest(t, http.MethodPost, "/api/v1/webhooks/git", payload3)
		req.Header.Set("X-Gitlab-Token", "git-secret")
		w := doRawRequest(t, server, req)
		if w.Code != http.StatusOK {
			t.Fatalf("期望 200，实际 %d", w.Code)
		}
		var resp struct {
			Data struct {
				Triggered int `json:"triggered"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp.Data.Triggered != 1 {
			t.Fatalf("GitLab webhook 应触发 1 次构建: %d", resp.Data.Triggered)
		}
	})
}

func TestGitWebhookDisabledWithoutSecret(t *testing.T) {
	server := newTestServer(t)
	req := httptestRequest(t, http.MethodPost, "/api/v1/webhooks/git", map[string]any{"ref": "refs/heads/main"}, "")
	w := doRawRequest(t, server, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("未配置密钥时路由不应存在，期望 404，实际 %d", w.Code)
	}
}

// TestTriggerBuildFastReturnWithQueuedJenkins Jenkins 排队（executable 恒 null）时
// TriggerBuild <1s 返回 pending run（BuildID=0）；后台 resolveQueue 超时 →
// 轮询 GetLastBuild 兜底回填构建号（job/lastBuild/api/json number=7）
func TestTriggerBuildFastReturnWithQueuedJenkins(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/job/integration-job/buildWithParameters", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/queue/item/99/")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/queue/item/99/api/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"executable": null}`))
	})
	mux.HandleFunc("/job/integration-job/lastBuild/api/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"number": 7, "building": true, "result": null}`))
	})
	server := newPipelineTestServer(t, mux)
	appID, _ := createAppAndEnv(t, server, "fast-queue-svc", "staging-fastq", "http://argocd-unused")
	pipelineID := createPipelineForApp(t, server, appID, map[string]any{
		"jenkins_job_name": "integration-job",
		"jenkins_params":   map[string]string{"BRANCH": "main"},
	})

	start := time.Now()
	env := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/pipelines/"+pipelineID+"/build", developerTok, map[string]any{
		"parameters": map[string]string{"BRANCH": "main"},
	}), http.StatusCreated, 0)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Jenkins 排队时触发接口应 <1s 返回，实际 %v", elapsed)
	}
	var run struct {
		ID             string `json:"id"`
		Status         string `json:"status"`
		JenkinsBuildID int    `json:"jenkins_build_id"`
	}
	if err := json.Unmarshal(env.Data, &run); err != nil {
		t.Fatalf("解析运行记录失败: %v", err)
	}
	if run.Status != "pending" {
		t.Fatalf("排队时应保持 pending，实际 %s", run.Status)
	}
	if run.JenkinsBuildID != 0 {
		t.Fatalf("排队时构建号应为 0（待后台回填），实际 %d", run.JenkinsBuildID)
	}

	// 轮询 /status 触发 GetLastBuild 兜底：回填构建号 7；构建 building 中应保持 pending
	deadline := time.Now()
	for {
		got := getRunStatus(t, server, run.ID)
		buildID, _ := got["jenkins_build_id"].(float64)
		if int(buildID) == 7 {
			if got["status"] != "pending" {
				t.Fatalf("构建 building 中应保持 pending，实际 %v", got["status"])
			}
			break
		}
		if time.Since(deadline) > 15*time.Second {
			t.Fatalf("15 秒内未回填构建号 7，实际 %v", got["jenkins_build_id"])
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// TestGitRefsCacheSingleGitLabCall 两次打开分支下拉（ListGitRefs）只打一次 GitLab：
// 45s 短 TTL 缓存命中路径不触 GitLab（git 协议 info/refs 协商请求计数 ==1）
func TestGitRefsCacheSingleGitLabCall(t *testing.T) {
	var refsHits int32
	glMux := http.NewServeMux()
	pktLine := func(payload string) string {
		return fmt.Sprintf("%04x", len(payload)+4) + payload
	}
	refsBody := pktLine("# service=git-upload-pack\n") + "0000" +
		pktLine("1111111111111111111111111111111111111111 refs/heads/main\x00agent=git/2.45\n") +
		pktLine("2222222222222222222222222222222222222222 refs/heads/develop\n") +
		pktLine("3333333333333333333333333333333333333333 refs/tags/v1.0.0\n") + "0000"
	glMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// 只读克隆 Token 场景：REST API 一律 403，仅 git 协议 info/refs 协商可用
		if r.URL.Path == "/team/gitrefs-cache-svc/info/refs" && r.URL.Query().Get("service") == "git-upload-pack" {
			_, _, ok := r.BasicAuth()
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			atomic.AddInt32(&refsHits, 1)
			_, _ = w.Write([]byte(refsBody))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	})
	glSrv := httptest.NewServer(glMux)
	t.Cleanup(glSrv.Close)

	server := newPipelineTestServer(t, newMockJenkinsServer().handler())
	appEnv := requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/applications", developerTok, map[string]any{
		"name":     "gitrefs-cache-svc",
		"git_repo": glSrv.URL + "/team/gitrefs-cache-svc.git",
	}), http.StatusCreated, 0)
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(appEnv.Data, &app); err != nil {
		t.Fatalf("解析应用失败: %v", err)
	}
	// GitLab 接入 URL 与应用 git_repo 同 host（127.0.0.1:port）；URL 带项目路径以满足接入校验
	requireEnvelope(t, doRequest(t, server, http.MethodPost, "/api/v1/settings/gitlab/repos", adminTok, map[string]any{
		"name": "gitrefs-fake-gl", "url": glSrv.URL + "/templates/deploy.git", "token": "glpat-secret",
		"default_branch": "main", "purpose": "clone",
	}), http.StatusCreated, 0)

	var refs struct {
		Branches []string `json:"branches"`
		Tags     []string `json:"tags"`
	}
	for i := 0; i < 2; i++ {
		env := requireEnvelope(t, doRequest(t, server, http.MethodGet, "/api/v1/applications/"+app.ID+"/git-refs", developerTok, nil), http.StatusOK, 0)
		if err := json.Unmarshal(env.Data, &refs); err != nil {
			t.Fatalf("解析 git-refs 失败: %v", err)
		}
	}
	if got := atomic.LoadInt32(&refsHits); got != 1 {
		t.Fatalf("两次 ListGitRefs info/refs 应只调用 1 次，实际 %d", got)
	}
	if strings.Join(refs.Branches, ",") != "main,develop" || strings.Join(refs.Tags, ",") != "v1.0.0" {
		t.Fatalf("git-refs 返回内容错误: %+v", refs)
	}
}
